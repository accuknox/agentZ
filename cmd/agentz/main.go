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
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	// import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	agentgatewayclientset "github.com/agentgateway/agentgateway/controller/pkg/client/clientset/versioned"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	cmapi "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmclientset "github.com/cert-manager/cert-manager/pkg/client/clientset/versioned"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	externalsecretsv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/go-logr/logr"
	"github.com/urfave/cli/v3"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	"github.com/accuknox/agentz/cmd/agentz/subcommands"
	"github.com/accuknox/agentz/internal/controller/agent"
	guardrailcontroller "github.com/accuknox/agentz/internal/controller/guardrail"
	inferencepoolcontroller "github.com/accuknox/agentz/internal/controller/inferencepool"
	inferenceprovidercontroller "github.com/accuknox/agentz/internal/controller/inferenceprovider"
	"github.com/accuknox/agentz/internal/controller/mcpconn"
	sandboxcontroller "github.com/accuknox/agentz/internal/controller/sandbox"
	"github.com/accuknox/agentz/internal/controller/secret"
	"github.com/accuknox/agentz/internal/controller/skill"
	"github.com/accuknox/agentz/internal/controller/tenant"
	workflowruncontroller "github.com/accuknox/agentz/internal/controller/workflowrun"
	workflowschedulecontroller "github.com/accuknox/agentz/internal/controller/workflowschedule"
	workspacecontroller "github.com/accuknox/agentz/internal/controller/workspace"
	"github.com/accuknox/agentz/internal/environment"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/openbao"
	"github.com/accuknox/agentz/internal/sandboxutil"
	skillpkg "github.com/accuknox/agentz/internal/skill"
	agentwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/agent"
	inferencepoolwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/inferencepool"
	inferenceproviderwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/inferenceprovider"
	mcpconnwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/mcpconn"
	sandboxwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/sandbox"
	secretwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/secret"
	skillwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/skill"
	tenantwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/tenant"
	workflowrunwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/workflowrun"
	workflowschedulewebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/workflowschedule"
	workspacewebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/workspace"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
	// +kubebuilder:scaffold:imports
)

var (
	scheme                                           = runtime.NewScheme()
	metricsAddr                                      string
	metricsCertPath, metricsCertName, metricsCertKey string
	webhookCertPath, webhookCertName, webhookCertKey string
	enableLeaderElection                             bool
	probeAddr                                        string
	secureMetrics                                    bool
	enableHTTP2                                      bool
	tlsOpts                                          []func(*tls.Config)
	agentImage                                       string
	browserImage                                     string
	browserSeccompProfile                            string
	controllerImage                                  string
	gatewayURL                                       string

	inferenceMaxBufferSize                        string
	agentgatewayTraceMode                         string
	agentgatewayTraceServiceName                  string
	agentgatewayTraceServiceNamespace             string
	agentgatewayTraceServicePort                  int
	agentgatewayTraceHost                         string
	agentgatewayTracePort                         int
	delegationTracePort                           int
	nixStorePVC                                   string
	agentInitImage                                string
	openBaoAddr                                   string
	managerOpenBaoAddr                            string
	openBaoSecretMountPath                        string
	openBaoK8sAuthMountPath                       string
	sinjectorOpenBaoK8sAuthTokenPath              string
	managerOpenBaoK8sAuthRole                     string
	managerOpenBaoK8sAuthTokenPath                string
	managerGatewayTokenPath                       string
	managerGatewayTokenAudience                   string
	managerServiceAccountName                     string
	managerServiceAccountNamespace                string
	gatewayServiceAccountName                     string
	gatewayServiceAccountNamespace                string
	sinjectorCASecretName                         string
	sinjectorCASecretCertKey                      string
	sinjectorCASecretKeyKey                       string
	sinjectorCASecretBundleKey                    string
	sinjectorCACertPath                           string
	sinjectorCAKeyPath                            string
	agentCABundlePath                             string
	nixStoreSize                                  string
	nixStoreAccessModes                           []string
	nixStoreStorageClass                          string
	nixCacheEndpoint                              string
	environmentRepository                         string
	environmentRegistryInsecure                   bool
	environmentRegistryAuthSecret                 string
	environmentBuilderImage                       string
	environmentBuilderServiceAccount              string
	skillsS3Endpoint                              string
	skillsS3Region                                string
	skillsS3Bucket                                string
	tenantSinjectorClusterIssuerName              string
	tenantAgentQuotaCount                         int32
	tenantAgentQuotaCPU                           string
	tenantAgentQuotaMemory                        string
	tenantAgentDefaultCPU                         string
	tenantAgentDefaultMemory                      string
	tenantAgentDefaultQoS                         string
	tenantDashboardQuotaDashboardsPerAgent        int32
	tenantDashboardQuotaWidgetsPerDashboard       int32
	tenantDashboardQuotaRequestBytes              string
	tenantDashboardQuotaRecordsPerRequest         int32
	tenantDashboardQuotaRequestsPerMinutePerAgent int32
	tenantDashboardQuotaAcceptedBytesPerDay       string
	tenantDashboardQuotaTemporalRecordsPerDay     int64
	tenantDashboardQuotaRetainedTemporalRecords   int64
	tenantDashboardQuotaLatestBytesPerAgent       string
	tenantDashboardQuotaRequestsPerMinutePerUser  int32
	tenantDashboardQuotaReturnedCellsPerHour      int64
	tenantDashboardQuotaConcurrentRequests        int32
	tenantDashboardQuotaCellsPerRequest           int32
	tenantDashboardQuotaResponseBytes             string
	tenantDashboardQuotaPointsPerSeries           int32
	tenantDashboardQuotaTimeout                   time.Duration
	tenantStepQuotaCPU                            string
	tenantStepQuotaMemory                         string
	tenantStepQuotaSubAgentSessions               int32
	tenantStepQuotaScriptPods                     int32
	watchNamespace                                string
	enableWebhooks                                bool
	workflowRunOrphanRetention                    time.Duration
	inferenceSecretStoreName                      string
	delegationNamespace                           string
	inferenceSecretRefreshInterval                time.Duration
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

	opts := &slog.HandlerOptions{
		Level:     slogLvl,
		AddSource: withSource,
	}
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
			Name:        "delegation-namespace",
			Destination: &delegationNamespace,
			Usage:       "Private native MCP aggregator namespace",
		},
		&cli.StringFlag{
			Name:  "log-level",
			Usage: "Set log level: debug, info, warn, error",
			Value: "info",
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:  "log-format",
			Usage: "Set log format: text, json",
			Value: "text",
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.BoolFlag{
			Name:  "log-with-source",
			Usage: "Include source file and line number in log messages",
			Value: false,
		},
	},
	Commands: []*cli.Command{
		subcommands.ArtifactPluginCmd,
		subcommands.SubagentCmd,
		subcommands.StepCmd,
		subcommands.ExtAuthCmd,
		subcommands.FilesystemCmd,
		managerCmd,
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
		if format != "text" && format != "json" && format != "pretty" {
			return ctx, fmt.Errorf("invalid log format %q", format)
		}
		withSource := c.Bool("log-with-source")
		slog.SetDefault(newLogger(level, format, withSource))
		ctrl.SetLogger(logr.FromSlogHandler(slog.Default().Handler()))
		return ctx, nil
	},
}

