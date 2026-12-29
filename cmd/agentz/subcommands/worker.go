package subcommands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/spiffe/go-spiffe/v2/workloadapi"
	"github.com/urfave/cli/v3"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"helm.sh/helm/v4/pkg/action"
	helmcli "helm.sh/helm/v4/pkg/cli"
	helmkube "helm.sh/helm/v4/pkg/kube"
	"helm.sh/helm/v4/pkg/registry"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"
	visibility "sigs.k8s.io/kueue/client-go/clientset/versioned/typed/visibility/v1beta2"

	"github.com/accuknox/agentz/internal/compute"
	"github.com/accuknox/agentz/internal/enrollment"
	"github.com/accuknox/agentz/internal/gateway"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/link/linkpb"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/observer"
	"github.com/accuknox/agentz/internal/openbao"
	workerruntime "github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/skill"
	"github.com/accuknox/agentz/internal/updater"
	"github.com/accuknox/agentz/internal/workflow"
	"github.com/accuknox/agentz/internal/workflow/results"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// WorkerCmd runs AgentZ components inside a customer cluster.
var WorkerCmd = &cli.Command{
	Name:     "worker",
	Usage:    "Customer cluster worker",
	Commands: []*cli.Command{workerEnrollCmd, workerRunCmd, workerObserveCmd, workerUpdateCmd},
}

var workerEnrollCmd = &cli.Command{
	Name:  "enroll",
	Usage: "Join this cluster to its AgentZ installation",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:  "invitation-file",
			Usage: "File with the invitation token copied from AgentZ",
			Value: "/run/agentz/invitation/invitation",
		},
		&cli.StringFlag{
			Name:  "identity-dir",
			Usage: "Persistent directory for the SPIRE Agent's keys",
			Value: "/var/lib/agentz/spire",
		},
		&cli.StringFlag{
			Name:  "output-dir",
			Usage: "Directory for the SPIRE Agent and connector configuration",
			Value: "/run/agentz/enrollment",
		},
		&cli.StringFlag{
			Name:  "socket-path",
			Usage: "Path where the SPIRE Agent serves the connector",
			Value: "/run/spire/sockets/agent.sock",
		},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		_, kube, err := kubeClient(corev1.AddToScheme, agentzv1alpha1.AddToScheme)
		if err != nil {
			return err
		}
		return enrollment.Join(ctx, kube, enrollment.JoinConfig{
			InvitationFile: c.String("invitation-file"),
			IdentityDir:    c.String("identity-dir"),
			OutputDir:      c.String("output-dir"),
			SocketPath:     c.String("socket-path"),
		})
	},
}

