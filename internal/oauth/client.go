package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/accuknox/agentz/internal/networkpolicy"
)

const (
	requestTimeout = 15 * time.Second
	maxRedirects   = 5
	maxResponse    = 1 << 20
)

// ErrOutcomeUnknown means a request may have reached the provider, but its
// answer never arrived.
var ErrOutcomeUnknown = errors.New("the provider's answer was lost")

// NewHTTPClient returns a client for authorization servers. It checks every
// address it connects to, so neither DNS nor a redirect can lead it elsewhere.
func NewHTTPClient(destinations networkpolicy.Destinations) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		if err := destinations.CheckHost(host); err != nil {
			return nil, fmt.Errorf("OAuth server %w", err)
		}
		dialer := &net.Dialer{
			Timeout: 10 * time.Second,
			Control: func(_, resolved string, _ syscall.RawConn) error {
				target, err := netip.ParseAddrPort(resolved)
				if err != nil {
					return err
				}
				return destinations.CheckDial(host, target)
			},
		}
		return dialer.DialContext(ctx, network, address)
	}
	return &http.Client{
		Transport:     transport,
		Timeout:       requestTimeout,
		CheckRedirect: checkRedirect,
	}
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > maxRedirects {
		return errors.New("too many redirects")
	}
	return checkEndpoint(req.URL.String())
}

// checkEndpoint rejects URLs that could expose a credential in transit.
func checkEndpoint(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return errors.New("OAuth endpoint must be a valid URL")
	}
	if parsed.Scheme != "https" {
		return errors.New("OAuth endpoint must use HTTPS")
	}
	if parsed.User != nil {
		return errors.New("OAuth endpoint must not include credentials")
	}
	return nil
}

// Response is a complete answer from a provider.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// OK reports a successful status.
func (r Response) OK() bool { return r.Status >= 200 && r.Status < 300 }

// Do sends one request and reads its whole answer. Requests that carry a
// credential never follow redirects. ErrOutcomeUnknown means the provider may
// have acted on the request; any other error means that it did not.
func Do(client *http.Client, req *http.Request) (Response, error) {
	if err := checkEndpoint(req.URL.String()); err != nil {
		return Response{}, err
	}
	var sent atomic.Bool
	trace := &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	if req.Method != http.MethodGet {
		// A replayed body could spend a single-use credential twice.
		req.GetBody = nil
		direct := *client
		direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &direct
	}
	resp, err := client.Do(req)
	if err != nil {
		if sent.Load() {
			return Response{}, fmt.Errorf("%w: %w", ErrOutcomeUnknown, redactURL(err))
		}
		return Response{}, redactURL(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	answer := Response{Status: resp.StatusCode, Header: resp.Header, Body: body}
	if err != nil && answer.OK() {
		return Response{}, fmt.Errorf("%w: %w", ErrOutcomeUnknown, err)
	}
	if len(body) > maxResponse {
		return Response{}, fmt.Errorf("%w: response exceeds 1 MiB", ErrOutcomeUnknown)
	}
	return answer, nil
}

// redactURL drops the request URL, which net/http adds to its errors.
func redactURL(err error) error {
	if wrapped, ok := errors.AsType[*url.Error](err); ok {
		return wrapped.Err
	}
	return err
}

// ProviderError is an OAuth error response. Only its code is kept, because the
// description can repeat what was sent.
type ProviderError struct {
	Status int
	Code   string
}

func (e *ProviderError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("the provider answered with HTTP %d", e.Status)
	}
	return fmt.Sprintf("the provider answered %s (HTTP %d)", e.Code, e.Status)
}

type errorResponse struct {
	Error string `json:"error"`
}

// Failure reads the RFC 6749 error code, which has a limited alphabet.
func (r Response) Failure() *ProviderError {
	var body errorResponse
	failed := &ProviderError{Status: r.Status}
	if json.Unmarshal(r.Body, &body) != nil || len(body.Error) > 64 {
		return failed
	}
	valid := func(r rune) bool { return r == '_' || r == '-' || r == '.' || r >= 'a' && r <= 'z' }
	if strings.IndexFunc(body.Error, func(r rune) bool { return !valid(r) }) < 0 {
		failed.Code = body.Error
	}
	return failed
}
