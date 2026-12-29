package enrollment

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/google/uuid"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Connection tells the worker connector which gateway to trust and which
// cluster it runs in.
type Connection struct {
	GatewayAddress string      `json:"gateway_address"`
	GatewayID      spiffeid.ID `json:"gateway_id"`
	ClusterUID     uuid.UUID   `json:"cluster_uid"`
}

// ReadConnection reads the file that Join writes for the connector.
func ReadConnection(path string) (Connection, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Connection{}, fmt.Errorf("read connection: %w", err)
	}
	var connection Connection
	if err := json.Unmarshal(raw, &connection); err != nil {
		return Connection{}, fmt.Errorf("decode connection: %w", err)
	}
	return connection, nil
}

// JoinConfig locates the files a worker uses to join.
type JoinConfig struct {
	InvitationFile string
	// IdentityDir persists the SPIRE Agent's keys across restarts.
	IdentityDir string
	// OutputDir receives the SPIRE Agent and connector configuration.
	OutputDir string
	// SocketPath is where the SPIRE Agent serves the connector its identity.
	SocketPath string
}

type joinFile struct {
	name string
	data []byte
	mode os.FileMode
}

// Join claims the cluster for the invited installation, then configures the
// SPIRE Agent and connector. Repeating it with the same invitation keeps the
// identity that the agent already holds.
func Join(ctx context.Context, kube ctrlclient.Client, cfg JoinConfig) error {
	invitation, err := ReadInvitation(cfg.InvitationFile)
	if err != nil {
		return err
	}
	host, port, err := net.SplitHostPort(invitation.SPIREAddress)
	if err != nil {
		return fmt.Errorf("the invitation token has an invalid SPIRE address: %w", err)
	}
	if err := claimCluster(ctx, kube, invitation); err != nil {
		return err
	}
	// Kubernetes never recreates kube-system, so its UID identifies the cluster.
	var system corev1.Namespace
	err = kube.Get(ctx, ctrlclient.ObjectKey{Name: metav1.NamespaceSystem}, &system)
	if err != nil {
		return fmt.Errorf("identify cluster: %w", err)
	}
	clusterUID, err := uuid.Parse(string(system.UID))
	if err != nil {
		return fmt.Errorf("identify cluster: %w", err)
	}

	connection, err := json.Marshal(Connection{
		GatewayAddress: invitation.GatewayAddress,
		GatewayID:      GatewayID(invitation.TrustDomain),
		ClusterUID:     clusterUID,
	})
	if err != nil {
		return fmt.Errorf("encode connection: %w", err)
	}
	// SPIRE ignores a new token while it holds a certificate, so each
	// enrollment keeps its identity in its own directory.
	identity := filepath.Join(cfg.IdentityDir, invitation.EnrollmentID.String())
	if err := os.MkdirAll(identity, 0o700); err != nil {
		return fmt.Errorf("create identity directory: %w", err)
	}
	var agent strings.Builder
	err = agentConfig.Execute(&agent, map[string]string{
		"TrustDomain": invitation.TrustDomain.Name(),
		"Host":        host,
		"Port":        port,
		"Identity":    identity,
		"Socket":      cfg.SocketPath,
		"Bundle":      filepath.Join(cfg.OutputDir, "bundle.pem"),
		"Token":       filepath.Join(cfg.OutputDir, "join-token"),
	})
	if err != nil {
		return fmt.Errorf("render SPIRE agent configuration: %w", err)
	}
	files := []joinFile{
		{"join-token", []byte(invitation.JoinToken), 0o600},
		{"bundle.pem", []byte(invitation.TrustBundle), 0o600},
		{"agent.conf", []byte(agent.String()), 0o600},
		// The connector runs as another user.
		{"connection.json", connection, 0o644},
	}
	for _, file := range files {
		err := os.WriteFile(filepath.Join(cfg.OutputDir, file.name), file.data, file.mode)
		if err != nil {
			return fmt.Errorf("write %s: %w", file.name, err)
		}
	}
	return nil
}

func claimCluster(ctx context.Context, kube ctrlclient.Client, invitation Invitation) error {
	var installation agentzv1alpha1.Installation
	err := kube.Get(ctx, ctrlclient.ObjectKey{Name: agentzv1alpha1.InstallationName}, &installation)
	if err != nil {
		return fmt.Errorf("read installation record: %w", err)
	}
	want := agentzv1alpha1.InstallationIdentity{
		OrganizationID: invitation.OrganizationID,
		InstallationID: invitation.InstallationID.String(),
	}
	if installation.Spec.Identity == nil {
		// The API server rejects this patch if another claim lands first.
		before := installation.DeepCopy()
		installation.Spec.Identity = &want
		patch := ctrlclient.MergeFromWithOptions(before, ctrlclient.MergeFromWithOptimisticLock{})
		if err := kube.Patch(ctx, &installation, patch); err != nil {
			return fmt.Errorf("record installation: %w", err)
		}
		return nil
	}
	if *installation.Spec.Identity != want {
		return fmt.Errorf("this cluster already belongs to AgentZ installation %s. "+
			"Use an invitation token from that installation, or a different cluster", installation.Spec.Identity.InstallationID)
	}
	return nil
}

var agentConfig = template.Must(template.New("agent.conf").Parse(`agent {
  trust_domain = {{printf "%q" .TrustDomain}}
  server_address = {{printf "%q" .Host}}
  server_port = {{.Port}}
  trust_bundle_path = {{printf "%q" .Bundle}}
  join_token_file = {{printf "%q" .Token}}
  data_dir = {{printf "%q" .Identity}}
  socket_path = {{printf "%q" .Socket}}
  # Renew early enough that an outage of two days needs no new invitation.
  availability_target = "48h"
}
plugins {
  NodeAttestor "join_token" { plugin_data {} }
  KeyManager "disk" { plugin_data { directory = {{printf "%q" .Identity}} } }
  WorkloadAttestor "unix" { plugin_data {} }
}
`))