var workerRunCmd = &cli.Command{
	Name:  "run",
	Usage: "Connect to AgentZ and run operations in this cluster",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:  "delegation-namespace",
			Usage: "Namespace of the private delegations gateway",
		},
		&cli.StringFlag{
			Name:  "service-account",
			Usage: "Worker ServiceAccount in the release namespace",
		},
		&cli.StringFlag{
			Name:  "inference-secret-store-name",
			Usage: "ClusterSecretStore for guardrail credentials",
		},
		&cli.StringFlag{
			Name:  "tools-addr",
			Usage: "Local Agent tools listen address",
			Value: ":8091",
		},
		&cli.StringFlag{
			Name:  "gateway-audience",
			Usage: "Audience of projected tool tokens",
			Value: "agentz-gateway",
		},
		&cli.StringFlag{
			Name:     "manager-service-account",
			Usage:    "Manager ServiceAccount in the release namespace",
			Required: true,
		},
		&cli.StringFlag{
			Name:     "skills-s3-endpoint",
			Usage:    "Local object store endpoint",
			Required: true,
		},
		&cli.StringFlag{
			Name:     "skills-s3-region",
			Usage:    "Local object store region",
			Required: true,
		},
		&cli.StringFlag{
			Name:     "skills-s3-bucket",
			Usage:    "Local object store bucket",
			Required: true,
		},
		&cli.StringFlag{
			Name:  "files-public-endpoint",
			Usage: "Object store endpoint that browsers can reach. Setting it sends step file downloads there with short-lived URLs instead of through AgentZ",
		},
		&cli.StringFlag{
			Name:     "namespace",
			Usage:    "Namespace of the AgentZ release",
			Required: true,
			Sources:  cli.EnvVars("POD_NAMESPACE"),
		},
		&cli.StringFlag{
			Name:  "connection-file",
			Usage: "Connection settings written by worker enroll",
			Value: "/run/agentz/enrollment/connection.json",
		},
		&cli.StringFlag{
			Name:  "spiffe-workload-api",
			Usage: "SPIFFE Workload API address",
			Value: "unix:///run/spire/sockets/agent.sock",
		},
		&cli.StringFlag{
			Name:     "worker-version",
			Usage:    "Installed AgentZ worker release, shown to administrators",
			Required: true,
		},
		&cli.StringFlag{
			Name:  "gateway-proxy",
			Usage: "HTTP CONNECT proxy host and port for the AgentZ link",
		},
		&cli.StringFlag{
			Name:     "observer-addr",
			Usage:    "Host and port of the worker observer",
			Required: true,
		},
		&cli.StringFlag{
			Name:  "observer-token-file",
			Usage: "ServiceAccount token accepted by the worker observer",
			Value: "/var/run/secrets/agentz/observer/token",
		},
		&cli.StringFlag{
			Name:  "prometheus-addr",
			Usage: "Prometheus host and port in this cluster. Compute history is off without it",
		},
		&cli.BoolFlag{
			Name:  "automatic-updates",
			Usage: "Report updates that wait to be installed in this cluster",
		},
		&cli.StringFlag{
			Name:     "openbao-addr",
			Usage:    "OpenBao address in this cluster",
			Required: true,
		},
		&cli.StringFlag{
			Name:  "openbao-secret-mount-path",
			Usage: "OpenBao KV v2 mount that holds this cluster's credentials",
			Value: "kv",
		},
		&cli.StringFlag{
			Name:  "openbao-k8s-auth-mount-path",
			Usage: "OpenBao Kubernetes auth mount",
			Value: "kubernetes",
		},
		&cli.StringFlag{
			Name:  "openbao-k8s-auth-role",
			Usage: "OpenBao role that can store credentials and read the encryption keys",
			Value: "agentz-runtime",
		},
		&cli.StringFlag{
			Name:  "openbao-k8s-auth-token-path",
			Usage: "ServiceAccount token that logs in to OpenBao",
			Value: "/var/run/secrets/kubernetes.io/serviceaccount/token",
		},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		connection, err := enrollment.ReadConnection(c.String("connection-file"))
		if err != nil {
			return err
		}
		restConfig, direct, err := kubeClient(
			gateway.AddDelegationTypes, clientgoscheme.AddToScheme, agentzv1alpha1.AddToScheme, kueue.AddToScheme, wfv1.AddToScheme,
		)
		if err != nil {
			return err
		}
		namespace := c.String("namespace")
		local, err := cluster.New(restConfig, func(o *cluster.Options) {
			o.Scheme = direct.Scheme()
			o.Client.Cache = &client.CacheOptions{
				DisableFor: []client.Object{
					&agentzv1alpha1.Workspace{}, &corev1.Pod{}, &wfv1.Workflow{},
				},
			}
			o.Cache.ByObject = map[client.Object]cache.ByObject{
				&appsv1.Deployment{}: {Namespaces: map[string]cache.Config{namespace: {}}},
			}
		})
		if err != nil {
			return fmt.Errorf("create Kubernetes client: %w", err)
		}
		kube, err := kubernetes.NewForConfig(restConfig)
		if err != nil {
			return fmt.Errorf("create Kubernetes clientset: %w", err)
		}
		bao, err := openbao.NewClient(
			ctx, c.String("openbao-addr"), c.String("openbao-k8s-auth-role"), c.String("openbao-k8s-auth-mount-path"),
			c.String("openbao-k8s-auth-token-path"),
		)
		if err != nil {
			return err
		}
		store := skill.Config{
			Endpoint:        c.String("skills-s3-endpoint"),
			Region:          c.String("skills-s3-region"),
			Bucket:          c.String("skills-s3-bucket"),
			AccessKeyID:     strings.TrimSpace(os.Getenv("AGENTZ_SKILLS_S3_ACCESS_KEY_ID")),
			SecretAccessKey: strings.TrimSpace(os.Getenv("AGENTZ_SKILLS_S3_SECRET_ACCESS_KEY")),
		}
		files, err := store.S3(ctx)
		if err != nil {
			return err
		}
		skills, err := skill.New(ctx, store)
		if err != nil {
			return err
		}
		queues, err := visibility.NewForConfig(restConfig)
		if err != nil {
			return err
		}
		err = local.GetCache().IndexField(ctx, &agentzv1alpha1.StepRun{}, workerruntime.ActiveChatIndex, workerruntime.ActiveStepChats)
		if err != nil {
			return err
		}
		group, ctx := errgroup.WithContext(ctx)
		authoring := link.NewAuthoring()
		handler, err := gateway.NewWorkerHandler(ctx, gateway.WorkerConfig{
			Authoring:  authoring,
			StepRuns:   local.GetCache(),
			Client:     direct,
			Kube:       kube,
			Queues:     queues,
			Namespace:  namespace,
			Manager:    c.String("manager-service-account"),
			Audience:   c.String("gateway-audience"),
			SkillStore: store,
			Files:      files,
		})
		if err != nil {
			return err
		}
		workflowResults := &workerruntime.WorkflowResults{
			Store: results.Store{Reader: direct, Files: files, Bucket: store.Bucket},
		}
		var prometheus string
		if addr := c.String("prometheus-addr"); addr != "" {
			prometheus = "http://" + addr
		}
		metrics, err := compute.New(prometheus)
		if err != nil {
			return err
		}
		// Sign-ins contact servers that users name, so they must not reach the
		// Kubernetes API through a name that resolves to it.
		protected, err := networkpolicy.APIServerAddrs(ctx, direct)
		if err != nil {
			return err
		}
		reports, err := observer.Dial(c.String("observer-addr"), c.String("observer-token-file"))
		if err != nil {
			return fmt.Errorf("create worker observer client: %w", err)
		}
		defer reports.Close()
		connector := &link.Connector{
			Server:     connection.GatewayAddress,
			ServerID:   connection.GatewayID,
			ClusterUID: connection.ClusterUID,
			Version:    c.String("worker-version"),
			Proxy:      c.String("gateway-proxy"),
			Authoring:  authoring,
			Observer:   linkpb.NewObservationReportsClient(reports),
		}
		connector.Status = workerruntime.Register(ctx, connector, workerruntime.Config{
			Observations: runtimepb.NewObservationsClient(reports),
			Delegations: gateway.NewWorkerDelegations(
				ctx, direct, namespace, c.String("service-account"), c.String("delegation-namespace"),
				c.String("inference-secret-store-name"),
			),
			Compute:         metrics,
			WorkflowResults: workflowResults,
			WorkflowObjects: workflow.Objects{Files: files, Bucket: store.Bucket},
			Queues:          queues,
			Skills:          skills,
			StepFiles: &workerruntime.StepFiles{
				Batches:        local.GetAPIReader(),
				Files:          files,
				Signer:         s3.NewPresignClient(files),
				Bucket:         store.Bucket,
				PublicEndpoint: c.String("files-public-endpoint"),
			},
			OpenBao:   bao.KVv2(c.String("openbao-secret-mount-path")),
			Client:    local.GetClient(),
			APIReader: local.GetAPIReader(),
			Kube:      kube,
			Destinations: networkpolicy.Destinations{
				Private:             true,
				ProtectedNamespaces: networkpolicy.InfrastructureNamespaces(namespace, c.String("openbao-addr")),
				ProtectedAddrs:      protected,
			},
			Namespace: namespace,
			Updates:   c.Bool("automatic-updates"),
		})
		group.Go(func() error { return workflowResults.Monitor(ctx) })
		group.Go(func() error { return local.Start(ctx) })
		tools := &http.Server{
			Addr:              c.String("tools-addr"),
			Handler:           handler,
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       30 * time.Second,
			IdleTimeout:       time.Minute,
			BaseContext:       func(net.Listener) context.Context { return ctx },
		}
		group.Go(func() error {
			if err := tools.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		})
		group.Go(func() error {
			// Local tools stay available while SPIRE waits for the control plane.
			addr := workloadapi.WithAddr(c.String("spiffe-workload-api"))
			identity, err := workloadapi.NewX509Source(ctx, workloadapi.WithClientOptions(addr))
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
			defer identity.Close()
			connector.Identity = identity
			connector.Run(ctx)
			return nil
		})
		group.Go(func() error {
			<-ctx.Done()
			_ = tools.Close()
			return nil
		})
		return group.Wait()
	},
}

