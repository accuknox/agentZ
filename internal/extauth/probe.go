package extauth

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	internalmcp "github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	mcpconnwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/mcpconn"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type mcpProbeOutcome struct {
	lastProbeTime metav1.Time
	healthy       bool
	reason        string
	message       string
	tools         []agentzv1alpha1.MCPConnectionTool
	prompts       []string
	resources     []string
}

const (
	mcpProbeAttempts      = 3
	mcpProbeBackoffStart  = 100 * time.Millisecond
	mcpProbeBackoffFactor = 2.0
	maxProbeHTTPBodyBytes = 1 << 20
	maxProbeCatalogItems  = 4096
	maxProbeCatalogBytes  = 256 << 10
)

type probeRoundTripper struct {
	base   http.RoundTripper
	header http.Header
	query  url.Values
	cookie *http.Cookie

	connName string

	lastStatus int
	lastMethod string
	lastURL    string
}

func (s *Service) runMCPProbes(ctx context.Context) {
	if err := s.probeMCPConnections(ctx); err != nil {
		slog.ErrorContext(ctx, "initial mcp probe cycle failed", slog.Any("error", err))
	}

	ticker := time.NewTicker(s.probeInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.probeMCPConnections(ctx); err != nil {
				slog.ErrorContext(ctx, "mcp probe cycle failed", slog.Any("error", err))
			}
		}
	}
}

func (s *Service) runProbeQueue(ctx context.Context) {
	for {
		name, shutdown := s.probeQueue.Get()
		if shutdown {
			return
		}

		conn := &agentzv1alpha1.MCPConnection{}
		err := s.kube.Get(ctx, ctrlclient.ObjectKey{Namespace: s.namespace, Name: name}, conn)
		if err == nil && configuration.Live(conn) {
			outcome := s.probeMCPConnection(ctx, conn)
			s.probeTimesMu.Lock()
			s.probeTimes[name] = outcome.lastProbeTime.Time
			s.probeTimesMu.Unlock()
			err = s.writeMCPProbeStatus(ctx, conn, outcome)
		}
		s.probeQueue.Done(name)
		if ctrlclient.IgnoreNotFound(err) == nil {
			continue
		}

		slog.ErrorContext(ctx, "mcp immediate probe failed", slog.String("mcp_connection", name), slog.Any("error", err))
	}
}

func (s *Service) probeMCPConnections(ctx context.Context) error {
	var list agentzv1alpha1.MCPConnectionList
	if err := s.kube.List(ctx, &list, ctrlclient.InNamespace(s.namespace)); err != nil {
		return fmt.Errorf("list mcp connections: %w", err)
	}

	for _, conn := range list.Items {
		if !configuration.Live(&conn) {
			continue
		}
		lastProbeTime := time.Time{}
		if conn.Status.LastProbeTime != nil {
			lastProbeTime = conn.Status.LastProbeTime.Time
		}
		s.probeTimesMu.Lock()
		if probeTime, ok := s.probeTimes[conn.Name]; ok && probeTime.After(lastProbeTime) {
			lastProbeTime = probeTime
		}
		s.probeTimesMu.Unlock()
		if !lastProbeTime.IsZero() && time.Since(lastProbeTime) < s.probeInterval {
			continue
		}

		outcome := s.probeMCPConnection(ctx, &conn)
		s.probeTimesMu.Lock()
		s.probeTimes[conn.Name] = outcome.lastProbeTime.Time
		s.probeTimesMu.Unlock()
		if err := s.writeMCPProbeStatus(ctx, &conn, outcome); err != nil {
			slog.ErrorContext(ctx, "write mcp probe status failed", slog.String("mcp_connection", conn.Name), slog.Any("error", err))
		}
	}
	return nil
}

func (s *Service) probeMCPConnection(ctx context.Context, conn *agentzv1alpha1.MCPConnection) mcpProbeOutcome {
	outcome := mcpProbeOutcome{
		lastProbeTime: metav1.NewTime(time.Now().UTC()),
		reason:        internalmcp.ReasonInternalError,
		message:       "Status check failed",
	}
	backoff := wait.Backoff{
		Duration: mcpProbeBackoffStart,
		Factor:   mcpProbeBackoffFactor,
		Steps:    mcpProbeAttempts,
	}

	// The outcome retains the last result. Backoff errors only stop retries.
	wait.ExponentialBackoffWithContext(ctx, backoff, func(ctx context.Context) (bool, error) {
		outcome = s.probeMCPConnectionOnce(ctx, conn)
		outcome.lastProbeTime = metav1.NewTime(time.Now().UTC())
		if outcome.healthy {
			return true, nil
		}
		if outcome.reason == internalmcp.ReasonCredentialsInvalid {
			return false, errors.New(outcome.message)
		}
		return false, nil
	})

	return outcome
}

