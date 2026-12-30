package extauth

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/url"

	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/retry"
	"k8s.io/client-go/util/workqueue"
	ctrlcache "sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func (s *Service) watchDiscovery(ctx context.Context, c ctrlcache.Cache) (workqueue.TypedInterface[string], error) {
	informer, err := c.GetInformer(ctx, &api.InferenceProvider{})
	if err != nil {
		return nil, err
	}
	queue := workqueue.NewTyped[string]()
	enqueue := func(obj any) {
		p := obj.(*api.InferenceProvider)
		if pendingDiscovery(p) {
			queue.Add(p.Name)
		}
	}
	_, err = informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    enqueue,
		UpdateFunc: func(_, obj any) { enqueue(obj) },
	})
	return queue, err
}

func pendingDiscovery(p *api.InferenceProvider) bool {
	id := p.Annotations[inference.DiscoveryRequest]
	return id != "" && configuration.Live(p) && (p.Status.Discovery == nil || p.Status.Discovery.Request != id)
}

func (s *Service) runDiscovery(ctx context.Context, queue workqueue.TypedInterface[string]) {
	for {
		name, done := queue.Get()
		if done {
			return
		}
		var p api.InferenceProvider
		key := client.ObjectKey{Namespace: s.namespace, Name: name}
		if s.liveReader.Get(ctx, key, &p) == nil && pendingDiscovery(&p) {
			result := s.probeModels(ctx, &p)
			_ = retry.RetryOnConflict(retry.DefaultRetry, func() error {
				var live api.InferenceProvider
				if err := s.liveReader.Get(ctx, key, &live); err != nil {
					return err
				}
				same := live.UID == p.UID && live.Generation == p.Generation &&
					live.Annotations[inference.DiscoveryRequest] == result.Request
				if !same || !pendingDiscovery(&live) {
					return nil
				}
				live.Status.Discovery = result
				return s.kube.Status().Update(ctx, &live)
			})
		}
		queue.Done(name)
	}
}

func (s *Service) probeModels(ctx context.Context, p *api.InferenceProvider) *api.InferenceDiscovery {
	result := &api.InferenceDiscovery{
		Request:    p.Annotations[inference.DiscoveryRequest],
		Generation: p.Generation,
		Error:      "Model catalog unavailable. Check the provider address, credentials and network access.",
	}
	cfg := inference.Compatible(p.Spec)
	if cfg == nil || len(inference.ValidateProviderOnTarget(p.Spec, s.destinations)) != 0 {
		return result
	}
	allowed := s.destinations
	allowed.Private = allowed.Private && cfg.AllowPrivateEndpoint
	endpoint, err := url.Parse(cfg.BaseURL)
	if err != nil {
		return result
	}
	ctx, cancel := context.WithTimeout(ctx, s.probeTimeout)
	defer cancel()
	var data map[string]any
	if cfg.AuthMode == api.CompatibleProviderAuthModeAPIKey {
		if p.Spec.CredentialRevision == "" {
			return result
		}
		secret, err := s.kv.Get(ctx, inference.CredentialPath(p.Namespace, p.Name, p.Spec.Kind, p.Spec.CredentialRevision))
		if err != nil {
			return result
		}
		data = secret.Data
	}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext:       dialer(endpoint.Hostname(), allowed).DialContext,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: cfg.SkipTLSVerify},
	}
	models, err := inference.Discover(ctx, transport, p.Spec, data, s.destinations)
	if err == nil {
		result.Models = models
		result.Error = ""
	}
	return result
}