var managerCmd = &cli.Command{
	Name:  "manager",
	Usage: "Kubernetes controller manager for managing agents",
	Flags: []cli.Flag{
		&cli.StringFlag{
			Name:        "metrics-bind-address",
			Value:       "0",
			Destination: &metricsAddr,
		},
		&cli.StringFlag{
			Name:        "health-probe-bind-address",
			Value:       ":8081",
			Destination: &probeAddr,
		},
		&cli.BoolFlag{
			Name:        "leader-elect",
			Value:       false,
			Destination: &enableLeaderElection,
		},
		&cli.BoolFlag{
			Name:        "metrics-secure",
			Value:       true,
			Destination: &secureMetrics,
		},
		&cli.StringFlag{
			Name:        "webhook-cert-path",
			Destination: &webhookCertPath,
		},
		&cli.StringFlag{
			Name:        "webhook-cert-name",
			Value:       "tls.crt",
			Destination: &webhookCertName,
		},
		&cli.StringFlag{
			Name:        "webhook-cert-key",
			Value:       "tls.key",
			Destination: &webhookCertKey,
		},
		&cli.StringFlag{
			Name:        "metrics-cert-path",
			Destination: &metricsCertPath,
		},
		&cli.StringFlag{
			Name:        "metrics-cert-name",
			Value:       "tls.crt",
			Destination: &metricsCertName,
		},
		&cli.StringFlag{
			Name:        "metrics-cert-key",
			Value:       "tls.key",
			Destination: &metricsCertKey,
		},
		&cli.BoolFlag{
			Name:        "enable-http2",
			Value:       false,
			Destination: &enableHTTP2,
		},
		&cli.DurationFlag{
			Name:        "workflowrun-orphan-retention",
			Usage:       "Age limit for orphan terminal WorkflowRuns; 0 disables pruning",
			Value:       workflowruncontroller.DefaultOrphanRetention,
			Destination: &workflowRunOrphanRetention,
		},
		&cli.StringFlag{
			Name:        "controller-image",
			Usage:       "Container image for workflow schedule CronJob pods",
			Destination: &controllerImage,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "browser-seccomp-profile",
			Usage:       "Node-local seccomp profile for Chromium user namespaces",
			Sources:     cli.EnvVars("AGENTZ_BROWSER_SECCOMP_PROFILE"),
			Destination: &browserSeccompProfile,
		},
		&cli.StringFlag{
			Name:        "browser-image",
			Usage:       "Browser worker image for browser-enabled Agents",
			Sources:     cli.EnvVars("AGENTZ_BROWSER_IMAGE"),
			Destination: &browserImage,
		},
		&cli.StringFlag{
			Name:        "agent-image",
			Usage:       "Default container image for Agent pods",
			Destination: &agentImage,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "gateway-url",
			Usage:       "Gateway base URL exposed to Agent workflow tools",
			Value:       "http://localhost:8090",
			Destination: &gatewayURL,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "inference-max-buffer-size",
			Usage:       "Inference gateway body buffer size as a Kubernetes quantity",
			Value:       "32Mi",
			Destination: &inferenceMaxBufferSize,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "agentgateway-trace-mode",
			Usage:       "OTLP/gRPC backend mode used by agentgateway for MCP traces: service or static",
			Value:       string(sandboxcontroller.TraceBackendModeService),
			Destination: &agentgatewayTraceMode,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "agentgateway-trace-service-name",
			Usage:       "Kubernetes Service name for the agentgateway MCP trace backend",
			Value:       "observer",
			Destination: &agentgatewayTraceServiceName,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "agentgateway-trace-service-namespace",
			Usage:       "Kubernetes namespace for the agentgateway MCP trace Service backend",
			Value:       "agentz-system",
			Destination: &agentgatewayTraceServiceNamespace,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.IntFlag{
			Name:        "agentgateway-trace-service-port",
			Usage:       "Port for the agentgateway MCP trace Service backend",
			Value:       4317,
			Destination: &agentgatewayTraceServicePort,
		},
		&cli.StringFlag{
			Name:        "agentgateway-trace-host",
			Usage:       "Static host or IP for the agentgateway MCP trace backend",
			Destination: &agentgatewayTraceHost,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.IntFlag{
			Name:        "delegation-trace-port",
			Usage:       "Network-isolated app OTLP port on the configured trace backend",
			Value:       4318,
			Destination: &delegationTracePort,
		},
		&cli.IntFlag{
			Name:        "agentgateway-trace-port",
			Usage:       "Static port for the agentgateway MCP trace backend",
			Value:       4317,
			Destination: &agentgatewayTracePort,
		},
		&cli.StringFlag{
			Name:        "nix-store-pvc",
			Usage:       "Name of each scope-local shared nix store PVC used by agent package jobs",
			Destination: &nixStorePVC,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "nix-store-size",
			Usage:       "Requested storage size for each scope-local nix store PVC",
			Value:       "5Gi",
			Destination: &nixStoreSize,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringSliceFlag{
			Name:        "nix-store-access-mode",
			Usage:       "Access mode for scope-local nix store PVCs; repeat for multiple values",
			Value:       []string{"ReadWriteOnce"},
			Destination: &nixStoreAccessModes,
		},
		&cli.StringFlag{
			Name:        "nix-store-storage-class",
			Usage:       "Optional storage class for scope-local nix store PVCs",
			Destination: &nixStoreStorageClass,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "nix-cache-endpoint",
			Usage:       "Nix binary cache endpoint used by agent package jobs and environment builds",
			Value:       "https://cache.nixos.org",
			Destination: &nixCacheEndpoint,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "environment-repository",
			Usage:       "OCI repository receiving environment images",
			Required:    true,
			Destination: &environmentRepository,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.BoolFlag{
			Name:        "environment-registry-insecure",
			Usage:       "Reach the environment registry over plain HTTP",
			Destination: &environmentRegistryInsecure,
		},
		&cli.StringFlag{
			Name:        "environment-registry-auth-secret",
			Usage:       "Docker-config Secret in the manager namespace that can push and delete environment images; empty uses ECR workload identity",
			Destination: &environmentRegistryAuthSecret,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "environment-builder-image",
			Usage:       "Container image that builds environment images",
			Required:    true,
			Destination: &environmentBuilderImage,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "environment-builder-service-account",
			Usage:       "ServiceAccount in the manager namespace that runs environment builds",
			Value:       "default",
			Destination: &environmentBuilderServiceAccount,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "skills-s3-endpoint",
			Usage:       "S3-compatible endpoint for immutable skill storage",
			Destination: &skillsS3Endpoint,
			Sources:     cli.EnvVars("AGENTZ_SKILLS_S3_ENDPOINT"),
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "skills-s3-region",
			Usage:       "S3 region for immutable skill storage",
			Value:       "us-east-1",
			Destination: &skillsS3Region,
			Sources:     cli.EnvVars("AGENTZ_SKILLS_S3_REGION"),
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "skills-s3-bucket",
			Usage:       "S3 bucket for immutable skill storage",
			Destination: &skillsS3Bucket,
			Sources:     cli.EnvVars("AGENTZ_SKILLS_S3_BUCKET"),
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "agent-init-image",
			Usage:       "Container image for nix agent init containers",
			Destination: &agentInitImage,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "openbao-addr",
			Usage:       "OpenBao server address",
			Value:       "http://openbao.openbao.svc.cluster.local:8200",
			Destination: &openBaoAddr,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "manager-openbao-addr",
			Usage:       "Controller-manager OpenBao address for provisioning",
			Hidden:      true,
			Destination: &managerOpenBaoAddr,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "openbao-secret-mount-path",
			Usage:       "OpenBao KV v2 secret engine mount path",
			Value:       "kv",
			Destination: &openBaoSecretMountPath,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "openbao-k8s-auth-mount-path",
			Usage:       "OpenBao Kubernetes auth mount path",
			Value:       "kubernetes",
			Destination: &openBaoK8sAuthMountPath,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "sinjector-openbao-k8s-auth-token-path",
			Usage:       "SIP Kubernetes service account token path",
			Value:       "/var/run/secrets/kubernetes.io/serviceaccount/token",
			Destination: &sinjectorOpenBaoK8sAuthTokenPath,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "manager-openbao-k8s-auth-role",
			Usage:       "OpenBao Kubernetes auth role for controller-manager provisioning",
			Value:       "manager",
			Destination: &managerOpenBaoK8sAuthRole,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "manager-openbao-k8s-auth-token-path",
			Usage:       "Kubernetes service account token path for manager OpenBao auth",
			Value:       "/var/run/secrets/kubernetes.io/serviceaccount/token",
			Destination: &managerOpenBaoK8sAuthTokenPath,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "manager-gateway-token-path",
			Usage:       "Projected Kubernetes service account token path for gateway auth",
			Value:       "/var/run/secrets/agentz/gateway/token",
			Destination: &managerGatewayTokenPath,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "inference-secret-store-name",
			Usage:       "ClusterSecretStore used for inference provider credentials",
			Value:       "agentz-inference",
			Destination: &inferenceSecretStoreName,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.DurationFlag{
			Name:        "inference-secret-refresh-interval",
			Usage:       "ExternalSecret refresh interval for inference credentials",
			Value:       time.Minute,
			Destination: &inferenceSecretRefreshInterval,
		},
		&cli.StringFlag{
			Name:        "manager-gateway-token-audience",
			Usage:       "Audience for projected Kubernetes service account tokens used for gateway auth",
			Value:       "agentz-gateway",
			Destination: &managerGatewayTokenAudience,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "manager-service-account-name",
			Usage:       "Manager ServiceAccount name granted tenant gateway access",
			Destination: &managerServiceAccountName,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "manager-service-account-namespace",
			Usage:       "Manager ServiceAccount namespace granted tenant gateway access",
			Destination: &managerServiceAccountNamespace,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "gateway-service-account-name",
			Usage:       "Gateway ServiceAccount granted access in managed namespaces",
			Value:       "gateway",
			Destination: &gatewayServiceAccountName,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "gateway-service-account-namespace",
			Usage:       "Namespace containing the Gateway ServiceAccount",
			Value:       "agentz-system",
			Destination: &gatewayServiceAccountNamespace,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "sinjector-ca-secret-name",
			Usage:       "Tenant-scoped cert-manager Secret containing SIP CA cert/key/bundle",
			Value:       "sinjector",
			Destination: &sinjectorCASecretName,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.StringFlag{
			Name:        "sinjector-ca-secret-cert-key",
			Usage:       "Secret key holding the SIP CA certificate",
			Value:       "tls.crt",
			Destination: &sinjectorCASecretCertKey,
			Hidden:      true,
		},
		&cli.StringFlag{
			Name:        "sinjector-ca-secret-key-key",
			Usage:       "Secret key holding the SIP CA private key",
			Value:       "tls.key",
			Destination: &sinjectorCASecretKeyKey,
			Hidden:      true,
		},
		&cli.StringFlag{
			Name:        "sinjector-ca-secret-bundle-key",
			Usage:       "Secret key holding the SIP CA bundle",
			Value:       "ca.crt",
			Destination: &sinjectorCASecretBundleKey,
			Hidden:      true,
		},
		&cli.StringFlag{
			Name:        "sinjector-ca-cert-path",
			Usage:       "Path to SIP CA certificate inside the sinjector container",
			Value:       "/etc/agentz/sinjector-ca/tls.crt",
			Destination: &sinjectorCACertPath,
			Hidden:      true,
		},
		&cli.StringFlag{
			Name:        "sinjector-ca-key-path",
			Usage:       "Path to SIP CA private key inside the sinjector container",
			Value:       "/etc/agentz/sinjector-ca/tls.key",
			Destination: &sinjectorCAKeyPath,
			Hidden:      true,
		},
		&cli.StringFlag{
			Name:        "agent-ca-bundle-path",
			Usage:       "Path to CA bundle mounted in Agent containers",
			Value:       "/etc/agentz/sinjector-ca/ca.crt",
			Destination: &agentCABundlePath,
			Hidden:      true,
		},
		&cli.StringFlag{
			Name:        "tenant-sinjector-clusterissuer-name",
			Usage:       "Pre-created cert-manager ClusterIssuer used for tenant sinjector CA certificates",
			Destination: &tenantSinjectorClusterIssuerName,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.Int32Flag{
			Name:        "tenant-agent-quota-count",
			Usage:       "Default maximum Agent count for new Tenants",
			Value:       2,
			Destination: &tenantAgentQuotaCount,
		},
		&cli.StringFlag{
			Name:        "tenant-agent-quota-cpu",
			Usage:       "Default aggregate Agent CPU quota for new Tenants",
			Value:       "1",
			Destination: &tenantAgentQuotaCPU,
		},
		&cli.StringFlag{
			Name:        "tenant-agent-quota-memory",
			Usage:       "Default aggregate Agent memory quota for new Tenants",
			Value:       "1600Mi",
			Destination: &tenantAgentQuotaMemory,
		},
		&cli.StringFlag{
			Name:        "tenant-agent-default-cpu",
			Usage:       "CPU copied to new Agents that omit resources",
			Value:       "500m",
			Destination: &tenantAgentDefaultCPU,
		},
		&cli.StringFlag{
			Name:        "tenant-agent-default-memory",
			Usage:       "Memory copied to new Agents that omit resources",
			Value:       "800Mi",
			Destination: &tenantAgentDefaultMemory,
		},
		&cli.StringFlag{
			Name:        "tenant-agent-default-qos",
			Usage:       "Resource shape copied to new Agents: guaranteed, burstable, or bestEffort",
			Value:       "guaranteed",
			Destination: &tenantAgentDefaultQoS,
		},
		&cli.Int32Flag{
			Name:        "tenant-dashboard-quota-dashboards-per-agent",
			Usage:       "Default maximum dashboard count per Agent",
			Value:       25,
			Destination: &tenantDashboardQuotaDashboardsPerAgent,
		},
		&cli.Int32Flag{
			Name:        "tenant-dashboard-quota-widgets-per-dashboard",
			Usage:       "Default maximum widget count per dashboard",
			Value:       24,
			Destination: &tenantDashboardQuotaWidgetsPerDashboard,
		},
		&cli.StringFlag{
			Name:        "tenant-dashboard-quota-request-bytes",
			Usage:       "Default maximum dashboard publish request size",
			Value:       "256Ki",
			Destination: &tenantDashboardQuotaRequestBytes,
		},
		&cli.Int32Flag{
			Name:        "tenant-dashboard-quota-records-per-request",
			Usage:       "Default maximum records per dashboard publish",
			Value:       100,
			Destination: &tenantDashboardQuotaRecordsPerRequest,
		},
		&cli.Int32Flag{
			Name:        "tenant-dashboard-quota-requests-per-minute-per-agent",
			Usage:       "Default dashboard publish attempts per minute per Agent",
			Value:       30,
			Destination: &tenantDashboardQuotaRequestsPerMinutePerAgent,
		},
		&cli.StringFlag{
			Name:        "tenant-dashboard-quota-accepted-bytes-per-day",
			Usage:       "Default accepted dashboard bytes per day per Tenant",
			Value:       "64Mi",
			Destination: &tenantDashboardQuotaAcceptedBytesPerDay,
		},
		&cli.Int64Flag{
			Name:        "tenant-dashboard-quota-temporal-records-per-day",
			Usage:       "Default accepted temporal records per day per Tenant",
			Value:       50_000,
			Destination: &tenantDashboardQuotaTemporalRecordsPerDay,
		},
		&cli.Int64Flag{
			Name:        "tenant-dashboard-quota-retained-temporal-records",
			Usage:       "Default retained temporal records per Tenant",
			Value:       1_500_000,
			Destination: &tenantDashboardQuotaRetainedTemporalRecords,
		},
		&cli.StringFlag{
			Name:        "tenant-dashboard-quota-latest-bytes-per-agent",
			Usage:       "Default latest-widget bytes per Agent",
			Value:       "64Mi",
			Destination: &tenantDashboardQuotaLatestBytesPerAgent,
		},
		&cli.Int32Flag{
			Name:        "tenant-dashboard-quota-requests-per-minute-per-user",
			Usage:       "Default dashboard query attempts per minute per user",
			Value:       30,
			Destination: &tenantDashboardQuotaRequestsPerMinutePerUser,
		},
		&cli.Int64Flag{
			Name:        "tenant-dashboard-quota-returned-cells-per-hour",
			Usage:       "Default returned dashboard cells per hour per Tenant",
			Value:       5_000_000,
			Destination: &tenantDashboardQuotaReturnedCellsPerHour,
		},
		&cli.Int32Flag{
			Name:        "tenant-dashboard-quota-concurrent-requests",
			Usage:       "Default concurrent dashboard queries per Tenant",
			Value:       4,
			Destination: &tenantDashboardQuotaConcurrentRequests,
		},
		&cli.Int32Flag{
			Name:        "tenant-dashboard-quota-cells-per-request",
			Usage:       "Default maximum returned cells per dashboard query",
			Value:       50_000,
			Destination: &tenantDashboardQuotaCellsPerRequest,
		},
		&cli.StringFlag{
			Name:        "tenant-dashboard-quota-response-bytes",
			Usage:       "Default maximum encoded dashboard query response size",
			Value:       "2Mi",
			Destination: &tenantDashboardQuotaResponseBytes,
		},
		&cli.Int32Flag{
			Name:        "tenant-dashboard-quota-points-per-series",
			Usage:       "Default maximum returned points per dashboard series",
			Value:       500,
			Destination: &tenantDashboardQuotaPointsPerSeries,
		},
		&cli.DurationFlag{
			Name:        "tenant-dashboard-quota-timeout",
			Usage:       "Default PostgreSQL timeout for one dashboard query",
			Value:       5 * time.Second,
			Destination: &tenantDashboardQuotaTimeout,
		},
		&cli.StringFlag{
			Name:        "tenant-step-quota-cpu",
			Usage:       "Default aggregate CPU of running workflow steps for new Tenants",
			Value:       "2",
			Destination: &tenantStepQuotaCPU,
		},
		&cli.StringFlag{
			Name:        "tenant-step-quota-memory",
			Usage:       "Default aggregate memory of running workflow steps for new Tenants",
			Value:       "4Gi",
			Destination: &tenantStepQuotaMemory,
		},
		&cli.Int32Flag{
			Name:        "tenant-step-quota-subagent-sessions",
			Usage:       "Default maximum running sub-agent steps for new Tenants",
			Value:       2,
			Destination: &tenantStepQuotaSubAgentSessions,
		},
		&cli.Int32Flag{
			Name:        "tenant-step-quota-script-pods",
			Usage:       "Default maximum running script steps for new Tenants",
			Value:       4,
			Destination: &tenantStepQuotaScriptPods,
		},
		&cli.StringFlag{
			Name:        "watch-namespace",
			Usage:       "Namespace(s) to watch and manage. Use commas for multiple.",
			Destination: &watchNamespace,
			Config: cli.StringConfig{
				TrimSpace: true,
			},
		},
		&cli.BoolFlag{
			Name:        "enable-webhooks",
			Usage:       "Enable admission webhooks",
			Value:       true,
			Destination: &enableWebhooks,
		},
	},
	Action: func(ctx context.Context, _ *cli.Command) error {
		setupLog := slog.Default().With("logger", "setup")

		bufferSize, err := resource.ParseQuantity(inferenceMaxBufferSize)
		if err != nil {
			return fmt.Errorf("invalid inference-max-buffer-size: %w", err)
		}
		if bufferSize.CmpInt64(1) < 0 || bufferSize.CmpInt64(math.MaxUint32) > 0 {
			return fmt.Errorf("inference-max-buffer-size must be between 1 and %d bytes", math.MaxUint32)
		}

		// if the enable-http2 flag is false (the default), http/2 should be
		// disabled due to its vulnerabilities. More specifically, disabling
		// http/2 will prevent from being vulnerable to the HTTP/2 Stream
		// Cancellation and Rapid Reset CVEs.
		//
		// For more information see:
		// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
		// - https://github.com/advisories/GHSA-4374-p667-p6c8
		disableHTTP2 := func(c *tls.Config) {
			setupLog.InfoContext(ctx, "Disabling HTTP/2")
			c.NextProtos = []string{"http/1.1"}
		}

		if !enableHTTP2 {
			tlsOpts = append(tlsOpts, disableHTTP2)
		}

		// initial webhook TLS options
		webhookTLSOpts := tlsOpts
		webhookServerOptions := webhook.Options{
			TLSOpts: webhookTLSOpts,
		}

		if len(webhookCertPath) > 0 {
			setupLog.InfoContext(
				ctx,
				"initializing webhook certificate watcher using provided certificates",
				"webhook-cert-path",
				webhookCertPath,
				"webhook-cert-name",
				webhookCertName,
				"webhook-cert-key",
				webhookCertKey,
			)
			webhookServerOptions.CertDir = webhookCertPath
			webhookServerOptions.CertName = webhookCertName
			webhookServerOptions.KeyName = webhookCertKey
		}

		webhookServer := webhook.NewServer(webhookServerOptions)

		// metrics endpoint is enabled in 'deploy/kustomize/default/kustomization.yaml'.
		// The Metrics options configure the server.
		//
		// More info:
		// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.3/pkg/metrics/server
		// - https://book.kubebuilder.io/reference/metrics.html
		metricsServerOptions := metricsserver.Options{
			BindAddress:   metricsAddr,
			SecureServing: secureMetrics,
			TLSOpts:       tlsOpts,
		}

		if secureMetrics {
			// filterProvider is used to protect the metrics endpoint with
			// authn/authz. These configurations ensure that only authorized
			// users and service accounts can access the metrics endpoint. The
			// RBAC are configured in 'deploy/kustomize/rbac/kustomization.yaml'.
			//
			// More info:
			// https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.3/pkg/metrics/filters#WithAuthenticationAndAuthorization
			metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
		}

		// if the certificate is not specified, controller-runtime will
		// automatically generate self-signed certificates for the metrics
		// server. While convenient for development and testing, this setup is
		// not recommended for production.
		//
		if len(metricsCertPath) > 0 {
			setupLog.InfoContext(
				ctx,
				"initializing metrics certificate watcher using provided certificates",
				"metrics-cert-path",
				metricsCertPath,
				"metrics-cert-name",
				metricsCertName,
				"metrics-cert-key",
				metricsCertKey,
			)
			metricsServerOptions.CertDir = metricsCertPath
			metricsServerOptions.CertName = metricsCertName
			metricsServerOptions.KeyName = metricsCertKey
		}

		// configure manager options for namespace-scoped mode
		mgrOptions := ctrl.Options{
			Scheme:                 scheme,
			Metrics:                metricsServerOptions,
			WebhookServer:          webhookServer,
			HealthProbeBindAddress: probeAddr,
			LeaderElection:         enableLeaderElection,
			LeaderElectionID:       "d8e356e5.accuknox.com",
			// LeaderElectionReleaseOnCancel defines if the leader should step
			// down voluntarily when the Manager ends. This requires the binary
			// to immediately end when the Manager is stopped, otherwise, this
			// setting is unsafe. Setting this significantly speeds up voluntary
			// leader transitions as the new leader don't have to wait
			// LeaseDuration time first.
			//
			// This process exits when the manager stops, so opting into release-on-cancel
			// is safe if faster voluntary leader handoff becomes important.
			// LeaderElectionReleaseOnCancel: true,
		}

		// configure cache to watch namespace(s) specified by --watch-namespace
		if strings.TrimSpace(watchNamespace) != "" {
			defaultNamespaces := make(map[string]cache.Config)
			for ns := range strings.SplitSeq(watchNamespace, ",") {
				defaultNamespaces[strings.TrimSpace(ns)] = cache.Config{}
			}
			mgrOptions.Cache = cache.Options{DefaultNamespaces: defaultNamespaces}
			setupLog.InfoContext(ctx, "watching namespace(s)", "namespaces", watchNamespace)
		}

		restCfg, err := ctrl.GetConfig()
		if err != nil {
			setupLog.ErrorContext(ctx, "failed to load Kubernetes config", "error", err)
			os.Exit(1)
		}

		mgr, err := ctrl.NewManager(restCfg, mgrOptions)
		if err != nil {
			setupLog.ErrorContext(ctx, "failed to start manager", "error", err)
			os.Exit(1)
		}
		err = mcp.IndexSandboxMCPConnections(
			context.Background(),
			mgr.GetFieldIndexer(),
		)
		if err != nil {
			setupLog.ErrorContext(ctx, "failed to register shared field index", "error", err,
				"index",
				mcp.SandboxByMCPConnectionIndex,
			)
			os.Exit(1)
		}
		err = sandboxutil.IndexAgentsBySandbox(
			context.Background(),
			mgr.GetFieldIndexer(),
		)
		if err != nil {
			setupLog.ErrorContext(ctx, "failed to register shared field index", "error", err,
				"index",
				sandboxutil.AgentBySandboxIndex,
			)
			os.Exit(1)
		}
		err = inference.IndexSandboxes(context.Background(), mgr.GetFieldIndexer())
		if err != nil {
			setupLog.ErrorContext(ctx,
				"failed to register inference provider field indexes",
				"error", err,
			)
			os.Exit(1)
		}
		err = inference.IndexPools(context.Background(), mgr.GetFieldIndexer())
		if err != nil {
			setupLog.ErrorContext(ctx,
				"failed to register inference pool field indexes",
				"error", err,
			)
			os.Exit(1)
		}
		err = workflowschedulecontroller.IndexWorkflowRunsBySchedule(
			context.Background(),
			mgr.GetFieldIndexer(),
		)
		if err != nil {
			setupLog.ErrorContext(ctx, "failed to register shared field index", "error", err,
				"index",
				workflowschedulecontroller.WorkflowRunByScheduleIndex,
			)
			os.Exit(1)
		}

		gwClient, err := gatewayapi.NewClientWithResponses(gatewayURL, gatewayapi.WithHTTPClient(&http.Client{}))
		if err != nil {
			setupLog.ErrorContext(ctx, "failed to create gateway client", "error", err,
				"gatewayURL",
				gatewayURL,
			)
			os.Exit(1)
		}
		agClient, err := agentgatewayclientset.NewForConfig(restCfg)
		if err != nil {
			setupLog.ErrorContext(ctx, "failed to create agentgateway clientset", "error", err)
			os.Exit(1)
		}
		cmClient, err := cmclientset.NewForConfig(restCfg)
		if err != nil {
			setupLog.ErrorContext(ctx, "failed to create cert-manager clientset", "error", err)
			os.Exit(1)
		}
		if openBaoAddr == "" {
			return fmt.Errorf("openbao addr is required")
		}
		if openBaoSecretMountPath == "" {
			return fmt.Errorf("openbao secret mount path is required")
		}
		if sinjectorCASecretName == "" {
			return fmt.Errorf("sinjector ca secret name is required")
		}
		if nixStorePVC == "" {
			return fmt.Errorf("nix store pvc is required")
		}
		if tenantSinjectorClusterIssuerName == "" {
			return fmt.Errorf("tenant sinjector clusterissuer name is required")
		}
		traceBackend, err := sandboxcontroller.ParseTraceBackend(
			agentgatewayTraceMode,
			agentgatewayTraceServiceName,
			agentgatewayTraceServiceNamespace,
			agentgatewayTraceServicePort,
			agentgatewayTraceHost,
			agentgatewayTracePort,
		)
		if err != nil {
			return err
		}
		if delegationTracePort < 1 || delegationTracePort > 65535 {
			return fmt.Errorf("delegation trace port must be between 1 and 65535")
		}
		appTraceBackend := traceBackend
		switch appTraceBackend.Mode {
		case sandboxcontroller.TraceBackendModeService:
			if delegationNamespace != "" && delegationTracePort == agentgatewayTraceServicePort {
				return fmt.Errorf("delegated app traces require a separate collector port")
			}
			appTraceBackend.ServicePort = gwv1.PortNumber(delegationTracePort)
		case sandboxcontroller.TraceBackendModeStatic:
			if delegationNamespace != "" && delegationTracePort == agentgatewayTracePort {
				return fmt.Errorf("delegated app traces require a separate collector port")
			}
			appTraceBackend.Port = gwv1.PortNumber(delegationTracePort)
		}
		skillStoreConfig := skillpkg.Config{
			Endpoint:        skillsS3Endpoint,
			Region:          skillsS3Region,
			Bucket:          skillsS3Bucket,
			AccessKeyID:     strings.TrimSpace(os.Getenv("AGENTZ_SKILLS_S3_ACCESS_KEY_ID")),
			SecretAccessKey: strings.TrimSpace(os.Getenv("AGENTZ_SKILLS_S3_SECRET_ACCESS_KEY")),
		}
		if err := skillStoreConfig.Validate(); err != nil {
			return err
		}
		nixCacheTarget, err := networkpolicy.URLTarget(nixCacheEndpoint)
		if err != nil {
			return fmt.Errorf("parse nix cache endpoint: %w", err)
		}
		skillsS3Target, err := networkpolicy.URLTarget(skillStoreConfig.Endpoint)
		if err != nil {
			return fmt.Errorf("parse skills s3 endpoint: %w", err)
		}

		nixPVCSize, err := resource.ParseQuantity(nixStoreSize)
		if err != nil {
			return fmt.Errorf("parse nix store size: %w", err)
		}
		quotaCPU, err := resource.ParseQuantity(tenantAgentQuotaCPU)
		if err != nil {
			return fmt.Errorf("parse Tenant Agent CPU quota: %w", err)
		}
		quotaMemory, err := resource.ParseQuantity(tenantAgentQuotaMemory)
		if err != nil {
			return fmt.Errorf("parse Tenant Agent memory quota: %w", err)
		}
		defaultCPU, err := resource.ParseQuantity(tenantAgentDefaultCPU)
		if err != nil {
			return fmt.Errorf("parse Tenant Agent default CPU: %w", err)
		}
		defaultMemory, err := resource.ParseQuantity(tenantAgentDefaultMemory)
		if err != nil {
			return fmt.Errorf("parse Tenant Agent default memory: %w", err)
		}
		dashboardRequestBytes, err := resource.ParseQuantity(tenantDashboardQuotaRequestBytes)
		if err != nil {
			return fmt.Errorf("parse Tenant dashboard request bytes: %w", err)
		}
		dashboardAcceptedBytes, err := resource.ParseQuantity(tenantDashboardQuotaAcceptedBytesPerDay)
		if err != nil {
			return fmt.Errorf("parse Tenant dashboard accepted bytes: %w", err)
		}
		dashboardLatestBytes, err := resource.ParseQuantity(tenantDashboardQuotaLatestBytesPerAgent)
		if err != nil {
			return fmt.Errorf("parse Tenant dashboard latest bytes: %w", err)
		}
		dashboardResponseBytes, err := resource.ParseQuantity(tenantDashboardQuotaResponseBytes)
		if err != nil {
			return fmt.Errorf("parse Tenant dashboard response bytes: %w", err)
		}
		stepQuotaCPU, err := resource.ParseQuantity(tenantStepQuotaCPU)
		if err != nil {
			return fmt.Errorf("parse Tenant step CPU quota: %w", err)
		}
		stepQuotaMemory, err := resource.ParseQuantity(tenantStepQuotaMemory)
		if err != nil {
			return fmt.Errorf("parse Tenant step memory quota: %w", err)
		}
		defStepQuota := agentzv1alpha1.StepQuota{
			Resources: agentzv1alpha1.ComputeResources{
				CPU:    stepQuotaCPU,
				Memory: stepQuotaMemory,
			},
			SubAgentSessions: tenantStepQuotaSubAgentSessions,
			ScriptPods:       tenantStepQuotaScriptPods,
		}
		negativePods := defStepQuota.SubAgentSessions < 0 || defStepQuota.ScriptPods < 0
		if stepQuotaCPU.Sign() < 0 || stepQuotaMemory.Sign() < 0 || negativePods {
			return errors.New("tenant step quotas must not be negative")
		}
		var defaultQoS corev1.PodQOSClass
		switch tenantAgentDefaultQoS {
		case "guaranteed":
			defaultQoS = corev1.PodQOSGuaranteed
		case "burstable":
			defaultQoS = corev1.PodQOSBurstable
		case "bestEffort":
			defaultQoS = corev1.PodQOSBestEffort
		default:
			return fmt.Errorf("invalid Tenant Agent default QoS %q", tenantAgentDefaultQoS)
		}
		defQuota := agentzv1alpha1.AgentQuota{
			Count: tenantAgentQuotaCount,
			Resources: agentzv1alpha1.ComputeResources{
				CPU:    quotaCPU,
				Memory: quotaMemory,
			},
			Defaults: agentzv1alpha1.AgentDefaults{
				Resources: agentzv1alpha1.ComputeResources{
					CPU:    defaultCPU,
					Memory: defaultMemory,
				},
				QoSClass: defaultQoS,
			},
		}
		defDashboardQuota := agentzv1alpha1.DashboardQuota{
			DashboardsPerAgent:  tenantDashboardQuotaDashboardsPerAgent,
			WidgetsPerDashboard: tenantDashboardQuotaWidgetsPerDashboard,
			Publish: agentzv1alpha1.DashboardPublishQuota{
				RequestBytes:              dashboardRequestBytes,
				RecordsPerRequest:         tenantDashboardQuotaRecordsPerRequest,
				RequestsPerMinutePerAgent: tenantDashboardQuotaRequestsPerMinutePerAgent,
				AcceptedBytesPerDay:       dashboardAcceptedBytes,
				TemporalRecordsPerDay:     tenantDashboardQuotaTemporalRecordsPerDay,
				RetainedTemporalRecords:   tenantDashboardQuotaRetainedTemporalRecords,
				LatestBytesPerAgent:       dashboardLatestBytes,
			},
			Query: agentzv1alpha1.DashboardQueryQuota{
				RequestsPerMinutePerUser: tenantDashboardQuotaRequestsPerMinutePerUser,
				ReturnedCellsPerHour:     tenantDashboardQuotaReturnedCellsPerHour,
				ConcurrentRequests:       tenantDashboardQuotaConcurrentRequests,
				CellsPerRequest:          tenantDashboardQuotaCellsPerRequest,
				ResponseBytes:            dashboardResponseBytes,
				PointsPerSeries:          tenantDashboardQuotaPointsPerSeries,
				Timeout:                  metav1.Duration{Duration: tenantDashboardQuotaTimeout},
			},
		}
		if defQuota.Count < 1 {
			return fmt.Errorf("tenant Agent quota count must be at least 1")
		}
		if defQuota.Resources.CPU.Sign() <= 0 || defQuota.Resources.Memory.Sign() <= 0 {
			return fmt.Errorf("tenant Agent CPU and memory quotas must be positive")
		}
		if defQuota.Defaults.Resources.CPU.Sign() <= 0 || defQuota.Defaults.Resources.Memory.Sign() <= 0 {
			return fmt.Errorf("tenant Agent default CPU and memory must be positive")
		}
		defaults := defQuota.Defaults.Resources
		quota := defQuota.Resources
		if defaults.CPU.Cmp(quota.CPU) > 0 || defaults.Memory.Cmp(quota.Memory) > 0 {
			return fmt.Errorf("tenant Agent defaults must not exceed aggregate quota")
		}
		invalidCounts := defDashboardQuota.DashboardsPerAgent < 1 || defDashboardQuota.WidgetsPerDashboard < 1 ||
			defDashboardQuota.Publish.RecordsPerRequest < 1 ||
			defDashboardQuota.Publish.RequestsPerMinutePerAgent < 1 ||
			defDashboardQuota.Publish.TemporalRecordsPerDay < 1 ||
			defDashboardQuota.Publish.RetainedTemporalRecords < 1 ||
			defDashboardQuota.Query.RequestsPerMinutePerUser < 1 ||
			defDashboardQuota.Query.ReturnedCellsPerHour < 1 ||
			defDashboardQuota.Query.ConcurrentRequests < 1 ||
			defDashboardQuota.Query.CellsPerRequest < 1 ||
			defDashboardQuota.Query.PointsPerSeries < 1
		if invalidCounts {
			return fmt.Errorf("tenant dashboard count quotas must be positive")
		}
		invalidLimits := defDashboardQuota.Publish.RequestBytes.Sign() <= 0 ||
			defDashboardQuota.Publish.AcceptedBytesPerDay.Sign() <= 0 ||
			defDashboardQuota.Publish.LatestBytesPerAgent.Sign() <= 0 ||
			defDashboardQuota.Query.ResponseBytes.Sign() <= 0 ||
			defDashboardQuota.Query.Timeout.Duration <= 0
		if invalidLimits {
			return fmt.Errorf("tenant dashboard size and timeout quotas must be positive")
		}
		nixPVCAccessModes := make(
			[]corev1.PersistentVolumeAccessMode,
			0,
			len(nixStoreAccessModes),
		)
		for _, value := range nixStoreAccessModes {
			switch corev1.PersistentVolumeAccessMode(value) {
			case corev1.ReadWriteOnce, corev1.ReadOnlyMany, corev1.ReadWriteMany, corev1.ReadWriteOncePod:
				nixPVCAccessModes = append(nixPVCAccessModes, corev1.PersistentVolumeAccessMode(value))
			default:
				return fmt.Errorf("invalid nix store access mode %q", value)
			}
		}

		runtimeConfig := agent.RuntimeConfig{
			AgentDefaultImage:                agentImage,
			BrowserImage:                     browserImage,
			BrowserSeccompProfile:            browserSeccompProfile,
			GatewayURL:                       gatewayURL,
			SharedNixPVC:                     nixStorePVC,
			NixCacheEndpoint:                 nixCacheEndpoint,
			AgentInitImage:                   agentInitImage,
			OpenBaoAddr:                      openBaoAddr,
			OpenBaoSecretMountPath:           openBaoSecretMountPath,
			OpenBaoK8sAuthMountPath:          openBaoK8sAuthMountPath,
			SinjectorOpenBaoK8sAuthTokenPath: sinjectorOpenBaoK8sAuthTokenPath,
			GatewayTokenAudience:             managerGatewayTokenAudience,
			SkillStore:                       skillStoreConfig,
			ControllerImage:                  controllerImage,
			SinjectorCASecretName:            sinjectorCASecretName,
			SinjectorCASecretCertKey:         sinjectorCASecretCertKey,
			SinjectorCASecretKeyKey:          sinjectorCASecretKeyKey,
			SinjectorCASecretBundleKey:       sinjectorCASecretBundleKey,
			SinjectorCACertPath:              sinjectorCACertPath,
			SinjectorCAKeyPath:               sinjectorCAKeyPath,
			AgentCABundlePath:                agentCABundlePath,
		}

		baoAddr := strings.TrimSpace(managerOpenBaoAddr)
		if baoAddr == "" {
			baoAddr = strings.TrimSpace(openBaoAddr)
		}
		if baoAddr == "" {
			return fmt.Errorf("openbao addr is required")
		}
		baoRole := strings.TrimSpace(managerOpenBaoK8sAuthRole)
		if baoRole == "" {
			return fmt.Errorf("manager openbao k8s auth role is required")
		}
		// Controllers share one token kept fresh for the manager's lifetime.
		baoClient, err := openbao.NewClient(
			ctx,
			baoAddr,
			baoRole,
			openBaoK8sAuthMountPath,
			managerOpenBaoK8sAuthTokenPath,
		)
		if err != nil {
			setupLog.ErrorContext(ctx, "failed to create manager OpenBao client", "error", err)
			os.Exit(1)
		}

		reconciler := &agent.Reconciler{
			Client: mgr.GetClient(),
			Scheme: mgr.GetScheme(),
			Config: runtimeConfig,
			Bao:    agent.NewOpenBaoProvisioner(baoClient),
		}
		if err := reconciler.SetupWithManager(mgr); err != nil {
			setupLog.ErrorContext(ctx,
				"failed to create controller",
				"error", err,
				"controller", "Agent",
			)
			os.Exit(1)
		}

		guardrailConnectionReconciler := &guardrailcontroller.ConnectionReconciler{
			Client:                 mgr.GetClient(),
			StoreName:              inferenceSecretStoreName,
			Bao:                    baoClient,
			OpenBaoSecretMountPath: openBaoSecretMountPath,
		}
		if err := guardrailConnectionReconciler.SetupWithManager(mgr); err != nil {
			return err
		}
		guardrailPolicyReconciler := &guardrailcontroller.PolicyReconciler{Client: mgr.GetClient()}
		if err := guardrailPolicyReconciler.SetupWithManager(mgr); err != nil {
			return err
		}
		inferenceProviderReconciler := &inferenceprovidercontroller.Reconciler{
			Bao:      baoClient,
			Client:   mgr.GetClient(),
			Scheme:   mgr.GetScheme(),
			Recorder: mgr.GetEventRecorder("inference-provider"),
			Config: inferenceprovidercontroller.ReconcilerConfig{
				StoreName:              inferenceSecretStoreName,
				RefreshInterval:        inferenceSecretRefreshInterval,
				OpenBaoSecretMountPath: openBaoSecretMountPath,
			},
		}
		if err := inferenceProviderReconciler.SetupWithManager(mgr); err != nil {
			setupLog.ErrorContext(ctx,
				"failed to create controller",
				"error", err,
				"controller", "InferenceProvider",
			)
			os.Exit(1)
		}

		inferencePoolReconciler := &inferencepoolcontroller.Reconciler{
			Client: mgr.GetClient(),
			Scheme: mgr.GetScheme(),
		}
		if err := inferencePoolReconciler.SetupWithManager(mgr); err != nil {
			setupLog.ErrorContext(ctx,
				"failed to create controller",
				"error", err,
				"controller", "InferencePool",
			)
			os.Exit(1)
		}

		environments, err := environment.New(ctx, mgr.GetClient(), mgr.GetAPIReader(), environment.Config{
			Namespace:             managerServiceAccountNamespace,
			Repository:            environmentRepository,
			Insecure:              environmentRegistryInsecure,
			AuthSecret:            environmentRegistryAuthSecret,
			BuilderImage:          environmentBuilderImage,
			BuilderServiceAccount: environmentBuilderServiceAccount,
			NixCacheEndpoint:      nixCacheEndpoint,
			DefaultPackages:       sandboxcontroller.DefaultPackages,
		})
		if err != nil {
			return err
		}
		sandboxReconciler := &sandboxcontroller.Reconciler{
			Client:       mgr.GetClient(),
			Scheme:       mgr.GetScheme(),
			AgentGateway: agClient,
			TraceBackend: appTraceBackend,
			InferenceMaxBufferSize: &agentgatewayv1alpha1.ByteSize{
				Value: &bufferSize,
			},
			GuardrailStoreName: inferenceSecretStoreName,
			Environments:       environments,
		}
		if err := sandboxReconciler.SetupWithManager(mgr); err != nil {
			setupLog.ErrorContext(ctx,
				"failed to create controller",
				"error", err,
				"controller", "Sandbox",
			)
			os.Exit(1)
		}

		if enableWebhooks {
			err = agentwebhook.RegisterWithManager(
				mgr,
				agentwebhook.WebhookConfig{
					AgentDefaultImage: agentImage,
				},
			)
			if err != nil {
				setupLog.ErrorContext(ctx,
					"failed to create webhook",
					"error", err,
					"webhook", "Agent",
				)
				os.Exit(1)
			}
			if err := sandboxwebhook.RegisterWithManager(mgr); err != nil {
				setupLog.ErrorContext(ctx,
					"failed to create webhook",
					"error", err,
					"webhook", "Sandbox",
				)
				os.Exit(1)
			}
			if err := skillwebhook.RegisterWithManager(mgr); err != nil {
				setupLog.ErrorContext(ctx,
					"failed to create webhook",
					"error", err,
					"webhook", "Skill",
				)
				os.Exit(1)
			}
			if err := inferenceproviderwebhook.RegisterWithManager(mgr); err != nil {
				setupLog.ErrorContext(ctx,
					"failed to create webhook",
					"error", err,
					"webhook", "InferenceProvider",
				)
				os.Exit(1)
			}
			if err := inferencepoolwebhook.RegisterWithManager(mgr); err != nil {
				setupLog.ErrorContext(ctx,
					"failed to create webhook",
					"error", err,
					"webhook", "InferencePool",
				)
				os.Exit(1)
			}
			err = workflowschedulewebhook.RegisterWithManager(
				mgr,
				gwClient,
				managerGatewayTokenPath,
			)
			if err != nil {
				setupLog.ErrorContext(ctx,
					"failed to create webhook",
					"error", err,
					"webhook", "WorkflowSchedule",
				)
				os.Exit(1)
			}
			err = workflowrunwebhook.RegisterWithManager(
				mgr,
				gwClient,
				managerGatewayTokenPath,
			)
			if err != nil {
				setupLog.ErrorContext(ctx,
					"failed to create webhook",
					"error", err,
					"webhook", "WorkflowRun",
				)
				os.Exit(1)
			}
			if err := mcpconnwebhook.RegisterWithManager(mgr, mgr.GetClient()); err != nil {
				setupLog.ErrorContext(ctx,
					"failed to create webhook",
					"error", err,
					"webhook", "MCPConnection",
				)
				os.Exit(1)
			}
			err := tenantwebhook.RegisterWithManager(
				mgr,
				tenantwebhook.WebhookConfig{
					AgentQuota:     defQuota,
					DashboardQuota: defDashboardQuota,
					StepQuota:      defStepQuota,
				},
			)
			if err != nil {
				setupLog.ErrorContext(ctx,
					"failed to create webhook",
					"error", err,
					"webhook", "Tenant",
				)
				os.Exit(1)
			}
			if err := workspacewebhook.RegisterWithManager(mgr); err != nil {
				setupLog.ErrorContext(ctx,
					"failed to create webhook",
					"error", err,
					"webhook", "Workspace",
				)
				os.Exit(1)
			}
			if err := secretwebhook.RegisterWithManager(mgr); err != nil {
				setupLog.ErrorContext(ctx,
					"failed to create webhook",
					"error", err,
					"webhook", "Secret",
				)
				os.Exit(1)
			}
		}

		workflowScheduleReconciler := &workflowschedulecontroller.Reconciler{
			Client:          mgr.GetClient(),
			Scheme:          mgr.GetScheme(),
			ControllerImage: controllerImage,
		}
		if err := workflowScheduleReconciler.SetupWithManager(mgr); err != nil {
			setupLog.ErrorContext(ctx,
				"failed to create controller",
				"error", err,
				"controller", "WorkflowSchedule",
			)
			os.Exit(1)
		}

		// Workflow control requests must finish even when an agent stops
		// responding. The timeout also covers reading the response body.
		runClient, err := gatewayapi.NewClientWithResponses(
			gatewayURL,
			gatewayapi.WithHTTPClient(&http.Client{Timeout: 15 * time.Second}),
		)
		if err != nil {
			return fmt.Errorf("create workflow run gateway client: %w", err)
		}
		workflowRunReconciler := &workflowruncontroller.Reconciler{
			Client:          mgr.GetClient(),
			APIReader:       mgr.GetAPIReader(),
			GatewayClient:   runClient,
			OrphanRetention: workflowRunOrphanRetention,
			TokenPath:       managerGatewayTokenPath,
		}
		if err := workflowRunReconciler.SetupWithManager(mgr); err != nil {
			setupLog.ErrorContext(ctx,
				"failed to create controller",
				"error", err,
				"controller", "WorkflowRun",
			)
			os.Exit(1)
		}
		batchReconciler := &workflowruncontroller.BatchReconciler{
			Client:    mgr.GetClient(),
			APIReader: mgr.GetAPIReader(),
		}
		if err := batchReconciler.SetupWithManager(mgr); err != nil {
			setupLog.ErrorContext(ctx, "failed to create controller", "error", err, "controller", "StepBatch")
			os.Exit(1)
		}

		mcpConnReconciler := &mcpconn.MCPConnectionReconciler{
			Bao:                    baoClient,
			Client:                 mgr.GetClient(),
			Scheme:                 mgr.GetScheme(),
			AgentGateway:           agClient,
			OpenBaoSecretMountPath: openBaoSecretMountPath,
		}
		if err := mcpConnReconciler.SetupWithManager(mgr); err != nil {
			setupLog.ErrorContext(ctx,
				"failed to create controller",
				"error", err,
				"controller", "MCPConnection",
			)
			os.Exit(1)
		}
		extAuthRuntimeReconciler := &mcpconn.ExtAuthRuntimeReconciler{
			TraceBackend:            appTraceBackend,
			Bao:                     baoClient,
			Client:                  mgr.GetClient(),
			ControllerImage:         controllerImage,
			OpenBaoAddr:             openBaoAddr,
			OpenBaoSecretMountPath:  openBaoSecretMountPath,
			OpenBaoK8sAuthMountPath: openBaoK8sAuthMountPath,
			DelegationNamespace:     delegationNamespace,
		}
		if err := extAuthRuntimeReconciler.SetupWithManager(mgr); err != nil {
			setupLog.ErrorContext(ctx,
				"failed to create controller",
				"error", err,
				"controller", "ExtAuthRuntime",
			)
			os.Exit(1)
		}

		directClient, err := client.New(restCfg, client.Options{Scheme: mgr.GetScheme()})
		if err != nil {
			setupLog.ErrorContext(ctx,
				"failed to create direct controller client",
				"error", err,
			)
			os.Exit(1)
		}
		tenantReconciler := &tenant.Reconciler{
			Client:                         mgr.GetClient(),
			CertClient:                     cmClient,
			Direct:                         directClient,
			Scheme:                         mgr.GetScheme(),
			NixStorePVCName:                nixStorePVC,
			NixStorePVCSize:                nixPVCSize,
			NixStorePVCAccessModes:         nixPVCAccessModes,
			NixStorePVCStorageClass:        nixStoreStorageClass,
			SinjectorCASecretName:          sinjectorCASecretName,
			ClusterIssuerName:              tenantSinjectorClusterIssuerName,
			ManagerServiceAccountName:      managerServiceAccountName,
			ManagerServiceAccountNamespace: managerServiceAccountNamespace,
			GatewayServiceAccountName:      gatewayServiceAccountName,
			GatewayServiceAccountNamespace: gatewayServiceAccountNamespace,
			DefaultAgentQuota:              defQuota,
			DefaultDashboardQuota:          defDashboardQuota,
			DefaultStepQuota:               defStepQuota,
		}
		if err := tenantReconciler.SetupWithManager(mgr); err != nil {
			setupLog.ErrorContext(ctx,
				"failed to create controller",
				"error", err,
				"controller", "Tenant",
			)
			os.Exit(1)
		}

		workspaceReconciler := &workspacecontroller.Reconciler{
			Client:                         mgr.GetClient(),
			Direct:                         directClient,
			CertClient:                     cmClient,
			GatewayClient:                  gwClient,
			Scheme:                         mgr.GetScheme(),
			TokenPath:                      managerGatewayTokenPath,
			SinjectorCASecretName:          sinjectorCASecretName,
			ClusterIssuerName:              tenantSinjectorClusterIssuerName,
			GatewayServiceAccountName:      gatewayServiceAccountName,
			GatewayServiceAccountNamespace: gatewayServiceAccountNamespace,
			NixStorePVCName:                nixStorePVC,
			NixStorePVCSize:                nixPVCSize,
			NixStorePVCAccessModes:         nixPVCAccessModes,
			NixStorePVCStorageClass:        nixStoreStorageClass,
			NixCacheTarget:                 nixCacheTarget,
			SkillsS3Target:                 skillsS3Target,
		}
		if err := workspaceReconciler.SetupWithManager(mgr); err != nil {
			setupLog.ErrorContext(ctx,
				"failed to create controller",
				"error", err,
				"controller", "Workspace",
			)
			os.Exit(1)
		}

		secretReconciler := &secret.SecretReconciler{
			Bao:                    baoClient,
			Client:                 mgr.GetClient(),
			OpenBaoSecretMountPath: openBaoSecretMountPath,
		}
		if err := secretReconciler.SetupWithManager(mgr); err != nil {
			setupLog.ErrorContext(ctx,
				"failed to create controller",
				"error", err,
				"controller", "Secret",
			)
			os.Exit(1)
		}

		skillReconciler := &skill.Reconciler{
			Client:      mgr.GetClient(),
			Reader:      mgr.GetAPIReader(),
			StoreConfig: skillStoreConfig,
		}
		if err := skillReconciler.SetupWithManager(mgr); err != nil {
			setupLog.ErrorContext(ctx,
				"failed to create controller",
				"error", err,
				"controller", "Skill",
			)
			os.Exit(1)
		}

		// +kubebuilder:scaffold:builder

		if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
			setupLog.ErrorContext(ctx, "failed to set up health check", "error", err)
			os.Exit(1)
		}
		if err := mgr.AddReadyzCheck("webhook", webhookServer.StartedChecker()); err != nil {
			setupLog.ErrorContext(ctx, "failed to set up ready check", "error", err)
			os.Exit(1)
		}

		setupLog.InfoContext(ctx, "Starting manager")
		if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
			setupLog.ErrorContext(ctx, "failed to run manager", "error", err)
			os.Exit(1)
		}

		return nil
	},
}

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	utilruntime.Must(cmapi.AddToScheme(scheme))
	utilruntime.Must(ciliumv2.AddToScheme(scheme))
	utilruntime.Must(kueue.AddToScheme(scheme))
	utilruntime.Must(wfv1.AddToScheme(scheme))
	utilruntime.Must(externalsecretsv1.AddToScheme(scheme))
	utilruntime.Must(gwv1.Install(scheme))
	utilruntime.Must(agentgatewayv1alpha1.Install(scheme))
	// +kubebuilder:scaffold:scheme
}

func main() {
	ctx := context.Background()
	err := cmd.Run(ctx, os.Args)
	if err != nil {
		slog.ErrorContext(ctx, err.Error())
		os.Exit(1)
	}
}
