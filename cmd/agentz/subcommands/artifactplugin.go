package subcommands

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/urfave/cli/v3"

	"github.com/accuknox/agentz/internal/artifactplugin"
	"github.com/accuknox/agentz/internal/gateway/steps"
)

// ArtifactPluginCmd runs the AgentZ Argo artifact plugin. Argo starts it in
// step pods with its socket path as the last argument.
var ArtifactPluginCmd = &cli.Command{
	Name:      "artifact-plugin",
	Usage:     "Serve the Argo artifact plugin that moves step files through gateway-presigned URLs",
	ArgsUsage: "<socket>",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:     "gateway-url",
			Usage:    "Gateway base URL reachable from step pods",
			Required: true,
			Config:   cli.StringConfig{TrimSpace: true},
		},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		if c.Args().Len() != 1 {
			return errors.New("expected the plugin socket path")
		}
		ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
		return artifactplugin.Serve(ctx, c.Args().First(), &artifactplugin.Plugin{
			Gateway:   c.String("gateway-url"),
			TokenPath: steps.TokenPath,
			// Bounds every request, including a 5 GiB transfer.
			Client:  &http.Client{Timeout: 2 * time.Hour},
			Backoff: time.Second,
		})
	},
}
