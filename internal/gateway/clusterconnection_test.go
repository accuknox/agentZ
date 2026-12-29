package gateway

import (
	"context"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/encoding/protojson"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
)

type listeningClusters struct {
	testClusters
	ready chan struct{}
}

func (c listeningClusters) Serve(ctx context.Context, _ link.Identity, workers, replicas net.Listener) error {
	defer workers.Close()
	defer replicas.Close()
	close(c.ready)
	<-ctx.Done()
	return nil
}

func TestClusterListenerRecoversAfterPortConflict(t *testing.T) {
	for _, busy := range []string{"workers", "replicas"} {
		t.Run(busy, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const local = "127.0.0.1:0"
				previous, err := net.Listen("tcp", local)
				if err != nil {
					t.Fatal(err)
				}
				cfg := Config{ClusterAddr: previous.Addr().String(), ClusterRelayAddr: local}
				if busy == "replicas" {
					cfg.ClusterAddr, cfg.ClusterRelayAddr = local, previous.Addr().String()
				}
				ready := make(chan struct{})
				svc := Service{cfg: cfg, clusters: listeningClusters{ready: ready}}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				go svc.serveClusters(ctx, nil)
				time.Sleep(2 * time.Second)
				if err := previous.Close(); err != nil {
					t.Fatal(err)
				}
				select {
				case <-ready:
				case <-time.After(5 * time.Second):
					t.Fatal("listeners never recovered")
				}
			})
		})
	}
}

// TestMixedVersionsKeepCompatibleFeatures reads the status of an older worker
// whose update is waiting.
func TestMixedVersionsKeepCompatibleFeatures(t *testing.T) {
	t.Parallel()
	const notice = "The update to 1.1.0 is waiting for all agents to sleep. Awake now: 1"
	status := &runtimepb.Status{
		Checks:       []*runtimepb.Check{{Name: "manager", Ready: true}},
		UpdateNotice: notice,
	}
	for name, contract := range runtimepb.Contracts() {
		if name == "Delegations" {
			continue
		}
		if name == "Workflows" {
			contract--
		}
		status.Features = append(status.Features, &runtimepb.Feature{Name: name, Contract: contract})
	}
	stored, err := protojson.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	connection := clusterConnection(gatewaydb.GatewayListClustersRow{
		Connected:     true,
		Reported:      true,
		LastContactAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		WorkerVersion: pgtype.Text{String: "1.0.0", Valid: true},
		ProtocolMin:   pgtype.Int8{Int64: link.ProtocolMin, Valid: true},
		ProtocolMax:   pgtype.Int8{Int64: link.ProtocolMax, Valid: true},
		Status:        stored,
	})
	if connection.UpdateNotice == nil || *connection.UpdateNotice != notice {
		t.Errorf("update notice = %v", connection.UpdateNotice)
	}
	for _, feature := range connection.Features {
		want := gatewayapi.ClusterFeatureAvailable
		if feature.Name == "Workflows" || feature.Name == "Delegations" {
			want = gatewayapi.ClusterFeatureIncompatible
		}
		const missing = "This cluster doesn’t offer external model and MCP access. Ask the cluster’s administrator to check its settings and version."
		guided := feature.Guidance != nil
		if feature.Name == "Delegations" && guided && *feature.Guidance != missing {
			t.Errorf("missing optional capability reported as a version mismatch: %s", *feature.Guidance)
		}
		if feature.State != want || guided != (want == gatewayapi.ClusterFeatureIncompatible) {
			t.Errorf("%s is %s with guidance %v, want %s", feature.Name, feature.State, feature.Guidance, want)
		}
	}
	available := clusterAvailability(gatewayapi.Cluster{
		Joined:     true,
		Enrollment: &gatewayapi.ClusterEnrollment{State: gatewayapi.ClusterEnrollmentActive},
		Connection: connection,
	})
	if available.State != gatewayapi.ClusterAvailable {
		t.Errorf("a waiting update made the cluster %s: %v", available.State, available.Message)
	}
}
