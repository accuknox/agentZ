package subcommands

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	"github.com/urfave/cli/v3"

	"github.com/accuknox/agentz/internal/subagent"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// SubagentCmd runs a WorkflowRun sub-agent step. Argo writes the step's
// prompt to a file and passes its path as the last argument.
var SubagentCmd = &cli.Command{
	Name:      "subagent",
	Usage:     "Run a sub-agent step with headless OpenCode and store its result, transcript and token usage",
	ArgsUsage: "<prompt file>",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:     "model",
			Usage:    "Sandbox model as provider/model",
			Required: true,
			Config:   cli.StringConfig{TrimSpace: true},
		},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		if c.Args().Len() != 1 {
			return errors.New("expected the prompt file")
		}
		ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
		return subagent.Run(ctx, subagent.Config{
			OpenCode: "opencode",
			Model:    c.String("model"),
			Prompt:   c.Args().First(),
			Outputs:  agentzv1alpha1.StepOutputsDir,
		})
	},
}
