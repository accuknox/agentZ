package subcommands

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/spiffe/go-spiffe/v2/workloadapi"
	"github.com/urfave/cli/v3"

	"github.com/accuknox/agentz/internal/enrollment"
	"github.com/accuknox/agentz/internal/link"
	workerruntime "github.com/accuknox/agentz/internal/runtime"
)

var workerConnectCmd = &cli.Command{
	Name:  "connect",
	Usage: "Keep this cluster connected to AgentZ",
	Flags: []cli.Flag{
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
			Name:     "runtime-addr",
			Usage:    "Host and port of the worker runtime",
			Required: true,
		},
		&cli.StringFlag{
			Name:     "observer-addr",
			Usage:    "Host and port of the worker observer",
			Required: true,
		},
		&cli.StringFlag{
			Name:  "runtime-token-file",
			Usage: "ServiceAccount token accepted by the worker runtime and observer",
			Value: "/var/run/secrets/agentz/runtime/token",
		},
		&cli.StringFlag{
			Name:     "worker-version",
			Usage:    "Installed AgentZ worker release, shown to administrators",
			Required: true,
		},
		&cli.StringFlag{
			Name:  "health-addr",
			Usage: "Listen address for liveness and readiness",
			Value: ":8081",
		},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		connection, err := enrollment.ReadConnection(c.String("connection-file"))
		if err != nil {
			return err
		}
		runtime, err := workerruntime.Dial(c.String("runtime-addr"), c.String("runtime-token-file"))
		if err != nil {
			return fmt.Errorf("create worker runtime client: %w", err)
		}
		defer runtime.Close()
		observer, err := workerruntime.Dial(c.String("observer-addr"), c.String("runtime-token-file"))
		if err != nil {
			return fmt.Errorf("create worker observer client: %w", err)
		}
		defer observer.Close()

		connector := &link.Connector{
			Server:     connection.GatewayAddress,
			ServerID:   connection.GatewayID,
			ClusterUID: connection.ClusterUID,
			Version:    c.String("worker-version"),
			Runtime:    runtime,
			Observer:   observer,
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/healthz", func(http.ResponseWriter, *http.Request) {})
		mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
			if !connector.Connected() {
				http.Error(w, "not connected to AgentZ", http.StatusServiceUnavailable)
			}
		})
		health := &http.Server{
			Addr:              c.String("health-addr"),
			Handler:           mux,
			ReadHeaderTimeout: 5 * time.Second,
		}
		served := make(chan error, 1)
		go func() {
			err := health.ListenAndServe()
			stop()
			served <- err
		}()

		// The SPIRE Agent starts alongside, so this waits for its first certificate.
		identity, err := workloadapi.NewX509Source(
			ctx, workloadapi.WithClientOptions(workloadapi.WithAddr(c.String("spiffe-workload-api"))),
		)
		if err == nil {
			defer identity.Close()
			connector.Identity = identity
			connector.Run(ctx)
		} else if ctx.Err() != nil {
			err = nil
		}
		closeErr := health.Close()
		if serveErr := <-served; !errors.Is(serveErr, http.ErrServerClosed) {
			return errors.Join(err, serveErr)
		}
		return errors.Join(err, closeErr)
	},
}
