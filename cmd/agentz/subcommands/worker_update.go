package subcommands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/urfave/cli/v3"
	"helm.sh/helm/v4/pkg/action"
	helmcli "helm.sh/helm/v4/pkg/cli"
	helmkube "helm.sh/helm/v4/pkg/kube"
	"helm.sh/helm/v4/pkg/registry"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/updater"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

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
		scheme := runtime.NewScheme()
		if err := errors.Join(corev1.AddToScheme(scheme), appsv1.AddToScheme(scheme), agentzv1alpha1.AddToScheme(scheme)); err != nil {
			return fmt.Errorf("register Kubernetes types: %w", err)
		}
		cfg, err := ctrl.GetConfig()
		if err != nil {
			return fmt.Errorf("load Kubernetes config: %w", err)
		}
		kube, err := ctrlclient.New(cfg, ctrlclient.Options{Scheme: scheme})
		if err != nil {
			return fmt.Errorf("create Kubernetes client: %w", err)
		}

		// Fields are owned by the name of the client. Under another name this
		// would conflict with the administrator's own Helm commands.
		helmkube.ManagedFieldsManager = "helm"
		settings := helmcli.New()
		settings.SetNamespace(c.String("namespace"))
		helm := action.NewConfiguration(action.ConfigurationSetLogger(slog.Default().Handler()))
		if err := helm.Init(settings.RESTClientGetter(), c.String("namespace"), "secret"); err != nil {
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
