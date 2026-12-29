package subcommands

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	agentgatewayv1alpha1 "github.com/agentgateway/agentgateway/controller/api/v1alpha1/agentgateway"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	cmapi "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmclientset "github.com/cert-manager/cert-manager/pkg/client/clientset/versioned"
	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	externalsecretsv1 "github.com/external-secrets/external-secrets/apis/externalsecrets/v1"
	"github.com/urfave/cli/v3"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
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

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/controller/agent"
	guardrailcontroller "github.com/accuknox/agentz/internal/controller/guardrail"
	inferencepoolcontroller "github.com/accuknox/agentz/internal/controller/inferencepool"
	inferenceprovidercontroller "github.com/accuknox/agentz/internal/controller/inferenceprovider"
	"github.com/accuknox/agentz/internal/controller/installation"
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
	"github.com/accuknox/agentz/internal/resources"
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
	"github.com/accuknox/agentz/internal/workflow"
	"github.com/accuknox/agentz/internal/workflow/results"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// ManagerCmd runs the Kubernetes controller manager.
var ManagerCmd = newManagerCmd()

type managerConfig struct {
	worker                bool
	metricsAddr           string
	webhookCertPath       string
	enableLeaderElection  bool
	probeAddr             string
	secureMetrics         bool
	enableHTTP2           bool
	agentImage            string
	browserImage          string
	browserSeccompProfile string
	controllerImage       string
	agentNixStoreSize     string
	gatewayURL            string
	resourcesFile         string

	inferenceMaxBufferSize                        string
	agentgatewayTraceMode                         string
	agentgatewayTraceServiceName                  string
	agentgatewayTraceServiceNamespace             string
	agentgatewayTraceServicePort                  int
	agentgatewayTraceHost                         string
	agentgatewayTracePort                         int
	delegationTracePort                           int
	openBaoAddr                                   string
	managerOpenBaoAddr                            string
	openBaoSecretMountPath                        string
	openBaoK8sAuthMountPath                       string
	managerOpenBaoK8sAuthRole                     string
	managerOpenBaoK8sAuthTokenPath                string
	managerGatewayTokenPath                       string
	managerGatewayTokenAudience                   string
	managerServiceAccountName                     string
	managerServiceAccountNamespace                string
	gatewayServiceAccountName                     string
	gatewayServiceAccountNamespace                string
	sinjectorCASecretName                         string
	nixCacheEndpoint                              string
	environmentRepository                         string
	environmentRegistryInsecure                   bool
	environmentRegistryAuthSecret                 string
	environmentRegistryPullSecret                 string
	environmentBuilderImage                       string
	environmentBuilderServiceAccount              string
	skillsS3Endpoint                              string
	skillsS3Region                                string
	skillsS3Bucket                                string
	tenantSinjectorClusterIssuerName              string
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
	watchNamespace                                string
	workflowRunOrphanRetention                    time.Duration
	inferenceSecretStoreName                      string
	inferenceSecretRefreshInterval                time.Duration
	delegationNamespace                           string
}

