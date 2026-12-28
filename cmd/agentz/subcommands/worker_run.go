package subcommands

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/accuknox/agentz/internal/workflow/results"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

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
		scheme := runtime.NewScheme()
		err = errors.Join(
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
			identity, err := workloadapi.NewX509Source(ctx, workloadapi.WithClientOptions(workloadapi.WithAddr(c.String("spiffe-workload-api"))))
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
