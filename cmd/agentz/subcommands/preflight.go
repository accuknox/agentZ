package subcommands

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	"github.com/urfave/cli/v3"
	corev1 "k8s.io/api/core/v1"

	"github.com/accuknox/agentz/internal/preflight"
)

// PreflightCmd verifies worker prerequisites. The worker chart runs it as a
// Helm test.
var PreflightCmd = &cli.Command{
	Name:     "preflight",
	Usage:    "Verify that a cluster can run an AgentZ worker",
	Commands: []*cli.Command{preflightRunCmd, preflightVolumeCmd, preflightEgressCmd},
}

var preflightRunCmd = &cli.Command{
	Name:  "run",
	Usage: "Run every check from inside the cluster",
	Flags: []cli.Flag{
		&cli.StringFlag{Name: "config", Usage: "Path to preflight.yaml", Required: true},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		cfg, err := preflight.Load(c.String("config"))
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM)
		defer stop()
		return preflight.Run(ctx, cfg)
	},
}

var preflightVolumeCmd = &cli.Command{
	Name:   "volume",
	Usage:  "Check a mounted volume from a probe pod",
	Hidden: true,
	Flags: []cli.Flag{
		&cli.StringFlag{Name: "dir", Required: true},
		&cli.StringFlag{Name: "marker", Required: true},
		&cli.BoolFlag{Name: "write"},
		&cli.BoolFlag{Name: "hold"},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM)
		defer stop()
		return terminate(preflight.Volume(ctx, c.String("dir"), c.String("marker"), c.Bool("write"), c.Bool("hold")))
	},
}

var preflightEgressCmd = &cli.Command{
	Name:   "egress",
	Usage:  "Check enforced egress from a probe pod",
	Hidden: true,
	Flags: []cli.Flag{
		&cli.StringSliceFlag{Name: "allowed"},
		&cli.StringSliceFlag{Name: "denied"},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		return terminate(preflight.Egress(ctx, c.StringSlice("allowed"), c.StringSlice("denied")))
	},
}

// terminate leaves err where preflight reads the outcome of its probe pods.
func terminate(err error) error {
	if err == nil {
		return nil
	}
	return errors.Join(err, os.WriteFile(corev1.TerminationMessagePathDefault, []byte(err.Error()), 0o600))
}