func newManagerCmd() *cli.Command {
	var cfg managerConfig
	textFlag := func(dest *string, name, value, usage string) cli.Flag {
		return &cli.StringFlag{
			Name:        name,
			Usage:       usage,
			Value:       value,
			Destination: dest,
			Config:      cli.StringConfig{TrimSpace: true},
		}
	}
	quotaCount := func(dest *int32, name string, value int32, usage string) cli.Flag {
		return &cli.Int32Flag{
			Name:        "tenant-dashboard-quota-" + name,
			Usage:       usage,
			Value:       value,
			Destination: dest,
		}
	}
	quotaBytes := func(dest *string, name, value, usage string) cli.Flag {
		return &cli.StringFlag{
			Name:        "tenant-dashboard-quota-" + name,
			Usage:       usage,
			Value:       value,
			Destination: dest,
		}
	}
	return &cli.Command{
		Name:  "manager",
		Usage: "Kubernetes controller manager for managing agents",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:        "worker",
				Destination: &cfg.worker,
				Usage:       "Run controllers on a self-hosted worker",
			},
			&cli.StringFlag{
				Name:        "metrics-bind-address",
				Value:       "0",
				Destination: &cfg.metricsAddr,
			},
			&cli.StringFlag{
				Name:        "health-probe-bind-address",
				Value:       ":8081",
				Destination: &cfg.probeAddr,
			},
			&cli.BoolFlag{Name: "leader-elect", Destination: &cfg.enableLeaderElection},
			&cli.BoolFlag{
				Name:        "metrics-secure",
				Value:       true,
				Destination: &cfg.secureMetrics,
			},
			&cli.StringFlag{Name: "webhook-cert-path", Destination: &cfg.webhookCertPath},
			&cli.BoolFlag{Name: "enable-http2", Destination: &cfg.enableHTTP2},
			&cli.DurationFlag{
				Name:        "workflowrun-orphan-retention",
				Usage:       "Age limit for terminal orphan WorkflowRuns and idle chat StepRuns. 0 disables pruning",
				Value:       workflowruncontroller.DefaultOrphanRetention,
				Destination: &cfg.workflowRunOrphanRetention,
			},
			textFlag(&cfg.controllerImage, "controller-image", "", "Container image for workflow schedule CronJob pods"),
			textFlag(&cfg.agentNixStoreSize, "agent-nix-store-size", "5Gi", "Default claim size for Agents that set no nixStoreSize"),
			&cli.StringFlag{
				Name:        "browser-seccomp-profile",
				Usage:       "Node-local seccomp profile for Chromium user namespaces",
				Destination: &cfg.browserSeccompProfile,
			},
			&cli.StringFlag{
				Name:        "browser-image",
				Usage:       "Browser worker image for browser-enabled Agents",
				Destination: &cfg.browserImage,
			},
			textFlag(&cfg.agentImage, "agent-image", "", "Platform base image for Agents that set no image"),
			&cli.StringFlag{
				Name:        "resources-file",
				Usage:       "Path to resources.yaml holding the tier catalog and Tenant pod sizing",
				Required:    true,
				Destination: &cfg.resourcesFile,
			},
			textFlag(&cfg.gatewayURL, "gateway-url", "http://localhost:8090", "Gateway base URL exposed to Agent workflow tools"),
			textFlag(&cfg.inferenceMaxBufferSize, "inference-max-buffer-size", "32Mi",
				"Inference gateway body buffer size as a Kubernetes quantity"),
			textFlag(&cfg.agentgatewayTraceMode, "agentgateway-trace-mode", string(sandboxcontroller.TraceBackendModeService),
				"OTLP/gRPC backend mode used by agentgateway for MCP traces: service or static"),
			textFlag(&cfg.agentgatewayTraceServiceName, "agentgateway-trace-service-name", "observer",
				"Kubernetes Service name for the agentgateway MCP trace backend"),
			textFlag(&cfg.agentgatewayTraceServiceNamespace, "agentgateway-trace-service-namespace", "agentz-system",
				"Kubernetes namespace for the agentgateway MCP trace Service backend"),
			&cli.IntFlag{
				Name:        "agentgateway-trace-service-port",
				Usage:       "Port for the agentgateway MCP trace Service backend",
				Value:       4317,
				Destination: &cfg.agentgatewayTraceServicePort,
			},
			textFlag(&cfg.agentgatewayTraceHost, "agentgateway-trace-host", "", "Static host or IP for the agentgateway MCP trace backend"),
			&cli.IntFlag{
				Name:        "delegation-trace-port",
				Usage:       "Network-isolated app OTLP port on the configured trace backend",
				Value:       4318,
				Destination: &cfg.delegationTracePort,
			},
			&cli.IntFlag{
				Name:        "agentgateway-trace-port",
				Usage:       "Static port for the agentgateway MCP trace backend",
				Value:       4317,
				Destination: &cfg.agentgatewayTracePort,
			},
			textFlag(&cfg.nixCacheEndpoint, "nix-cache-endpoint", "https://cache.nixos.org",
				"Nix binary cache endpoint used by environment builds"),
			&cli.StringFlag{
				Name:        "environment-repository",
				Usage:       "OCI repository receiving environment images",
				Required:    true,
				Destination: &cfg.environmentRepository,
				Config:      cli.StringConfig{TrimSpace: true},
			},
			&cli.BoolFlag{
				Name:        "environment-registry-insecure",
				Usage:       "Reach the environment registry over plain HTTP",
				Destination: &cfg.environmentRegistryInsecure,
			},
			textFlag(&cfg.environmentRegistryAuthSecret, "environment-registry-auth-secret", "",
				"Docker-config Secret in the manager namespace that can push and delete environment images. If empty, the manager uses ECR workload identity"),
			textFlag(&cfg.environmentRegistryPullSecret, "environment-registry-pull-secret", "",
				"Read-only docker-config Secret in the manager namespace. Workspace namespaces copy it to pull environment images. If empty, nodes pull with their own credentials"),
			&cli.StringFlag{
				Name:        "environment-builder-image",
				Usage:       "Container image that builds environment images",
				Required:    true,
				Destination: &cfg.environmentBuilderImage,
				Config:      cli.StringConfig{TrimSpace: true},
			},
			textFlag(&cfg.environmentBuilderServiceAccount, "environment-builder-service-account", "default",
				"ServiceAccount in the manager namespace that runs environment builds"),
			&cli.StringFlag{
				Name:        "skills-s3-endpoint",
				Usage:       "S3-compatible endpoint for immutable skill storage",
				Destination: &cfg.skillsS3Endpoint,
				Config:      cli.StringConfig{TrimSpace: true},
			},
			&cli.StringFlag{
				Name:        "skills-s3-region",
				Usage:       "S3 region for immutable skill storage",
				Value:       "us-east-1",
				Destination: &cfg.skillsS3Region,
				Config:      cli.StringConfig{TrimSpace: true},
			},
			&cli.StringFlag{
				Name:        "skills-s3-bucket",
				Usage:       "S3 bucket for immutable skill storage",
				Destination: &cfg.skillsS3Bucket,
				Config:      cli.StringConfig{TrimSpace: true},
			},
			textFlag(&cfg.openBaoAddr, "openbao-addr", "http://openbao.openbao.svc.cluster.local:8200", "OpenBao server address"),
			&cli.StringFlag{
				Name:        "manager-openbao-addr",
				Usage:       "Controller-manager OpenBao address for provisioning",
				Hidden:      true,
				Destination: &cfg.managerOpenBaoAddr,
				Config:      cli.StringConfig{TrimSpace: true},
			},
			textFlag(&cfg.openBaoSecretMountPath, "openbao-secret-mount-path", "kv", "OpenBao KV v2 secret engine mount path"),
			textFlag(&cfg.openBaoK8sAuthMountPath, "openbao-k8s-auth-mount-path", "kubernetes", "OpenBao Kubernetes auth mount path"),
			textFlag(&cfg.managerOpenBaoK8sAuthRole, "manager-openbao-k8s-auth-role", "manager",
				"OpenBao Kubernetes auth role for controller-manager provisioning"),
			textFlag(
				&cfg.managerOpenBaoK8sAuthTokenPath,
				"manager-openbao-k8s-auth-token-path",
				"/var/run/secrets/kubernetes.io/serviceaccount/token",
				"Kubernetes service account token path for manager OpenBao auth",
			),
			textFlag(&cfg.managerGatewayTokenPath, "manager-gateway-token-path", "/var/run/secrets/agentz/gateway/token",
				"Projected Kubernetes service account token path for gateway auth"),
			textFlag(&cfg.inferenceSecretStoreName, "inference-secret-store-name", "agentz-inference",
				"ClusterSecretStore used for inference provider credentials"),
			&cli.DurationFlag{
				Name:        "inference-secret-refresh-interval",
				Usage:       "ExternalSecret refresh interval for inference credentials",
				Value:       time.Minute,
				Destination: &cfg.inferenceSecretRefreshInterval,
			},
			textFlag(&cfg.managerGatewayTokenAudience, "manager-gateway-token-audience", "agentz-gateway",
				"Audience for projected Kubernetes service account tokens used for gateway auth"),
			textFlag(&cfg.managerServiceAccountName, "manager-service-account-name", "",
				"Manager ServiceAccount name granted tenant gateway access"),
			textFlag(&cfg.managerServiceAccountNamespace, "manager-service-account-namespace", "",
				"Manager ServiceAccount namespace granted tenant gateway access"),
			textFlag(&cfg.gatewayServiceAccountName, "gateway-service-account-name", "gateway",
				"Gateway ServiceAccount granted access in managed namespaces"),
			textFlag(&cfg.gatewayServiceAccountNamespace, "gateway-service-account-namespace", "agentz-system",
				"Namespace containing the Gateway ServiceAccount"),
			textFlag(&cfg.sinjectorCASecretName, "sinjector-ca-secret-name", "sinjector",
				"Tenant-scoped cert-manager Secret containing SIP CA cert/key/bundle"),
			textFlag(&cfg.tenantSinjectorClusterIssuerName, "tenant-sinjector-clusterissuer-name", "",
				"Pre-created cert-manager ClusterIssuer used for tenant sinjector CA certificates"),
			quotaCount(&cfg.tenantDashboardQuotaDashboardsPerAgent, "dashboards-per-agent", 25,
				"Default maximum dashboard count per Agent"),
			quotaCount(&cfg.tenantDashboardQuotaWidgetsPerDashboard, "widgets-per-dashboard", 24,
				"Default maximum widget count per dashboard"),
			quotaBytes(&cfg.tenantDashboardQuotaRequestBytes, "request-bytes", "256Ki", "Default maximum dashboard publish request size"),
			quotaCount(&cfg.tenantDashboardQuotaRecordsPerRequest, "records-per-request", 100,
				"Default maximum records per dashboard publish"),
			quotaCount(&cfg.tenantDashboardQuotaRequestsPerMinutePerAgent, "requests-per-minute-per-agent", 30,
				"Default dashboard publish attempts per minute per Agent"),
			quotaBytes(&cfg.tenantDashboardQuotaAcceptedBytesPerDay, "accepted-bytes-per-day", "64Mi",
				"Default accepted dashboard bytes per day per Tenant"),
			&cli.Int64Flag{
				Name:        "tenant-dashboard-quota-temporal-records-per-day",
				Usage:       "Default accepted temporal records per day per Tenant",
				Value:       50_000,
				Destination: &cfg.tenantDashboardQuotaTemporalRecordsPerDay,
			},
			&cli.Int64Flag{
				Name:        "tenant-dashboard-quota-retained-temporal-records",
				Usage:       "Default retained temporal records per Tenant",
				Value:       1_500_000,
				Destination: &cfg.tenantDashboardQuotaRetainedTemporalRecords,
			},
			quotaBytes(&cfg.tenantDashboardQuotaLatestBytesPerAgent, "latest-bytes-per-agent", "64Mi",
				"Default latest-widget bytes per Agent"),
			quotaCount(&cfg.tenantDashboardQuotaRequestsPerMinutePerUser, "requests-per-minute-per-user", 30,
				"Default dashboard query attempts per minute per user"),
			&cli.Int64Flag{
				Name:        "tenant-dashboard-quota-returned-cells-per-hour",
				Usage:       "Default returned dashboard cells per hour per Tenant",
				Value:       5_000_000,
				Destination: &cfg.tenantDashboardQuotaReturnedCellsPerHour,
			},
			quotaCount(&cfg.tenantDashboardQuotaConcurrentRequests, "concurrent-requests", 4,
				"Default concurrent dashboard queries per Tenant"),
			quotaCount(&cfg.tenantDashboardQuotaCellsPerRequest, "cells-per-request", 50_000,
				"Default maximum returned cells per dashboard query"),
			quotaBytes(&cfg.tenantDashboardQuotaResponseBytes, "response-bytes", "2Mi",
				"Default maximum encoded dashboard query response size"),
			quotaCount(&cfg.tenantDashboardQuotaPointsPerSeries, "points-per-series", 500,
				"Default maximum returned points per dashboard series"),
			&cli.DurationFlag{
				Name:        "tenant-dashboard-quota-timeout",
				Usage:       "Default PostgreSQL timeout for one dashboard query",
				Value:       5 * time.Second,
				Destination: &cfg.tenantDashboardQuotaTimeout,
			},
			textFlag(&cfg.watchNamespace, "watch-namespace", "", "Namespace(s) to watch and manage. Use commas for multiple."),
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			cfg.delegationNamespace = c.String("delegation-namespace")
			return runManager(ctx, cfg)
		},
	}
}