var workerObserveCmd = &cli.Command{
	Name:  "observe",
	Usage: "Record what agents do in this cluster",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:  "data-dir",
			Usage: "Volume that only this observer mounts",
			Value: "/var/lib/agentz/observer",
		},
		&cli.StringFlag{
			Name:     "capacity",
			Usage:    "Size of the volume, as a Kubernetes quantity",
			Required: true,
		},
		&cli.DurationFlag{
			Name:  "retention",
			Usage: "How long captured model and tool content is kept",
			Value: 30 * 24 * time.Hour,
		},
		&cli.StringFlag{
			Name:  "addr",
			Usage: "Listen address for the worker",
			Value: ":8092",
		},
		&cli.StringFlag{
			Name:     "namespace",
			Usage:    "Namespace of the AgentZ release",
			Required: true,
			Sources:  cli.EnvVars("POD_NAMESPACE"),
		},
		&cli.StringFlag{
			Name:  "caller-audience",
			Usage: "Audience required on the worker token",
			Value: "agentz-observer",
		},
		&cli.StringFlag{
			Name:     "caller-service-account",
			Usage:    "ServiceAccount in the release namespace that may call",
			Required: true,
		},
		&cli.StringFlag{
			Name:  "kubearmor-relay-addr",
			Usage: "KubeArmor relay gRPC address. Process and file activity is off without it",
		},
		&cli.StringFlag{
			Name:  "hubble-relay-addr",
			Usage: "Hubble relay gRPC address. Network activity is off without it",
		},
		&cli.StringFlag{
			Name:  "otlp-trace-grpc-addr",
			Usage: "OTLP listen address for agents",
			Value: observer.DefaultOTLPTraceGRPCAddr,
		},
		&cli.StringFlag{
			Name:  "otlp-app-grpc-addr",
			Usage: "OTLP listen address for gateways. Expose it only behind ingress isolation",
			Value: observer.DefaultOTLPAppGRPCAddr,
		},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		capacity, err := resource.ParseQuantity(c.String("capacity"))
		if err != nil {
			return fmt.Errorf("parse capacity: %w", err)
		}
		cfg, live, err := kubeClient(agentzv1alpha1.AddToScheme, metav1.AddMetaToScheme)
		if err != nil {
			return err
		}
		kube, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			return fmt.Errorf("create Kubernetes clientset: %w", err)
		}
		cached, err := cache.New(cfg, cache.Options{Scheme: live.Scheme()})
		if err != nil {
			return fmt.Errorf("create Kubernetes cache: %w", err)
		}
		agents := &metav1.PartialObjectMetadata{}
		agents.SetGroupVersionKind(agentzv1alpha1.SchemeGroupVersion.WithKind("Agent"))
		for _, watched := range []client.Object{agents, &agentzv1alpha1.Installation{}} {
			_, err = cached.GetInformer(ctx, watched, cache.BlockUntilSynced(false))
			if err != nil {
				return fmt.Errorf("watch %T: %w", watched, err)
			}
		}
		watching := make(chan error, 1)
		go func() {
			watching <- cached.Start(ctx)
			stop()
		}()
		if !cached.WaitForCacheSync(ctx) {
			return errors.Join(errors.New("the cluster's agents could not be read"), <-watching)
		}

		namespace := c.String("namespace")
		caller := "system:serviceaccount:" + namespace + ":" + c.String("caller-service-account")
		server := grpc.NewServer(observer.AdmitWorker(kube, c.String("caller-audience"), caller)...)
		healthpb.RegisterHealthServer(server, health.NewServer())
		var listen net.ListenConfig
		listener, err := listen.Listen(ctx, "tcp", c.String("addr"))
		if err != nil {
			return fmt.Errorf("listen for the worker: %w", err)
		}
		err = observer.ServeWorker(ctx, observer.WorkerConfig{
			Config: observer.Config{
				KubeArmorRelayAddr:      c.String("kubearmor-relay-addr"),
				HubbleRelayAddr:         c.String("hubble-relay-addr"),
				OTLPTraceGRPCAddr:       c.String("otlp-trace-grpc-addr"),
				OTLPAppGRPCAddr:         c.String("otlp-app-grpc-addr"),
				OTLPTraceMaxMessageSize: observer.DefaultOTLPTraceMaxMessageSize,
				BatchSize:               observer.DefaultBatchSize,
				FlushInterval:           observer.DefaultFlushInterval,
			},
			Dir:       c.String("data-dir"),
			Capacity:  capacity.Value(),
			Retention: c.Duration("retention"),
			Cached:    cached,
			Live:      live,
			Server:    server,
			Listener:  listener,
		})
		stop()
		return errors.Join(err, <-watching)
	},
}

