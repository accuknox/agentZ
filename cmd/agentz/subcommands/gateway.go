package subcommands

import (
	"context"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/accuknox/agentz/internal/enrollment"
	"github.com/accuknox/agentz/internal/gateway"
	"github.com/accuknox/agentz/internal/skill"
)

// GatewayCmd runs the HTTP API gateway.
var GatewayCmd = &cli.Command{
	Name:     "gateway",
	Usage:    "AgentZ gateway",
	Commands: []*cli.Command{gatewayServeCmd},
}

var gatewayServeCmd = &cli.Command{
	Name:  "serve",
	Usage: "Run the gateway HTTP server",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:  "copilot-studio-base-url",
			Usage: "Public HTTPS gateway origin for Copilot Studio webhooks",
		},
		&cli.StringFlag{
			Name:  "copilot-studio-audience",
			Usage: "Entra resource application ID. Setting it enables Copilot Studio",
		},
		&cli.StringFlag{
			Name:  "prometheus-url",
			Usage: "Private Prometheus service URL for agent compute metrics",
		},
		&cli.StringFlag{
			Name:  "spiffe-workload-api",
			Usage: "SPIFFE Workload API address. Setting it enables customer clusters",
		},
		&cli.StringFlag{
			Name:  "cluster-addr",
			Usage: "Listen address for customer cluster connections",
			Value: ":8443",
		},
		&cli.StringFlag{
			Name:  "cluster-relay-addr",
			Usage: "Private listen address for the other gateway replicas",
			Value: ":8444",
		},
		&cli.StringFlag{
			Name:    "cluster-advertise-addr",
			Usage:   "Pod host and port where the other gateway replicas reach the relay",
			Sources: cli.EnvVars("AGENTZ_CLUSTER_ADVERTISE_ADDR"),
		},
		&cli.StringFlag{
			Name:  "spire-server-addr",
			Usage: "Private SPIRE Server API host and port",
		},
		&cli.StringFlag{
			Name:  "spire-public-addr",
			Usage: "SPIRE Server host and port that customer clusters reach",
		},
		&cli.StringFlag{
			Name:  "cluster-public-addr",
			Usage: "Gateway host and port that customer clusters connect to",
		},
		&cli.StringFlag{
			Name:  "guardrail-stub-url",
			Usage: "Private completion stub URL used by guardrail evaluations",
		},
		&cli.StringFlag{
			Name:  "delegation-namespace",
			Usage: "Private native MCP aggregator namespace",
		},
		&cli.StringFlag{
			Name:  "gateway-service-account-name",
			Usage: "Gateway workload ServiceAccount",
			Value: "gateway",
		},
		&cli.StringFlag{
			Name:  "gateway-service-account-namespace",
			Usage: "Gateway workload namespace",
			Value: "agentz-system",
		},
		&cli.StringFlag{
			Name:  "delegation-gateway-url",
			Usage: "Private delegated Agentgateway URL",
		},
		&cli.StringFlag{
			Name:    "coding-github-client-id",
			Usage:   "Coding GitHub App client ID shared with the web app",
			Sources: cli.EnvVars("CODING_GITHUB_CLIENT_ID"),
		},
		&cli.StringFlag{
			Name:    "coding-github-client-secret",
			Usage:   "Coding GitHub App client secret shared with the web app",
			Sources: cli.EnvVars("CODING_GITHUB_CLIENT_SECRET"),
		},
		&cli.StringFlag{
			Name:    "coding-github-encryption-key",
			Usage:   "64-character hex token encryption key shared with the web app",
			Sources: cli.EnvVars("CODING_GITHUB_ENCRYPTION_KEY"),
		},
		&cli.StringFlag{
			Name:   "addr",
			Usage:  "Listen address",
			Value:  gateway.DefaultListenAddr,
			Config: cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:   "opencode-addr",
			Usage:  "OpenCode listen address (disabled when empty)",
			Config: cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:     "postgres-dsn",
			Usage:    "PostgreSQL DSN for session history and agent listing",
			Required: true,
			Config:   cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:     "external-jwt-jwks-url",
			Usage:    "JWKS URL for external Better Auth bearer tokens",
			Required: true,
			Config:   cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:     "external-jwt-issuer",
			Usage:    "JWT issuer for external Better Auth bearer tokens",
			Required: true,
			Config:   cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:     "external-jwt-audience",
			Usage:    "JWT audience for external Better Auth bearer tokens",
			Required: true,
			Config:   cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:     "internal-k8s-token-audience",
			Usage:    "Audience required on internal Kubernetes service account bearer tokens",
			Required: true,
			Config:   cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:   "target-override",
			Usage:  "Override resolved backend target for local port-forward testing",
			Config: cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:  "browser-target-override",
			Usage: "Override browser target for local port-forward testing",
		},
		&cli.StringFlag{
			Name:   "inference-target-override",
			Usage:  "Override every owner's private inference gateway with a local port-forward host:port",
			Config: cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:   "filesystem-target-override",
			Usage:  "Override the filesystem target for local port-forward testing",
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
		&cli.DurationFlag{
			Name:  "mcp-probe-stale-after",
			Usage: "Maximum age of MCP probe results before they are treated as pending",
			Value: gateway.DefaultMCPProbeStaleAfter,
		},
		&cli.StringSliceFlag{
			Name:     "allowed-web-origin",
			Usage:    "Web origin allowed to call the gateway. Repeat for multiple origins",
			Required: true,
		},
		&cli.StringFlag{
			Name:     "skills-s3-endpoint",
			Usage:    "S3-compatible endpoint for immutable skill storage",
			Required: true,
			Config:   cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:   "skills-s3-public-endpoint",
			Usage:  "Skill storage bucket endpoint that browsers use to download workflow run files. Defaults to --skills-s3-endpoint",
			Config: cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:   "skills-s3-region",
			Usage:  "S3 region for immutable skill storage",
			Value:  "us-east-1",
			Config: cli.StringConfig{TrimSpace: true},
		},
		&cli.StringFlag{
			Name:     "skills-s3-bucket",
			Usage:    "S3 bucket for immutable skill storage",
			Required: true,
			Config:   cli.StringConfig{TrimSpace: true},
		},
	},
	Action: func(ctx context.Context, c *cli.Command) error {
		return gateway.Serve(ctx, gateway.Config{
			Addr:                           c.String("addr"),
			PrometheusURL:                  c.String("prometheus-url"),
			OpenCodeAddr:                   c.String("opencode-addr"),
			CodingGitHubClientID:           c.String("coding-github-client-id"),
			CodingGitHubClientSecret:       c.String("coding-github-client-secret"),
			CodingGitHubEncryptionKey:      c.String("coding-github-encryption-key"),
			PostgresDSN:                    c.String("postgres-dsn"),
			DelegationNamespace:            c.String("delegation-namespace"),
			DelegationGatewayURL:           c.String("delegation-gateway-url"),
			CopilotStudioBaseURL:           c.String("copilot-studio-base-url"),
			CopilotStudioAudience:          c.String("copilot-studio-audience"),
			GuardrailStubURL:               c.String("guardrail-stub-url"),
			GatewayServiceAccountName:      c.String("gateway-service-account-name"),
			GatewayServiceAccountNamespace: c.String("gateway-service-account-namespace"),
			ExternalJWTJWKSURL:             c.String("external-jwt-jwks-url"),
			ExternalJWTIssuer:              c.String("external-jwt-issuer"),
			ExternalJWTAudience:            c.String("external-jwt-audience"),
			InternalK8sTokenAudience:       c.String("internal-k8s-token-audience"),
			TargetOverride:                 c.String("target-override"),
			FilesystemTargetOverride:       c.String("filesystem-target-override"),
			InferenceTargetOverride:        c.String("inference-target-override"),
			BrowserTargetOverride:          c.String("browser-target-override"),
			OpenBaoAddr:                    c.String("openbao-addr"),
			OpenBaoSecretMountPath:         c.String("openbao-secret-mount-path"),
			OpenBaoK8sAuthRole:             c.String("openbao-k8s-auth-role"),
			OpenBaoK8sAuthMountPath:        c.String("openbao-k8s-auth-mount-path"),
			OpenBaoK8sAuthTokenPath:        c.String("openbao-k8s-auth-token-path"),
			MCPProbeStaleAfter:             c.Duration("mcp-probe-stale-after"),
			AllowedWebOrigins:              c.StringSlice("allowed-web-origin"),
			FilesPublicEndpoint:            c.String("skills-s3-public-endpoint"),
			SPIFFEWorkloadAPI:              c.String("spiffe-workload-api"),
			ClusterAddr:                    c.String("cluster-addr"),
			ClusterRelayAddr:               c.String("cluster-relay-addr"),
			ClusterAdvertiseAddr:           c.String("cluster-advertise-addr"),
			Enrollment: enrollment.AuthorityConfig{
				ServerAddr:           c.String("spire-server-addr"),
				PublicSPIREAddress:   c.String("spire-public-addr"),
				PublicGatewayAddress: c.String("cluster-public-addr"),
			},
			SkillStore: skill.Config{
				Endpoint:        c.String("skills-s3-endpoint"),
				Region:          c.String("skills-s3-region"),
				Bucket:          c.String("skills-s3-bucket"),
				AccessKeyID:     strings.TrimSpace(os.Getenv("AGENTZ_SKILLS_S3_ACCESS_KEY_ID")),
				SecretAccessKey: strings.TrimSpace(os.Getenv("AGENTZ_SKILLS_S3_SECRET_ACCESS_KEY")),
			},
		})
	},
}
