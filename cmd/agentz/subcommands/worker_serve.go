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

	"github.com/accuknox/agentz/internal/compute"
	"github.com/accuknox/agentz/internal/gateway"
	"github.com/accuknox/agentz/internal/skill"
	"github.com/accuknox/agentz/internal/workflow/results"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/urfave/cli/v3"
	"golang.org/x/sync/errgroup"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"
	visibility "sigs.k8s.io/kueue/client-go/clientset/versioned/typed/visibility/v1beta2"

	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/link/linkpb"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/openbao"
	workerruntime "github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

var workerServeCmd = &cli.Command{
	Name:  "serve",
	Usage: "Serve the operations AgentZ runs in this cluster",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:  "delegation-namespace",
			Usage: "Namespace of the private delegations gateway",
		},
		&cli.StringFlag{
			Name:  "runtime-service-account",
			Usage: "Runtime ServiceAccount in the release namespace",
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
			Name:  "addr",
			Usage: "Listen address",
			Value: ":8090",
		},
		&cli.StringFlag{
			Name:     "namespace",
			Usage:    "Namespace of the AgentZ release",
			Required: true,
			Sources:  cli.EnvVars("POD_NAMESPACE"),
		},
		&cli.StringFlag{
			Name:  "caller-audience",
			Usage: "Audience required on the connector's token",
			Value: "agentz-runtime",
		},
		&cli.StringFlag{
			Name:     "caller-service-account",
			Usage:    "Connector ServiceAccount in the release namespace",
			Required: true,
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
		scheme := runtime.NewScheme()
		err := errors.Join(
			gateway.AddDelegationTypes(scheme), clientgoscheme.AddToScheme(scheme), agentzv1alpha1.AddToScheme(scheme),
			kueue.AddToScheme(scheme), wfv1.AddToScheme(scheme),
		)
		if err != nil {
			return fmt.Errorf("register Kubernetes types: %w", err)
		}
		restConfig, err := ctrl.GetConfig()
		if err != nil {
			return fmt.Errorf("load Kubernetes config: %w", err)
		}
		namespace := c.String("namespace")
		local, err := cluster.New(restConfig, func(o *cluster.Options) {
			o.Scheme = scheme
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
		direct, err := client.New(restConfig, client.Options{Scheme: scheme})
		if err != nil {
			return err
		}
		if err := local.GetCache().IndexField(ctx, &agentzv1alpha1.StepRun{}, workerruntime.ActiveChatIndex, workerruntime.ActiveStepChats); err != nil {
			return err
		}
		group, ctx := errgroup.WithContext(ctx)
		authoring := link.NewAuthoring(ctx)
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
		observer, err := workerruntime.Dial(c.String("observer-addr"), c.String("observer-token-file"))
		if err != nil {
			return fmt.Errorf("create worker observer client: %w", err)
		}
		defer observer.Close()
		server := workerruntime.NewServer(ctx, workerruntime.Config{
			Observations: runtimepb.NewObservationsClient(observer),
			Delegations: gateway.NewWorkerDelegations(
				ctx, direct, namespace, c.String("runtime-service-account"), c.String("delegation-namespace"),
				c.String("inference-secret-store-name"),
			),
			Compute:         metrics,
			WorkflowResults: workflowResults,
			Queues:          queues,
			SkillStore:      store,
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
			Audience:  c.String("caller-audience"),
			Updates:   c.Bool("automatic-updates"),
			Caller:    "system:serviceaccount:" + namespace + ":" + c.String("caller-service-account"),
		})

		linkpb.RegisterAuthoringServer(server, authoring)
		var listen net.ListenConfig
		listener, err := listen.Listen(ctx, "tcp", c.String("addr"))
		if err != nil {
			return fmt.Errorf("listen for the connector: %w", err)
		}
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
			slog.InfoContext(ctx, "serving cluster operations", slog.String("addr", listener.Addr().String()))
			return server.Serve(listener)
		})
		group.Go(func() error {
			<-ctx.Done()
			_ = tools.Close()
			workerruntime.Drain(server)
			return nil
		})
		return group.Wait()
	},
}