func runManager(ctx context.Context, cfg managerConfig) error {
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	utilruntime.Must(cmapi.AddToScheme(scheme))
	utilruntime.Must(ciliumv2.AddToScheme(scheme))
	utilruntime.Must(kueue.AddToScheme(scheme))
	utilruntime.Must(wfv1.AddToScheme(scheme))
	utilruntime.Must(externalsecretsv1.AddToScheme(scheme))
	utilruntime.Must(gwv1.Install(scheme))
	utilruntime.Must(agentgatewayv1alpha1.Install(scheme))
	setupLog := slog.Default().With("logger", "setup")

	resourcesConfig, err := resources.Load(cfg.resourcesFile)
	if err != nil {
		return err
	}

	bufferSize, err := resource.ParseQuantity(cfg.inferenceMaxBufferSize)
	if err != nil {
		return fmt.Errorf("invalid inference-max-buffer-size: %w", err)
	}
	if bufferSize.CmpInt64(1) < 0 || bufferSize.CmpInt64(math.MaxUint32) > 0 {
		return fmt.Errorf("inference-max-buffer-size must be between 1 and %d bytes", math.MaxUint32)
	}

	// HTTP/2 stays disabled by default because of the HTTP/2 Stream
	// Cancellation and Rapid Reset CVEs:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	var tlsOpts []func(*tls.Config)
	if !cfg.enableHTTP2 {
		tlsOpts = append(tlsOpts, func(c *tls.Config) {
			setupLog.InfoContext(ctx, "Disabling HTTP/2")
			c.NextProtos = []string{"http/1.1"}
		})
	}

	webhookServerOptions := webhook.Options{TLSOpts: tlsOpts}
	if cfg.webhookCertPath != "" {
		setupLog.InfoContext(ctx, "initializing webhook certificate watcher using provided certificates",
			"webhook-cert-path", cfg.webhookCertPath,
		)
		webhookServerOptions.CertDir = cfg.webhookCertPath
	}

	webhookServer := webhook.NewServer(webhookServerOptions)

	// More info:
	// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.3/pkg/metrics/server
	// - https://book.kubebuilder.io/reference/metrics.html
	metricsServerOptions := metricsserver.Options{
		BindAddress:   cfg.metricsAddr,
		SecureServing: cfg.secureMetrics,
		TLSOpts:       tlsOpts,
	}

	if cfg.secureMetrics {
		// filterProvider is used to protect the metrics endpoint with
		// authn/authz. These configurations ensure that only authorized
		// users and service accounts can access the metrics endpoint.
		//
		// More info:
		// https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.3/pkg/metrics/filters#WithAuthenticationAndAuthorization
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	mgrOptions := ctrl.Options{
		Scheme:                        scheme,
		Metrics:                       metricsServerOptions,
		WebhookServer:                 webhookServer,
		HealthProbeBindAddress:        cfg.probeAddr,
		LeaderElection:                cfg.enableLeaderElection,
		LeaderElectionID:              "d8e356e5.accuknox.com",
		LeaderElectionReleaseOnCancel: true,
	}

	if cfg.watchNamespace != "" {
		defaultNamespaces := make(map[string]cache.Config)
		for ns := range strings.SplitSeq(cfg.watchNamespace, ",") {
			defaultNamespaces[strings.TrimSpace(ns)] = cache.Config{}
		}
		mgrOptions.Cache = cache.Options{DefaultNamespaces: defaultNamespaces}
		setupLog.InfoContext(ctx, "watching namespace(s)", "namespaces", cfg.watchNamespace)
	}
	// Cache only Agent activity Leases and pods, not every node heartbeat
	// or tenant pod.
	activityLeases, err := labels.Parse(agentzv1alpha1.AgentActivityLeaseLabel)
	if err != nil {
		return fmt.Errorf("parse activity lease selector: %w", err)
	}
	mgrOptions.Cache.ByObject = map[client.Object]cache.ByObject{
		&coordinationv1.Lease{}: {Label: activityLeases},
		&corev1.Pod{}:           {Label: agent.PodLabels, Transform: cache.TransformStripManagedFields()},
	}

	if cfg.worker {
		mgrOptions.Cache.ByObject[&discoveryv1.EndpointSlice{}] = cache.ByObject{
			Namespaces: map[string]cache.Config{corev1.NamespaceDefault: {}},
			Label:      labels.SelectorFromSet(labels.Set{discoveryv1.LabelServiceName: "kubernetes"}),
		}
	}

	restCfg, err := ctrl.GetConfig()
	if err != nil {
		return fmt.Errorf("load Kubernetes config: %w", err)
	}

	mgr, err := ctrl.NewManager(restCfg, mgrOptions)
	if err != nil {
		return fmt.Errorf("start manager: %w", err)
	}
	indexes := []func(context.Context, client.FieldIndexer) error{
		mcp.IndexSandboxMCPConnections,
		sandboxutil.IndexAgentsBySandbox,
		inference.IndexSandboxes,
		inference.IndexPools,
		workflowschedulecontroller.IndexWorkflowRunsBySchedule,
	}
	for _, index := range indexes {
		if err := index(ctx, mgr.GetFieldIndexer()); err != nil {
			return fmt.Errorf("register field index: %w", err)
		}
	}

	gwClient, err := gatewayapi.NewClientWithResponses(cfg.gatewayURL, gatewayapi.WithHTTPClient(&http.Client{}))
	if err != nil {
		return fmt.Errorf("create gateway client: %w", err)
	}
	cmClient, err := cmclientset.NewForConfig(restCfg)
	if err != nil {
		return fmt.Errorf("create cert-manager clientset: %w", err)
	}
	if cfg.openBaoAddr == "" {
		return fmt.Errorf("openbao addr is required")
	}
	if cfg.openBaoSecretMountPath == "" {
		return fmt.Errorf("openbao secret mount path is required")
	}
	if cfg.sinjectorCASecretName == "" {
		return fmt.Errorf("sinjector ca secret name is required")
	}
	if cfg.agentImage == "" {
		return fmt.Errorf("agent image is required")
	}
	if cfg.tenantSinjectorClusterIssuerName == "" {
		return fmt.Errorf("tenant sinjector clusterissuer name is required")
	}
	traceBackend, err := sandboxcontroller.ParseTraceBackend(
		cfg.agentgatewayTraceMode,
		cfg.agentgatewayTraceServiceName,
		cfg.agentgatewayTraceServiceNamespace,
		cfg.agentgatewayTraceServicePort,
		cfg.agentgatewayTraceHost,
		cfg.agentgatewayTracePort,
	)
	if err != nil {
		return err
	}
	if cfg.delegationTracePort < 1 || cfg.delegationTracePort > 65535 {
		return fmt.Errorf("delegation trace port must be between 1 and 65535")
	}
	delegated := cfg.delegationNamespace != ""
	appTraceBackend := traceBackend
	switch appTraceBackend.Mode {
	case sandboxcontroller.TraceBackendModeService:
		if delegated && cfg.delegationTracePort == cfg.agentgatewayTraceServicePort {
			return fmt.Errorf("delegated app traces require a separate collector port")
		}
		appTraceBackend.ServicePort = gwv1.PortNumber(cfg.delegationTracePort)
	case sandboxcontroller.TraceBackendModeStatic:
		if delegated && cfg.delegationTracePort == cfg.agentgatewayTracePort {
			return fmt.Errorf("delegated app traces require a separate collector port")
		}
		appTraceBackend.Port = gwv1.PortNumber(cfg.delegationTracePort)
	}
	skillStoreConfig := skillpkg.Config{
		Endpoint:        cfg.skillsS3Endpoint,
		Region:          cfg.skillsS3Region,
		Bucket:          cfg.skillsS3Bucket,
		AccessKeyID:     strings.TrimSpace(os.Getenv("AGENTZ_SKILLS_S3_ACCESS_KEY_ID")),
		SecretAccessKey: strings.TrimSpace(os.Getenv("AGENTZ_SKILLS_S3_SECRET_ACCESS_KEY")),
	}
	if err := skillStoreConfig.Validate(); err != nil {
		return err
	}
	skillsS3Target, err := networkpolicy.URLTarget(skillStoreConfig.Endpoint)
	if err != nil {
		return fmt.Errorf("parse skills s3 endpoint: %w", err)
	}

	agentNixStoreSize, err := resource.ParseQuantity(cfg.agentNixStoreSize)
	if err != nil || agentNixStoreSize.Sign() <= 0 {
		return fmt.Errorf("invalid agent nix store size %q", cfg.agentNixStoreSize)
	}
	dashboardRequestBytes, err := resource.ParseQuantity(cfg.tenantDashboardQuotaRequestBytes)
	if err != nil {
		return fmt.Errorf("parse Tenant dashboard request bytes: %w", err)
	}
	dashboardAcceptedBytes, err := resource.ParseQuantity(cfg.tenantDashboardQuotaAcceptedBytesPerDay)
	if err != nil {
		return fmt.Errorf("parse Tenant dashboard accepted bytes: %w", err)
	}
	dashboardLatestBytes, err := resource.ParseQuantity(cfg.tenantDashboardQuotaLatestBytesPerAgent)
	if err != nil {
		return fmt.Errorf("parse Tenant dashboard latest bytes: %w", err)
	}
	dashboardResponseBytes, err := resource.ParseQuantity(cfg.tenantDashboardQuotaResponseBytes)
	if err != nil {
		return fmt.Errorf("parse Tenant dashboard response bytes: %w", err)
	}
	defDashboardQuota := agentzv1alpha1.DashboardQuota{
		DashboardsPerAgent:  cfg.tenantDashboardQuotaDashboardsPerAgent,
		WidgetsPerDashboard: cfg.tenantDashboardQuotaWidgetsPerDashboard,
		Publish: agentzv1alpha1.DashboardPublishQuota{
			RequestBytes:              dashboardRequestBytes,
			RecordsPerRequest:         cfg.tenantDashboardQuotaRecordsPerRequest,
			RequestsPerMinutePerAgent: cfg.tenantDashboardQuotaRequestsPerMinutePerAgent,
			AcceptedBytesPerDay:       dashboardAcceptedBytes,
			TemporalRecordsPerDay:     cfg.tenantDashboardQuotaTemporalRecordsPerDay,
			RetainedTemporalRecords:   cfg.tenantDashboardQuotaRetainedTemporalRecords,
			LatestBytesPerAgent:       dashboardLatestBytes,
		},
		Query: agentzv1alpha1.DashboardQueryQuota{
			RequestsPerMinutePerUser: cfg.tenantDashboardQuotaRequestsPerMinutePerUser,
			ReturnedCellsPerHour:     cfg.tenantDashboardQuotaReturnedCellsPerHour,
			ConcurrentRequests:       cfg.tenantDashboardQuotaConcurrentRequests,
			CellsPerRequest:          cfg.tenantDashboardQuotaCellsPerRequest,
			ResponseBytes:            dashboardResponseBytes,
			PointsPerSeries:          cfg.tenantDashboardQuotaPointsPerSeries,
			Timeout:                  metav1.Duration{Duration: cfg.tenantDashboardQuotaTimeout},
		},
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
	destinations := networkpolicy.Destinations{Private: cfg.worker}
	if cfg.worker {
		destinations.ProtectedNamespaces = networkpolicy.InfrastructureNamespaces(
			cfg.managerServiceAccountNamespace, cfg.gatewayURL, cfg.openBaoAddr, traceBackend.Endpoint(), skillStoreConfig.Endpoint)
		destinations.ProtectedAddrs, err = networkpolicy.APIServerAddrs(ctx, mgr.GetAPIReader())
		if err != nil {
			return err
		}
	}
	runtimeConfig := agent.RuntimeConfig{
		Destinations:            destinations,
		AgentDefaultImage:       cfg.agentImage,
		BrowserImage:            cfg.browserImage,
		BrowserSeccompProfile:   cfg.browserSeccompProfile,
		GatewayURL:              cfg.gatewayURL,
		TraceEndpoint:           traceBackend.Endpoint(),
		OpenBaoAddr:             cfg.openBaoAddr,
		OpenBaoSecretMountPath:  cfg.openBaoSecretMountPath,
		OpenBaoK8sAuthMountPath: cfg.openBaoK8sAuthMountPath,
		GatewayTokenAudience:    cfg.managerGatewayTokenAudience,
		SkillStore:              skillStoreConfig,
		ControllerImage:         cfg.controllerImage,
		SinjectorCASecretName:   cfg.sinjectorCASecretName,
		TenantPods:              resourcesConfig.TenantPods,
		Tiers:                   resourcesConfig.Tiers,
	}
	var registryPullSecret client.ObjectKey
	if cfg.environmentRegistryPullSecret != "" {
		registryPullSecret = client.ObjectKey{
			Namespace: cfg.managerServiceAccountNamespace,
			Name:      cfg.environmentRegistryPullSecret,
		}
		runtimeConfig.ImagePullSecrets = []corev1.LocalObjectReference{
			{Name: agentzv1alpha1.WorkspaceRegistryPullSecretName},
		}
	}

	baoAddr := cfg.managerOpenBaoAddr
	if baoAddr == "" {
		baoAddr = cfg.openBaoAddr
	}
	if cfg.managerOpenBaoK8sAuthRole == "" {
		return fmt.Errorf("manager openbao k8s auth role is required")
	}
	// Controllers share one token kept fresh for the manager's lifetime.
	baoClient, err := openbao.NewClient(
		ctx,
		baoAddr,
		cfg.managerOpenBaoK8sAuthRole,
		cfg.openBaoK8sAuthMountPath,
		cfg.managerOpenBaoK8sAuthTokenPath,
	)
	if err != nil {
		return fmt.Errorf("create manager OpenBao client: %w", err)
	}

	// Controller requests to the gateway must finish even when an agent
	// stops responding. The timeout also covers reading the response body.
	controlClient, err := gatewayapi.NewClientWithResponses(
		cfg.gatewayURL,
		gatewayapi.WithHTTPClient(&http.Client{Timeout: 15 * time.Second}),
	)
	if err != nil {
		return fmt.Errorf("create gateway control client: %w", err)
	}
	reconciler := &agent.Reconciler{
		Client:          mgr.GetClient(),
		APIReader:       mgr.GetAPIReader(),
		Scheme:          mgr.GetScheme(),
		Config:          runtimeConfig,
		Bao:             agent.NewOpenBaoProvisioner(baoClient),
		GatewayClient:   controlClient,
		TokenPath:       cfg.managerGatewayTokenPath,
		CustomerCluster: cfg.worker,
	}
	guardrailConnectionReconciler := &guardrailcontroller.ConnectionReconciler{
		CustomerCluster:        cfg.worker,
		Destinations:           destinations,
		Client:                 mgr.GetClient(),
		StoreName:              cfg.inferenceSecretStoreName,
		Bao:                    baoClient,
		OpenBaoSecretMountPath: cfg.openBaoSecretMountPath,
	}
	guardrailPolicyReconciler := &guardrailcontroller.PolicyReconciler{Client: mgr.GetClient()}
	inferenceProviderReconciler := &inferenceprovidercontroller.Reconciler{
		Bao:      baoClient,
		Client:   mgr.GetClient(),
		Scheme:   mgr.GetScheme(),
		Recorder: mgr.GetEventRecorder("inference-provider"),
		Config: inferenceprovidercontroller.ReconcilerConfig{
			CustomerCluster:        cfg.worker,
			Destinations:           destinations,
			StoreName:              cfg.inferenceSecretStoreName,
			RefreshInterval:        cfg.inferenceSecretRefreshInterval,
			OpenBaoSecretMountPath: cfg.openBaoSecretMountPath,
		},
	}
	inferencePoolReconciler := &inferencepoolcontroller.Reconciler{
		StoreName:       cfg.inferenceSecretStoreName,
		RefreshInterval: cfg.inferenceSecretRefreshInterval,
		Client:          mgr.GetClient(),
		Scheme:          mgr.GetScheme(),
	}
	environments, err := environment.New(ctx, mgr.GetClient(), mgr.GetAPIReader(), environment.Config{
		Namespace:             cfg.managerServiceAccountNamespace,
		Repository:            cfg.environmentRepository,
		Insecure:              cfg.environmentRegistryInsecure,
		AuthSecret:            cfg.environmentRegistryAuthSecret,
		BuilderImage:          cfg.environmentBuilderImage,
		BuilderServiceAccount: cfg.environmentBuilderServiceAccount,
		NixCacheEndpoint:      cfg.nixCacheEndpoint,
		DefaultPackages:       sandboxcontroller.DefaultPackages,
	})
	if err != nil {
		return err
	}
	if err := mgr.Add(environments); err != nil {
		return err
	}
	sandboxReconciler := &sandboxcontroller.Reconciler{
		Destinations:           destinations,
		Client:                 mgr.GetClient(),
		Scheme:                 mgr.GetScheme(),
		TraceBackend:           appTraceBackend,
		InferenceMaxBufferSize: &agentgatewayv1alpha1.ByteSize{Value: &bufferSize},
		GuardrailStoreName:     cfg.inferenceSecretStoreName,
		Environments:           environments,
		ProxyResources:         resourcesConfig.TenantPods.Proxy,
		Tiers:                  resourcesConfig.Tiers,
	}
	webhooks := []func(ctrl.Manager) error{
		skillwebhook.RegisterWithManager,
		inferencepoolwebhook.RegisterWithManager,
		workspacewebhook.RegisterWithManager,
		func(mgr ctrl.Manager) error { return inferenceproviderwebhook.RegisterWithManager(mgr, destinations) },
		func(mgr ctrl.Manager) error { return sandboxwebhook.RegisterWithManager(mgr, destinations) },
		func(mgr ctrl.Manager) error { return secretwebhook.RegisterWithManager(mgr, destinations) },
	}
	for _, register := range webhooks {
		if err := register(mgr); err != nil {
			return fmt.Errorf("register webhook: %w", err)
		}
	}
	err = agentwebhook.RegisterWithManager(mgr, resourcesConfig.Tiers, agentNixStoreSize)
	if err != nil {
		return fmt.Errorf("register Agent webhook: %w", err)
	}
	definitions := workflow.Definitions{
		Reader: mgr.GetAPIReader(),
		Read:   workflow.GatewayReader(gwClient, cfg.managerGatewayTokenPath),
	}
	var workerResults *results.Store
	if cfg.worker {
		files, err := skillStoreConfig.S3(ctx)
		if err != nil {
			return fmt.Errorf("create workflow store: %w", err)
		}
		workerResults = &results.Store{
			Reader: mgr.GetAPIReader(),
			Files:  files,
			Bucket: skillStoreConfig.Bucket,
		}
		objects := workflow.Objects{Files: files, Bucket: skillStoreConfig.Bucket}
		definitions.Read = objects.Get
		if err := workflowruncontroller.WatchRevisions(mgr, objects); err != nil {
			return err
		}
	}
	err = workflowschedulewebhook.RegisterWithManager(mgr, definitions)
	if err != nil {
		return fmt.Errorf("register WorkflowSchedule webhook: %w", err)
	}
	err = workflowrunwebhook.RegisterWithManager(mgr, definitions)
	if err != nil {
		return fmt.Errorf("register WorkflowRun webhook: %w", err)
	}
	if err := mcpconnwebhook.RegisterWithManager(mgr, mgr.GetClient(), destinations); err != nil {
		return fmt.Errorf("register MCPConnection webhook: %w", err)
	}
	tenantWebhookConfig := tenantwebhook.WebhookConfig{
		DashboardQuota: defDashboardQuota,
		TenantPods:     resourcesConfig.TenantPods,
	}
	if err := tenantwebhook.RegisterWithManager(mgr, tenantWebhookConfig); err != nil {
		return fmt.Errorf("register Tenant webhook: %w", err)
	}

	workflowScheduleReconciler := &workflowschedulecontroller.Reconciler{
		Client:           mgr.GetClient(),
		Scheme:           mgr.GetScheme(),
		ControllerImage:  cfg.controllerImage,
		TriggerResources: resourcesConfig.TenantPods.WorkflowTrigger,
		Tiers:            resourcesConfig.Tiers,
	}
	clientset, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return fmt.Errorf("create Kubernetes clientset: %w", err)
	}
	workflowRunReconciler := &workflowruncontroller.Reconciler{
		ReadRevision:  definitions.Read,
		Results:       workerResults,
		Client:        mgr.GetClient(),
		APIReader:     mgr.GetAPIReader(),
		GatewayClient: controlClient,
		Agents: agentexec.Local{
			Leases:    clientset.CoordinationV1(),
			Resources: mgr.GetClient(),
			Activity:  &agentexec.Activity{},
		},
		Environments:    environments,
		OrphanRetention: cfg.workflowRunOrphanRetention,
		TokenPath:       cfg.managerGatewayTokenPath,
	}
	stepRunReconciler := &workflowruncontroller.StepRunReconciler{
		Client:    mgr.GetClient(),
		Retention: cfg.workflowRunOrphanRetention,
	}
	batchReconciler := &workflowruncontroller.BatchReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
	}
	mcpConnReconciler := &mcpconn.MCPConnectionReconciler{
		CustomerCluster:        cfg.worker,
		Bao:                    baoClient,
		Client:                 mgr.GetClient(),
		Scheme:                 mgr.GetScheme(),
		OpenBaoSecretMountPath: cfg.openBaoSecretMountPath,
	}
	extAuthRuntimeReconciler := &mcpconn.ExtAuthRuntimeReconciler{
		APIReader:               mgr.GetAPIReader(),
		Destinations:            destinations,
		TraceBackend:            appTraceBackend,
		Bao:                     baoClient,
		Client:                  mgr.GetClient(),
		ControllerImage:         cfg.controllerImage,
		OpenBaoAddr:             cfg.openBaoAddr,
		OpenBaoSecretMountPath:  cfg.openBaoSecretMountPath,
		OpenBaoK8sAuthMountPath: cfg.openBaoK8sAuthMountPath,
		DelegationNamespace:     cfg.delegationNamespace,
		Resources:               resourcesConfig.TenantPods.ExtAuth,
		ProxyResources:          resourcesConfig.TenantPods.Proxy,
		Tiers:                   resourcesConfig.Tiers,
	}
	directClient, err := client.New(restCfg, client.Options{Scheme: mgr.GetScheme()})
	if err != nil {
		return fmt.Errorf("create direct controller client: %w", err)
	}
	tenantReconciler := &tenant.Reconciler{
		Client:                         mgr.GetClient(),
		CertClient:                     cmClient,
		Direct:                         directClient,
		Scheme:                         mgr.GetScheme(),
		SinjectorCASecretName:          cfg.sinjectorCASecretName,
		ClusterIssuerName:              cfg.tenantSinjectorClusterIssuerName,
		ManagerServiceAccountName:      cfg.managerServiceAccountName,
		ManagerServiceAccountNamespace: cfg.managerServiceAccountNamespace,
		GatewayServiceAccountName:      cfg.gatewayServiceAccountName,
		GatewayServiceAccountNamespace: cfg.gatewayServiceAccountNamespace,
		Tiers:                          resourcesConfig.Tiers,
	}
	workspaceReconciler := &workspacecontroller.Reconciler{
		Client:                         mgr.GetClient(),
		CustomerCluster:                cfg.worker,
		Direct:                         directClient,
		CertClient:                     cmClient,
		GatewayClient:                  gwClient,
		Scheme:                         mgr.GetScheme(),
		TokenPath:                      cfg.managerGatewayTokenPath,
		SinjectorCASecretName:          cfg.sinjectorCASecretName,
		ClusterIssuerName:              cfg.tenantSinjectorClusterIssuerName,
		GatewayServiceAccountName:      cfg.gatewayServiceAccountName,
		GatewayServiceAccountNamespace: cfg.gatewayServiceAccountNamespace,
		SkillsS3Target:                 skillsS3Target,
		RegistryPullSecret:             registryPullSecret,
	}
	secretReconciler := &secret.SecretReconciler{
		Bao:                    baoClient,
		Client:                 mgr.GetClient(),
		OpenBaoSecretMountPath: cfg.openBaoSecretMountPath,
		CustomerCluster:        cfg.worker,
	}
	skillReconciler := &skill.Reconciler{
		Client:      mgr.GetClient(),
		Reader:      mgr.GetAPIReader(),
		StoreConfig: skillStoreConfig,
	}
	controllers := []interface{ SetupWithManager(ctrl.Manager) error }{
		reconciler, guardrailConnectionReconciler, guardrailPolicyReconciler,
		inferenceProviderReconciler, inferencePoolReconciler, sandboxReconciler,
		workflowScheduleReconciler, workflowRunReconciler, stepRunReconciler, batchReconciler,
		mcpConnReconciler, extAuthRuntimeReconciler, tenantReconciler,
		workspaceReconciler, secretReconciler, skillReconciler,
	}
	if cfg.worker {
		controllers = append(controllers, &installation.Reconciler{Client: mgr.GetClient()})
	}
	for _, controller := range controllers {
		if err := controller.SetupWithManager(mgr); err != nil {
			return fmt.Errorf("register %T: %w", controller, err)
		}
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return fmt.Errorf("set up health check: %w", err)
	}
	if err := mgr.AddReadyzCheck("webhook", webhookServer.StartedChecker()); err != nil {
		return fmt.Errorf("set up ready check: %w", err)
	}

	setupLog.InfoContext(ctx, "Starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		return fmt.Errorf("run manager: %w", err)
	}

	return nil
}
