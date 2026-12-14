package subcommands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/urfave/cli/v3"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// StepCmd runs a WorkflowRun step's command, so that the step's timeout
// counts only the time its command runs, never its pod's start-up.
var StepCmd = &cli.Command{
	Name:      "step",
	Usage:     "Run a WorkflowRun step's command and stop it once it has run for its timeout",
	ArgsUsage: "-- <command> [args...]",
	Flags: []cli.Flag{
		&cli.IntFlag{
			Name:     "timeout",
			Usage:    "Seconds the command may run",
			Required: true,
		},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		if c.Args().Len() == 0 {
			return errors.New("expected the command")
		}
		ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
		timeout := time.Duration(c.Int("timeout")) * time.Second
		code, err := runStep(ctx, timeout, agentzv1alpha1.StepStopGraceSeconds*time.Second, c.Args().Slice())
		if err != nil {
			return err
		}
		if err := writeStepPreview(); err != nil {
			return fmt.Errorf("save step result preview: %w", err)
		}
		return cli.Exit("", code)
	},
}

func writeStepPreview() error {
	file, err := os.Open(agentzv1alpha1.StepResultFile)
	if err != nil {
		return err
	}
	defer file.Close()
	// Carry one extra byte so readers know the preview was truncated.
	preview, err := io.ReadAll(io.LimitReader(file, agentzv1alpha1.StepPreviewBytes+1))
	if err != nil {
		return err
	}
	return os.WriteFile(agentzv1alpha1.StepPreviewFile, preview, 0600)
}

// runStep runs argv in its own process group. Once argv has run for timeout
// or ctx ends, it sends the group SIGTERM, then SIGKILL after grace. A
// command stopped for its timeout exits with StepTimedOutExitCode, or 137 if
// it had to be killed, whatever its own status. This way a step never
// succeeds past its timeout. Otherwise runStep returns the command's status
// as a shell reports it.
func runStep(ctx context.Context, timeout, grace time.Duration, argv []string) (int, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	group := -cmd.Process.Pid
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	var timedOut, killed bool
	var kill <-chan time.Time
	stop := func() {
		if kill == nil {
			_ = syscall.Kill(group, syscall.SIGTERM)
			kill = time.After(grace)
		}
	}
	canceled := ctx.Done()
	for {
		select {
		case <-deadline.C:
			timedOut = true
			fmt.Fprintf(os.Stderr, "agentz: timed out after %s, stopping the step\n", timeout)
			stop()
		case <-canceled:
			canceled = nil
			stop()
		case <-kill:
			killed = true
			_ = syscall.Kill(group, syscall.SIGKILL)
		case <-exited:
			if kill != nil {
				// Processes the command left behind would keep the step's
				// log open.
				_ = syscall.Kill(group, syscall.SIGKILL)
			}
			switch status := cmd.ProcessState.Sys().(syscall.WaitStatus); {
			case timedOut && killed:
				return 128 + int(syscall.SIGKILL), nil
			case timedOut:
				return agentzv1alpha1.StepTimedOutExitCode, nil
			case status.Signaled():
				return 128 + int(status.Signal()), nil
			default:
				return status.ExitStatus(), nil
			}
		}
	}
}