func (s *Service) probeMCPConnectionOnce(ctx context.Context, conn *agentzv1alpha1.MCPConnection) mcpProbeOutcome {
	outcome := mcpProbeOutcome{
		lastProbeTime: metav1.NewTime(time.Now().UTC()),
		reason:        internalmcp.ReasonInternalError,
		message:       "Status check failed",
	}

	reqCtx, cancel := context.WithTimeout(ctx, s.probeTimeout)
	defer cancel()

	rt, err := s.probeTransport(reqCtx, conn)
	if err != nil {
		if errors.Is(err, errCredentialPending) {
			outcome.reason = internalmcp.ReasonProbePending
			outcome.message = "MCP credentials are pending"
			return outcome
		}
		slog.WarnContext(ctx, "mcp probe transport failed", slog.String("mcp_connection", conn.Name), slog.Any("error", err))
		if errors.Is(err, errCredentialUnavailable) {
			outcome.reason = internalmcp.ReasonCredentialsInvalid
			outcome.message = "MCP credentials are unavailable"
			if signIn := signInMessage(err); signIn != "" {
				outcome.message = signIn
			}
		}
		return outcome
	}

	client := mcpsdk.NewClient(
		&mcpsdk.Implementation{Name: "agentz-extauth", Version: "v0.0.1"},
		&mcpsdk.ClientOptions{Capabilities: &mcpsdk.ClientCapabilities{}},
	)
	transport := &mcpsdk.StreamableClientTransport{
		Endpoint:             conn.Spec.Endpoint.URL,
		HTTPClient:           &http.Client{Transport: rt},
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}

	session, err := client.Connect(reqCtx, transport, nil)
	if err != nil {
		outcome.reason, outcome.message = classifyProbeError(err, rt.lastStatus, "MCP initialize request failed")
		rt.logHTTPExchange(ctx, slog.LevelWarn, "mcp initialize http exchange", slog.String("probe_reason", outcome.reason))
		return outcome
	}
	defer func() {
		if closeErr := session.Close(); closeErr != nil {
			slog.DebugContext(ctx, "close mcp probe session failed", slog.String("mcp_connection", conn.Name), slog.Any("error", closeErr))
		}
	}()

	catalogBytes := 0
	capabilities := session.InitializeResult().Capabilities
	if capabilities.Tools != nil {
		for tool, err := range session.Tools(reqCtx, nil) {
			if err != nil {
				outcome.reason, outcome.message = classifyProbeError(err, rt.lastStatus, "MCP tool discovery failed")
				rt.logHTTPExchange(ctx, slog.LevelWarn, "mcp list_tools http exchange", slog.String("probe_reason", outcome.reason))
				return outcome
			}
			if len(outcome.tools) == maxProbeCatalogItems {
				outcome.message = "MCP tool catalog exceeds the discovery limit"
				return outcome
			}
			catalogBytes += len(tool.Name)
			if catalogBytes > maxProbeCatalogBytes {
				outcome.message = "MCP catalog exceeds the discovery size limit"
				return outcome
			}
			outcome.tools = append(outcome.tools, agentzv1alpha1.MCPConnectionTool{Name: tool.Name})
		}
	}
	if capabilities.Prompts != nil {
		for prompt, err := range session.Prompts(reqCtx, nil) {
			if err != nil {
				outcome.message = "MCP prompt discovery failed"
				return outcome
			}
			if len(outcome.prompts) == maxProbeCatalogItems {
				outcome.message = "MCP prompt catalog exceeds the discovery limit"
				return outcome
			}
			catalogBytes += len(prompt.Name)
			if catalogBytes > maxProbeCatalogBytes {
				outcome.message = "MCP catalog exceeds the discovery size limit"
				return outcome
			}
			outcome.prompts = append(outcome.prompts, prompt.Name)
		}
	}
	if capabilities.Resources != nil {
		for resource, err := range session.Resources(reqCtx, nil) {
			if err != nil {
				outcome.message = "MCP resource discovery failed"
				return outcome
			}
			if len(outcome.resources) == maxProbeCatalogItems {
				outcome.message = "MCP resource catalog exceeds the discovery limit"
				return outcome
			}
			catalogBytes += len(resource.URI)
			if catalogBytes > maxProbeCatalogBytes {
				outcome.message = "MCP catalog exceeds the discovery size limit"
				return outcome
			}
			outcome.resources = append(outcome.resources, resource.URI)
		}
	}

	outcome.healthy = true
	outcome.reason = internalmcp.ReasonReady
	outcome.message = "probe healthy"
	return outcome
}

