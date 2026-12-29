package runtime

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// NewAgentExecution binds admission and cancellation to the local cluster.
func NewAgentExecution(cfg Config) agentexec.Local {
	return agentexec.Local{
		Leases:    cfg.Kube.CoordinationV1(),
		Resources: cfg.Client,
		Activity:  &agentexec.Activity{},
		Open: func(ctx context.Context, t agentexec.Target) (gatewayapi.ClientWithResponsesInterface, error) {
			return OpenAgent(ctx, cfg.APIReader, t)
		},
	}
}

// OpenAgent uses only generated native methods, scoped to the agent home.
func OpenAgent(ctx context.Context, reader client.Reader, target agentexec.Target) (*gatewayapi.ClientWithResponses, error) {
	transport, err := AgentTransport(ctx, reader, target)
	if err != nil {
		return nil, err
	}
	httpClient := &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	home := func(_ context.Context, req *http.Request) error {
		path, ok := strings.CutPrefix(req.URL.Path, "/api/opencode/"+target.Agent+"/")
		if !ok {
			return agentexec.ErrConflict
		}
		req.URL.Path, req.URL.RawPath = "/"+path, ""
		query := req.URL.Query()
		query.Set("location[directory]", "/home/agentz")
		req.URL.RawQuery = query.Encode()
		return nil
	}
	return gatewayapi.NewClientWithResponses("http://opencode", gatewayapi.WithHTTPClient(httpClient), gatewayapi.WithRequestEditorFn(home))
}

var nativeTransport = func() *http.Transport {
	t := NewAgentTransport()
	t.Proxy = nil
	return t
}()

type agentTransport struct{ host, password string }

// RoundTrip sends r to the agent's Service with the agent's credential and no
// other credential of the caller.
func (t agentTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	req := r.Clone(r.Context())
	req.URL.Scheme, req.URL.Host, req.Host = "http", t.host, t.host
	req.URL.User, req.URL.Opaque = nil, ""
	req.Header.Del("Cookie")
	req.Header.Del("Proxy-Authorization")
	req.SetBasicAuth("opencode", t.password)
	return nativeTransport.RoundTrip(req)
}

// AgentTransport pins native requests to the controller's Service. Callers
// supply an authorized native path and must never follow redirects.
func AgentTransport(ctx context.Context, reader client.Reader, target agentexec.Target) (http.RoundTripper, error) {
	agent := &api.Agent{}
	key := client.ObjectKey{Namespace: target.Namespace, Name: target.Agent}
	if target.AgentUID == "" || key.Name == "" || key.Namespace == "" {
		return nil, agentexec.ErrConflict
	}
	var secret corev1.Secret
	var secretErr error
	var read sync.WaitGroup
	read.Go(func() { secretErr = reader.Get(ctx, agentSecretKey(key), &secret) })
	err := reader.Get(ctx, key, agent)
	read.Wait()
	if err != nil {
		return nil, err
	}
	if string(agent.UID) != target.AgentUID || !configuration.Live(agent) {
		return nil, agentexec.ErrConflict
	}
	if !apimeta.IsStatusConditionTrue(agent.Status.Conditions, api.ConditionTypeReady.String()) {
		return nil, agentexec.ErrAsleep
	}
	if secretErr != nil {
		return nil, secretErr
	}
	return credentialTransport(agent, &secret)
}

func agentSecretKey(agent client.ObjectKey) client.ObjectKey {
	agent.Name += api.OpenCodeSecretSuffix
	return agent
}

func readyAgentTransport(ctx context.Context, reader client.Reader, agent *api.Agent) (http.RoundTripper, error) {
	var secret corev1.Secret
	key := agentSecretKey(client.ObjectKeyFromObject(agent))
	if err := reader.Get(ctx, key, &secret); err != nil {
		return nil, err
	}
	return credentialTransport(agent, &secret)
}

func credentialTransport(agent *api.Agent, secret *corev1.Secret) (http.RoundTripper, error) {
	password := string(secret.Data[api.OpenCodePasswordKey])
	live := metav1.IsControlledBy(secret, agent) && secret.DeletionTimestamp.IsZero()
	if !live || password == "" {
		return nil, errors.New("agent credential unavailable")
	}
	return agentTransport{
		host:     agent.Name + "." + agent.Namespace + ".svc.cluster.local:4096",
		password: password,
	}, nil
}
