package subcommands

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os/signal"
	"syscall"
	"time"

	"github.com/urfave/cli/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/observer"
	workerruntime "github.com/accuknox/agentz/internal/runtime"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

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
			Usage: "Listen address for the connector and runtime",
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
			Usage: "Audience required on callers' tokens",
			Value: "agentz-runtime",
		},
		&cli.StringSliceFlag{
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
		scheme := runtime.NewScheme()
		if err := errors.Join(agentzv1alpha1.AddToScheme(scheme), metav1.AddMetaToScheme(scheme)); err != nil {
			return fmt.Errorf("register Kubernetes types: %w", err)
		}
		cfg, err := ctrl.GetConfig()
		if err != nil {
			return fmt.Errorf("load Kubernetes config: %w", err)
		}
		live, err := client.New(cfg, client.Options{Scheme: scheme})
		if err != nil {
			return fmt.Errorf("create Kubernetes client: %w", err)
		}
		kube, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			return fmt.Errorf("create Kubernetes clientset: %w", err)
		}
		cached, err := cache.New(cfg, cache.Options{Scheme: scheme})
		if err != nil {
			return fmt.Errorf("create Kubernetes cache: %w", err)
		}
		agents := &metav1.PartialObjectMetadata{}
		agents.SetGroupVersionKind(agentzv1alpha1.SchemeGroupVersion.WithKind("Agent"))
		for _, watched := range []client.Object{agents, &agentzv1alpha1.Installation{}} {
			if _, err := cached.GetInformer(ctx, watched, cache.BlockUntilSynced(false)); err != nil {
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
		var callers []string
		for _, name := range c.StringSlice("caller-service-account") {
			callers = append(callers, "system:serviceaccount:"+namespace+":"+name)
		}
		server := grpc.NewServer(workerruntime.AdmitCallers(kube, c.String("caller-audience"), callers...)...)
		healthpb.RegisterHealthServer(server, health.NewServer())
		var listen net.ListenConfig
		listener, err := listen.Listen(ctx, "tcp", c.String("addr"))
		if err != nil {
			return fmt.Errorf("listen for the connector: %w", err)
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