var workerUpdateCmd = &cli.Command{
	Name:  "update",
	Usage: "Upgrade this worker to the release its administrator authorized",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:     "release",
			Usage:    "Helm release of the worker",
			Required: true,
		},
		&cli.StringFlag{
			Name:     "namespace",
			Usage:    "Namespace of the Helm release",
			Required: true,
			Sources:  cli.EnvVars("POD_NAMESPACE"),
		},
		&cli.StringFlag{
			Name:     "chart",
			Usage:    "OCI repository of the worker chart, starting with oci://",
			Required: true,
		},
		&cli.StringFlag{
			Name:    "authorized-release",
			Usage:   "Release to install, as VERSION@sha256:DIGEST",
			Sources: cli.EnvVars("AGENTZ_AUTHORIZED_RELEASE"),
		},
		&cli.StringFlag{
			Name:     "pod-uid",
			Usage:    "UID of this pod",
			Required: true,
			Sources:  cli.EnvVars("POD_UID"),
		},
		&cli.StringFlag{
			Name:  "registry-config",
			Usage: "Docker configuration with credentials for the chart's registry",
		},
		&cli.BoolFlag{
			Name:  "registry-insecure",
			Usage: "Reach the chart's registry over plain HTTP",
		},
		&cli.DurationFlag{
			Name:  "rollout-timeout",
			Usage: "How long the new release may take to start",
			Value: 10 * time.Minute,
		},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		_, kube, err := kubeClient(corev1.AddToScheme, appsv1.AddToScheme, agentzv1alpha1.AddToScheme)
		if err != nil {
			return err
		}
		// Fields are owned by the name of the client. Under another name this
		// would conflict with the administrator's own Helm commands.
		helmkube.ManagedFieldsManager = "helm"
		settings := helmcli.New()
		settings.SetNamespace(c.String("namespace"))
		helm := action.NewConfiguration(action.ConfigurationSetLogger(slog.Default().Handler()))
		err = helm.Init(settings.RESTClientGetter(), c.String("namespace"), "secret")
		if err != nil {
			return fmt.Errorf("open the Helm release: %w", err)
		}
		var opts []registry.ClientOption
		if path := c.String("registry-config"); path != "" {
			opts = append(opts, registry.ClientOptCredentialsFile(path))
		}
		if c.Bool("registry-insecure") {
			opts = append(opts, registry.ClientOptPlainHTTP())
		}
		if helm.RegistryClient, err = registry.NewClient(opts...); err != nil {
			return fmt.Errorf("create registry client: %w", err)
		}

		// An interrupted update leaves evidence for the next check, so signals
		// need no handling here.
		update := updater.Updater{
			Config: updater.Config{
				Release:        c.String("release"),
				Namespace:      c.String("namespace"),
				Chart:          c.String("chart"),
				Authorized:     c.String("authorized-release"),
				PodUID:         c.String("pod-uid"),
				RolloutTimeout: c.Duration("rollout-timeout"),
			},
			Client: kube,
			Helm:   helm,
		}
		return update.Run(ctx)
	},
}

// kubeClient connects to the API server, without a cache, with the given types.
func kubeClient(types ...func(*runtime.Scheme) error) (*rest.Config, client.Client, error) {
	scheme := runtime.NewScheme()
	for _, add := range types {
		if err := add(scheme); err != nil {
			return nil, nil, fmt.Errorf("register Kubernetes types: %w", err)
		}
	}
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("load Kubernetes config: %w", err)
	}
	kube, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return nil, nil, fmt.Errorf("create Kubernetes client: %w", err)
	}
	return cfg, kube, nil
}