func (s *Service) probeTransport(ctx context.Context, conn *agentzv1alpha1.MCPConnection) (*probeRoundTripper, error) {
	conn = conn.DeepCopy()
	mcpconnwebhook.ApplyDefaults(&conn.Spec)

	header := http.Header{}
	query := url.Values{}
	var cookie *http.Cookie

	if conn.Spec.Auth != nil {
		token, location, err := s.probeToken(ctx, conn)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(token) == "" {
			return nil, fmt.Errorf("mcp credentials are invalid: %w", errCredentialUnavailable)
		}

		if location == nil || location.Header != nil {
			authHeader, err := headerLocation(location)
			if err != nil {
				return nil, err
			}
			header.Set(authHeader.name, authHeader.value(token))
		}
		if location != nil && location.QueryParameter != nil {
			query.Set(location.QueryParameter.Name, token)
		}
		if location != nil && location.Cookie != nil {
			cookie = &http.Cookie{Name: location.Cookie.Name, Value: token}
		}
	}

	for key, value := range conn.Spec.Endpoint.Headers {
		header.Set(key, value)
	}

	endpoint, err := url.Parse(conn.Spec.Endpoint.URL)
	if err != nil {
		return nil, fmt.Errorf("parse mcp endpoint: %w", err)
	}
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.TLSClientConfig = &tls.Config{InsecureSkipVerify: conn.Spec.Endpoint.InsecureSkipVerify}
	base.DialContext = dialer(endpoint.Hostname(), s.destinations).DialContext

	return &probeRoundTripper{
		base:     base,
		header:   header,
		query:    query,
		cookie:   cookie,
		connName: conn.Name,
	}, nil
}

func (s *Service) probeToken(ctx context.Context, conn *agentzv1alpha1.MCPConnection) (string, *agentzv1alpha1.MCPConnectionAuthLocation, error) {
	if conn.Spec.Auth.Bearer != nil {
		auth := conn.Spec.Auth.Bearer
		if auth.SecretRef == nil {
			return "", nil, fmt.Errorf("bearer secret ref is missing: %w", errCredentialUnavailable)
		}
		record, err := s.readBearerRecord(ctx, *auth.SecretRef)
		if err != nil {
			return "", nil, err
		}
		return strings.TrimSpace(record.Token), auth.Location, nil
	}
	if conn.Spec.Auth.OAuth != nil {
		token, location, _, err := s.resolveOAuthAccessToken(ctx, conn)
		if err != nil {
			return "", nil, err
		}
		return strings.TrimSpace(token), location, nil
	}
	return "", nil, fmt.Errorf("mcp connection %q has no supported auth mode: %w", conn.Name, errCredentialUnavailable)
}

// classifyProbeError explains a failure to the people who own the connection.
// It falls back to summary when it cannot say more.
func classifyProbeError(err error, statusCode int, summary string) (reason, message string) {
	if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
		return internalmcp.ReasonCredentialsInvalid, fmt.Sprintf("The server refused the credential (HTTP %d)", statusCode)
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return internalmcp.ReasonConnectionUnreachable, "The server's certificate is not trusted or does not match its address"
	}
	if isReachabilityError(err) {
		return internalmcp.ReasonConnectionUnreachable, summary
	}
	return internalmcp.ReasonProtocolError, summary
}

func isReachabilityError(err error) bool {
	if err == nil {
		return false
	}

	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		err = urlErr.Err
	}

	_, ok := errors.AsType[net.Error](err)
	return ok
}

