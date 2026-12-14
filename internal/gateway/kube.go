package gateway

import (
	"context"
	"fmt"

	agw "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	esv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/client-go/kubernetes"
	ctrlcache "sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/client/config"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"
	visibilityclient "sigs.k8s.io/kueue/client-go/clientset/versioned/typed/visibility/v1beta2"

	"github.com/accuknox/agentz/internal/inference"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type kubeClients struct {
	client    ctrlclient.Client
	live      ctrlclient.Reader
	cache     ctrlclient.Reader
	clientset kubernetes.Interface
	queues    visibilityclient.VisibilityV1beta2Interface
	resolver  *resolver
}

const activeChatIndex = "activeStepChats"

func activeStepChats(obj ctrlclient.Object) []string {
	run := obj.(*agentzv1alpha1.StepRun)
	owner := metav1.GetControllerOf(run)
	chatStep := owner != nil && owner.Kind == "Agent"
	if !run.Status.Active || !chatStep || !run.DeletionTimestamp.IsZero() {
		return nil
	}
	return []string{"*", run.Spec.AgentName + "/" + run.Spec.SessionID}
}

func (k kubeClients) chatStepsActive(ctx context.Context, namespace, agent, session string) (bool, error) {
	var runs agentzv1alpha1.StepRunList
	err := k.cache.List(ctx, &runs, ctrlclient.InNamespace(namespace), ctrlclient.MatchingFields{activeChatIndex: agent + "/" + session})
	return len(runs.Items) != 0, err
}

func newKubeClients(ctx context.Context, target string) (kubeClients, ctrlcache.Cache, error) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		return kubeClients{}, nil, fmt.Errorf("add core scheme: %w", err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		return kubeClients{}, nil, fmt.Errorf("add agentz scheme: %w", err)
	}
	if err := agw.Install(scheme); err != nil {
		return kubeClients{}, nil, fmt.Errorf("add agentgateway scheme: %w", err)
	}
	if err := gwv1.Install(scheme); err != nil {
		return kubeClients{}, nil, fmt.Errorf("add gateway API scheme: %w", err)
	}
	if err := esv1.AddToScheme(scheme); err != nil {
		return kubeClients{}, nil, fmt.Errorf("add external secrets scheme: %w", err)
	}
	if err := ciliumv2.AddToScheme(scheme); err != nil {
		return kubeClients{}, nil, fmt.Errorf("add Cilium scheme: %w", err)
	}
	if err := wfv1.AddToScheme(scheme); err != nil {
		return kubeClients{}, nil, fmt.Errorf("add Argo Workflows scheme: %w", err)
	}
	if err := kueue.AddToScheme(scheme); err != nil {
		return kubeClients{}, nil, fmt.Errorf("add Kueue scheme: %w", err)
	}
	kubeCfg, err := ctrlconfig.GetConfig()
	if err != nil {
		return kubeClients{}, nil, fmt.Errorf("load kube config: %w", err)
	}
	ofRuns, err := labels.NewRequirement(agentzv1alpha1.StepRunUIDLabel, selection.Exists, nil)
	if err != nil {
		return kubeClients{}, nil, fmt.Errorf("select step objects: %w", err)
	}
	stepObjects := ctrlcache.ByObject{Label: labels.NewSelector().Add(*ofRuns)}
	kubeCache, err := ctrlcache.New(kubeCfg, ctrlcache.Options{
		Scheme:                      scheme,
		ReaderFailOnMissingInformer: true,
		ByObject: map[ctrlclient.Object]ctrlcache.ByObject{
			&agentzv1alpha1.Sandbox{}:       {},
			&agentzv1alpha1.InferencePool{}: {},
			// Live runs re-read their step batches and pods every
			// couple of seconds.
			&wfv1.Workflow{}: stepObjects,
			&corev1.Pod{}:    stepObjects,
		},
	})
	if err != nil {
		return kubeClients{}, nil, fmt.Errorf("create kubernetes cache: %w", err)
	}
	resolver, err := newResolver(ctx, kubeCache, target)
	if err != nil {
		return kubeClients{}, nil, err
	}
	err = kubeCache.IndexField(ctx, &agentzv1alpha1.StepRun{}, activeChatIndex, activeStepChats)
	if err != nil {
		return kubeClients{}, nil, fmt.Errorf("index active chat steps: %w", err)
	}
	if err := inference.IndexSandboxes(ctx, kubeCache); err != nil {
		return kubeClients{}, nil, fmt.Errorf("index sandboxes by inference provider: %w", err)
	}
	if err := inference.IndexPools(ctx, kubeCache); err != nil {
		return kubeClients{}, nil, fmt.Errorf("index inference pool references: %w", err)
	}
	liveReader, err := ctrlclient.New(kubeCfg, ctrlclient.Options{Scheme: scheme})
	if err != nil {
		return kubeClients{}, nil, fmt.Errorf("create live kubernetes reader: %w", err)
	}
	uncached := []ctrlclient.Object{
		&corev1.Secret{}, &corev1.ConfigMap{}, &corev1.Pod{}, &wfv1.Workflow{}, &wfv1.WorkflowTemplate{},
		&agentzv1alpha1.Secret{}, &agentzv1alpha1.StepRun{}, &agentzv1alpha1.WorkflowRun{}, &agentzv1alpha1.WorkflowSchedule{},
		&kueue.LocalQueue{}, &kueue.ClusterQueue{}, &ciliumv2.CiliumNetworkPolicy{},
		&esv1.ExternalSecret{}, &gwv1.Gateway{}, &agw.AgentgatewayParameters{},
	}
	k8sClient, err := ctrlclient.New(kubeCfg, ctrlclient.Options{
		Scheme: scheme,
		Cache:  &ctrlclient.CacheOptions{Reader: kubeCache, DisableFor: uncached},
	})
	if err != nil {
		return kubeClients{}, nil, fmt.Errorf("create k8s client: %w", err)
	}
	watched := []ctrlclient.Object{
		&wfv1.Workflow{}, &corev1.Pod{}, &agentzv1alpha1.StepRun{},
		&corev1.Namespace{}, &agentzv1alpha1.Workspace{}, &agentzv1alpha1.Tenant{}, &agentzv1alpha1.Agent{},
		&agentzv1alpha1.InferenceProvider{}, &agentzv1alpha1.MCPConnection{}, &agentzv1alpha1.Skill{},
		&agentzv1alpha1.GuardrailPolicy{}, &agentzv1alpha1.GuardrailConnection{},
		&gwv1.HTTPRoute{}, &agw.AgentgatewayBackend{}, &agw.AgentgatewayPolicy{},
	}
	for _, obj := range watched {
		if _, err := kubeCache.GetInformer(ctx, obj); err != nil {
			return kubeClients{}, nil, fmt.Errorf("watch %T: %w", obj, err)
		}
	}
	k8s, err := kubernetes.NewForConfig(kubeCfg)
	if err != nil {
		return kubeClients{}, nil, fmt.Errorf("create kubernetes clientset: %w", err)
	}
	queues, err := visibilityclient.NewForConfig(kubeCfg)
	if err != nil {
		return kubeClients{}, nil, fmt.Errorf("create Kueue visibility client: %w", err)
	}

	return kubeClients{
		client:    k8sClient,
		live:      liveReader,
		cache:     kubeCache,
		clientset: k8s,
		queues:    queues,
		resolver:  resolver,
	}, kubeCache, nil
}

// A watch can lag a revocation on another replica, or a write this replica
// just made. Read authority and credential bindings when admitting a request,
// and objects a request reads to modify, from the API server.
func (k *kubeClients) authorityReader() ctrlclient.Reader {
	if k.live != nil {
		return k.live
	}
	return k.client
}
