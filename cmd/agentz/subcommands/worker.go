package subcommands

import (
	"context"
	"errors"
	"fmt"

	"github.com/urfave/cli/v3"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/enrollment"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// WorkerCmd runs AgentZ components inside a customer cluster.
var WorkerCmd = &cli.Command{
	Name:     "worker",
	Usage:    "Customer cluster worker",
	Commands: []*cli.Command{workerEnrollCmd, workerConnectCmd, workerServeCmd, workerObserveCmd, workerUpdateCmd},
}

var workerEnrollCmd = &cli.Command{
	Name:  "enroll",
	Usage: "Join this cluster to its AgentZ installation",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:  "invitation-file",
			Usage: "Invitation copied from AgentZ",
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
		scheme := runtime.NewScheme()
		if err := errors.Join(corev1.AddToScheme(scheme), agentzv1alpha1.AddToScheme(scheme)); err != nil {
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
		return enrollment.Join(ctx, kube, enrollment.JoinConfig{
			InvitationFile: c.String("invitation-file"),
			IdentityDir:    c.String("identity-dir"),
			OutputDir:      c.String("output-dir"),
			SocketPath:     c.String("socket-path"),
		})
	},
}