func (s *Service) writeMCPProbeStatus(ctx context.Context, probed *agentzv1alpha1.MCPConnection, outcome mcpProbeOutcome) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		conn := &agentzv1alpha1.MCPConnection{}
		key := ctrlclient.ObjectKeyFromObject(probed)
		if err := s.kube.Get(ctx, key, conn); err != nil {
			return ctrlclient.IgnoreNotFound(err)
		}

		changed := conn.UID != probed.UID || conn.Generation != probed.Generation
		if changed || !conn.DeletionTimestamp.IsZero() {
			return nil
		}
		if conn.Status.LastProbeTime != nil && conn.Status.LastProbeTime.After(outcome.lastProbeTime.Time) {
			return nil
		}
		conn.Status.LastProbeTime = &outcome.lastProbeTime
		conn.Status.ToolCatalogReady = outcome.healthy
		// A failed discovery says nothing about which tools the server has.
		if outcome.healthy {
			conn.Status.Tools = outcome.tools
			conn.Status.Prompts = outcome.prompts
			conn.Status.Resources = outcome.resources
		}
		status := metav1.ConditionFalse
		if outcome.healthy {
			status = metav1.ConditionTrue
		}
		if outcome.reason == internalmcp.ReasonProbePending {
			status = metav1.ConditionUnknown
		}
		conn.Status.SetCondition(metav1.Condition{
			Type:               internalmcp.ConditionProbeHealthy,
			Status:             status,
			Reason:             outcome.reason,
			Message:            outcome.message,
			ObservedGeneration: conn.Generation,
		})
		setProbeErrorCondition(conn, internalmcp.ConditionConnectionUnreachable, internalmcp.ReasonConnectionUnreachable, outcome)
		setProbeErrorCondition(conn, internalmcp.ConditionCredentialsInvalid, internalmcp.ReasonCredentialsInvalid, outcome)
		setProbeErrorCondition(conn, internalmcp.ConditionProtocolError, internalmcp.ReasonProtocolError, outcome)
		setProbeErrorCondition(conn, internalmcp.ConditionInternalError, internalmcp.ReasonInternalError, outcome)

		return s.kube.Status().Update(ctx, conn)
	})
}

func setProbeErrorCondition(conn *agentzv1alpha1.MCPConnection, typ, errorReason string, outcome mcpProbeOutcome) {
	status := metav1.ConditionFalse
	reason := internalmcp.ReasonReady
	message := "probe did not report this error"
	if outcome.reason == errorReason {
		status = metav1.ConditionTrue
		reason = outcome.reason
		message = outcome.message
	}
	conn.Status.SetCondition(metav1.Condition{
		Type:               typ,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: conn.Generation,
	})
}

// dialer connects to a tenant's host. This pod may reach OpenBao, so a name
// that resolves to it must not turn a probe into a request to it.
func dialer(host string, destinations networkpolicy.Destinations) *net.Dialer {
	return &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			target, err := netip.ParseAddrPort(address)
			if err != nil {
				return err
			}
			return destinations.CheckDial(host, target)
		},
	}
}

// RoundTrip adds connection credentials and records the probe response.
func (rt *probeRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())

	var reqBody []byte
	if req.Body != nil {
		var err error
		reqBody, err = io.ReadAll(io.LimitReader(req.Body, maxProbeHTTPBodyBytes+1))
		closeErr := req.Body.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if len(reqBody) > maxProbeHTTPBodyBytes {
			return nil, fmt.Errorf("mcp probe request body exceeds %d bytes", maxProbeHTTPBodyBytes)
		}
		req.Body = io.NopCloser(bytes.NewReader(reqBody))
	}

	if len(reqBody) > 0 {
		clone.Body = io.NopCloser(bytes.NewReader(reqBody))
	}

	for key, values := range rt.header {
		for _, value := range values {
			clone.Header.Add(key, value)
		}
	}

	if len(rt.query) > 0 {
		q := clone.URL.Query()
		for key, values := range rt.query {
			for _, value := range values {
				q.Add(key, value)
			}
		}
		clone.URL.RawQuery = q.Encode()
	}

	if rt.cookie != nil {
		clone.AddCookie(rt.cookie)
	}

	resp, err := rt.base.RoundTrip(clone)
	if resp != nil {
		rt.lastStatus = resp.StatusCode
		rt.lastMethod = req.Method
		rt.lastURL = probeLogURL(req.URL)
	}
	return resp, err
}

func (rt *probeRoundTripper) logHTTPExchange(ctx context.Context, level slog.Level, msg string, attrs ...slog.Attr) {
	if rt.lastURL == "" {
		return
	}
	attrs = append(attrs,
		slog.String("mcp_connection", rt.connName),
		slog.String("http_method", rt.lastMethod),
		slog.String("http_url", rt.lastURL),
		slog.Int("http_status", rt.lastStatus),
	)
	slog.LogAttrs(ctx, level, msg, attrs...)
}

func probeLogURL(raw *url.URL) string {
	if raw == nil {
		return ""
	}

	clean := *raw
	clean.User = nil
	if clean.RawQuery != "" {
		clean.RawQuery = "redacted"
	}
	return clean.String()
}
