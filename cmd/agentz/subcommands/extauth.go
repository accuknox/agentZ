package subcommands

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/urfave/cli/v3"

	"github.com/accuknox/agentz/internal/extauth"
	"github.com/accuknox/agentz/internal/networkpolicy"
)

// destinations reads the limits on the hosts that tenants may name.
func destinations(c *cli.Command) (networkpolicy.Destinations, error) {
	allowed := networkpolicy.Destinations{Private: c.Bool("private-destinations")}
	for _, value := range c.StringSlice("protected-address") {
		addr, err := netip.ParseAddr(value)
		if err != nil {
			return allowed, fmt.Errorf("protected address: %w", err)
		}
		allowed.ProtectedAddrs = append(allowed.ProtectedAddrs, addr)
	}
	return allowed, nil
}

// ExtAuthCmd runs the MCP ext-auth gRPC service.
var ExtAuthCmd = &cli.Command{
	Name:     "extauth",
	Usage:    "MCP external authorization service",
	Commands: []*cli.Command{extAuthServeCmd},
}

var extAuthServeCmd = &cli.Command{
	Name:  "serve",
	Usage: "Run the MCP ext-auth gRPC service",
	Flags: []cli.Flag{
		&cli.BoolFlag{
			Name:  "delegation-enabled",
			Usage: "Enable owner-local delegated authorization on port 18084",
		},
		&cli.BoolFlag{
			Name:  "private-destinations",
			Usage: "Reach servers on private networks. Set only on a customer cluster",
		},
		&cli.StringSliceFlag{
			Name:  "protected-address",
			Usage: "Address that tenant destinations must not resolve to. Repeatable",
		},
		&cli.StringFlag{
			Name:   "addr",
			Usage:  "Listen address",
			Value:  extauth.DefaultListenAddr,
			Config: cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:   "namespace",
			Usage:  "Kubernetes namespace that owns MCP resources",
			Value:  extauth.DefaultNamespace,
			Config: cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:     "openbao-addr",
			Usage:    "OpenBao server address (e.g. http://openbao:8200)",
			Required: true,
			Config:   cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:     "openbao-secret-mount-path",
			Usage:    "OpenBao KV v2 secret engine mount path",
			Required: true,
			Config:   cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:     "openbao-k8s-auth-role",
			Usage:    "OpenBao Kubernetes auth role name",
			Required: true,
			Config:   cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:   "openbao-k8s-auth-mount-path",
			Usage:  "OpenBao Kubernetes auth mount path",
			Value:  "kubernetes",
			Config: cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:   "openbao-k8s-auth-token-path",
			Usage:  "Path to Kubernetes service account JWT for OpenBao auth. Defaults to in-pod path.",
			Value:  "/var/run/secrets/kubernetes.io/serviceaccount/token",
			Config: cli.StringConfig{TrimSpace: true},
		},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		allowed, err := destinations(c)
		if err != nil {
			return err
		}
		return extauth.Serve(ctx, extauth.Config{
			Destinations:            allowed,
			Addr:                    c.String("addr"),
			DelegationEnabled:       c.Bool("delegation-enabled"),
			Namespace:               c.String("namespace"),
			OpenBaoAddr:             c.String("openbao-addr"),
			OpenBaoSecretMountPath:  c.String("openbao-secret-mount-path"),
			OpenBaoK8sAuthRole:      c.String("openbao-k8s-auth-role"),
			OpenBaoK8sAuthMountPath: c.String("openbao-k8s-auth-mount-path"),
			OpenBaoK8sAuthTokenPath: c.String("openbao-k8s-auth-token-path"),
		})
	},
}
