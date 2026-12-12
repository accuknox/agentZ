/*
Copyright 2026 AccuKnox Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	// import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	"github.com/go-logr/logr"
	"github.com/urfave/cli/v3"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/accuknox/agentz/cmd/agentz/subcommands"
)

type silentExitCoder interface {
	ExitCode() int
	Silent() bool
}

func newLogger(level, format string, withSource bool) *slog.Logger {
	var slogLvl slog.Level
	switch level {
	case "debug":
		slogLvl = slog.LevelDebug
	case "warn":
		slogLvl = slog.LevelWarn
	case "error":
		slogLvl = slog.LevelError
	default:
		slogLvl = slog.LevelInfo
	}

	opts := &slog.HandlerOptions{Level: slogLvl, AddSource: withSource}
	if format == "json" {
		return slog.New(slog.NewJSONHandler(os.Stderr, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stderr, opts))
}

var cmd = &cli.Command{
	Name:                  "agentz",
	Usage:                 "Zero-trust agentic AI platform. Secure by design.",
	EnableShellCompletion: true,
	Authors:               []any{"Murtaza U <murtaza@accuknox.com>"},
	ExitErrHandler: func(_ context.Context, _ *cli.Command, err error) {
		if e, ok := err.(silentExitCoder); ok && e.Silent() {
			os.Exit(e.ExitCode())
		}
		cli.HandleExitCoder(err)
	},
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:  "delegation-namespace",
			Usage: "Private native MCP aggregator namespace",
		},
		&cli.StringFlag{
			Name:   "log-level",
			Usage:  "Set log level: debug, info, warn, error",
			Value:  "info",
			Config: cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:   "log-format",
			Usage:  "Set log format: text, json",
			Value:  "text",
			Config: cli.StringConfig{TrimSpace: true},
		},
		&cli.BoolFlag{
			Name:  "log-with-source",
			Usage: "Include source file and line number in log messages",
		},
	},
	Commands: []*cli.Command{
		subcommands.ArtifactPluginCmd,
		subcommands.SubagentCmd,
		subcommands.StepCmd,
		subcommands.ExtAuthCmd,
		subcommands.FilesystemCmd,
		subcommands.ManagerCmd,
		subcommands.MigrateCmd,
		subcommands.GatewayCmd,
		subcommands.ObserverCmd,
		subcommands.SkillCmd,
		subcommands.SinjectorCmd,
		subcommands.WorkflowCmd,
	},
	Before: func(ctx context.Context, c *cli.Command) (context.Context, error) {
		level := c.String("log-level")
		if level != "debug" && level != "info" && level != "warn" && level != "error" {
			return ctx, fmt.Errorf("invalid log level %q", level)
		}
		format := c.String("log-format")
		if format != "text" && format != "json" {
			return ctx, fmt.Errorf("invalid log format %q", format)
		}
		withSource := c.Bool("log-with-source")
		slog.SetDefault(newLogger(level, format, withSource))
		ctrl.SetLogger(logr.FromSlogHandler(slog.Default().Handler()))
		return ctx, nil
	},
}

func main() {
	ctx := context.Background()
	err := cmd.Run(ctx, os.Args)
	if err != nil {
		slog.ErrorContext(ctx, err.Error())
		os.Exit(1)
	}
}
