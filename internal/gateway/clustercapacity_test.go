package gateway

import (
	"slices"
	"strings"
	"testing"
	"time"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

const reportedCapacity = `{
  "observedAt": "2026-12-23T06:00:00Z",
  "agents": {"slots": {"limit": "5", "used": "5"}, "awake": "2"},
  "steps": {
    "running": "3", "queued": "4",
    "milliCpu": {"limit": "4000", "used": "4000"},
    "memoryBytes": {"limit": "8589934592", "used": "3221225472"},
    "subagents": {"limit": "3", "used": "1"},
    "scripts": {}
  },
  "addedByANewerWorker": true
}`

// TestClusterCapacity converts a worker's report and names its full limits.
func TestClusterCapacity(t *testing.T) {
	t.Parallel()

	capacity := clusterCapacity(gatewaydb.GatewayListClustersRow{Capacity: []byte(reportedCapacity)})
	if capacity == nil {
		t.Fatal("capacity was not decoded")
	}
	if want := time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC); !capacity.ObservedAt.Equal(want) {
		t.Fatalf("observed at %v, want %v", capacity.ObservedAt, want)
	}
	if capacity.Agents.Limit != 5 || capacity.Agents.Allocated != 5 || capacity.Agents.Awake != 2 {
		t.Fatalf("agents = %+v", capacity.Agents)
	}
	steps := capacity.Steps
	if steps.Running != 3 || steps.Queued != 4 {
		t.Fatalf("steps = %d running, %d queued", steps.Running, steps.Queued)
	}
	if want := (gatewayapi.ClusterUsage{Limit: 4, Used: 4}); steps.Cpu != want {
		t.Fatalf("cpu = %+v, want %+v", steps.Cpu, want)
	}
	if want := (gatewayapi.ClusterUsage{Limit: 8 << 30, Used: 3 << 30}); steps.Memory != want {
		t.Fatalf("memory = %+v, want %+v", steps.Memory, want)
	}
	// Script steps are turned off, which is not the same as full.
	want := []gatewayapi.ClusterExhaustedLimit{
		{
			Code:    gatewayapi.ClusterExhaustedAgents,
			Message: "All 5 agent slots are in use. Delete an agent or raise the agent limit in the cluster's Helm values.",
		},
		{
			Code:    gatewayapi.ClusterExhaustedStepCPU,
			Message: "Workflow steps are using all 4 CPU set aside for them. New steps wait until running ones finish.",
		},
	}
	if !slices.Equal(capacity.Exhausted, want) {
		t.Fatalf("exhausted = %+v, want %+v", capacity.Exhausted, want)
	}

	if unreported := clusterCapacity(gatewaydb.GatewayListClustersRow{}); unreported != nil {
		t.Fatalf("unreported capacity = %+v, want none", unreported)
	}
}

type availabilityCase struct {
	change  func(*gatewayapi.Cluster)
	state   gatewayapi.ClusterAvailabilityState
	code    gatewayapi.ClusterAvailabilityCode
	message string
}

// TestClusterAvailability keeps a full cluster apart from one nobody can use.
func TestClusterAvailability(t *testing.T) {
	t.Parallel()

	usable := func() gatewayapi.Cluster {
		capacity := &gatewayapi.ClusterCapacity{}
		capacity.Agents.Limit = 5
		return gatewayapi.Cluster{
			Joined:     true,
			Enrollment: &gatewayapi.ClusterEnrollment{State: gatewayapi.ClusterEnrollmentActive},
			Connection: gatewayapi.ClusterConnection{
				State:     gatewayapi.ClusterConnectionConnected,
				Readiness: gatewayapi.ClusterReadiness{State: gatewayapi.ClusterReady},
				Features: []gatewayapi.ClusterFeature{
					{Name: workspacesFeature, State: gatewayapi.ClusterFeatureAvailable},
				},
			},
			Capacity: capacity,
		}
	}
	const upgrade = "Upgrade the worker to 0.40 or later."
	cases := map[string]availabilityCase{
		"available": {change: func(*gatewayapi.Cluster) {}, state: gatewayapi.ClusterAvailable},
		"no capacity reported yet": {
			change: func(c *gatewayapi.Cluster) { c.Capacity = nil },
			state:  gatewayapi.ClusterAvailable,
		},
		"full": {
			change:  func(c *gatewayapi.Cluster) { c.Capacity.Agents.Allocated = 5 },
			state:   gatewayapi.ClusterFull,
			code:    gatewayapi.ClusterCauseAgents,
			message: "All 5 agent slots",
		},
		"full and offline": {
			change: func(c *gatewayapi.Cluster) {
				c.Capacity.Agents.Allocated = 5
				c.Connection.State = gatewayapi.ClusterConnectionDisconnected
			},
			state:   gatewayapi.ClusterUnavailable,
			code:    gatewayapi.ClusterCauseOffline,
			message: "offline",
		},
		"not joined": {
			change:  func(c *gatewayapi.Cluster) { *c = gatewayapi.Cluster{} },
			state:   gatewayapi.ClusterUnavailable,
			code:    gatewayapi.ClusterCauseNotJoined,
			message: "has not joined",
		},
		"disconnected by an administrator": {
			change:  func(c *gatewayapi.Cluster) { c.Enrollment.State = gatewayapi.ClusterEnrollmentDisconnected },
			state:   gatewayapi.ClusterUnavailable,
			code:    gatewayapi.ClusterCauseDisconnected,
			message: "can rejoin it",
		},
		"never connected": {
			change:  func(c *gatewayapi.Cluster) { c.Connection.State = gatewayapi.ClusterConnectionNeverConnected },
			state:   gatewayapi.ClusterUnavailable,
			code:    gatewayapi.ClusterCauseOffline,
			message: "offline",
		},
		"incompatible worker": {
			change: func(c *gatewayapi.Cluster) {
				c.Connection.State, c.Connection.Guidance = gatewayapi.ClusterConnectionIncompatible, new(upgrade)
			},
			state:   gatewayapi.ClusterUnavailable,
			code:    gatewayapi.ClusterCauseIncompatible,
			message: upgrade,
		},
		"workspaces unsupported": {
			change: func(c *gatewayapi.Cluster) {
				c.Connection.Features[0].State = gatewayapi.ClusterFeatureIncompatible
				c.Connection.Features[0].Guidance = new(upgrade)
			},
			state:   gatewayapi.ClusterUnavailable,
			code:    gatewayapi.ClusterCauseIncompatible,
			message: upgrade,
		},
		"no features reported": {
			change:  func(c *gatewayapi.Cluster) { c.Connection.Features = nil },
			state:   gatewayapi.ClusterUnavailable,
			code:    gatewayapi.ClusterCauseNotReady,
			message: "has not confirmed",
		},
		"workspaces unconfirmed": {
			change:  func(c *gatewayapi.Cluster) { c.Connection.Features[0].State = gatewayapi.ClusterFeatureUnknown },
			state:   gatewayapi.ClusterUnavailable,
			code:    gatewayapi.ClusterCauseNotReady,
			message: "has not confirmed",
		},
		"not ready": {
			change: func(c *gatewayapi.Cluster) {
				c.Connection.Readiness = gatewayapi.ClusterReadiness{
					State: gatewayapi.ClusterNotReady,
					Checks: []gatewayapi.ClusterCheck{
						{Name: "api", Ready: true}, {Name: "manager", Message: "Agents cannot start here."},
					},
				}
			},
			state:   gatewayapi.ClusterUnavailable,
			code:    gatewayapi.ClusterCauseNotReady,
			message: "Agents cannot start here.",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cluster := usable()
			tc.change(&cluster)
			got := placementAvailability(cluster)
			existing := clusterAvailability(cluster).State
			if name == "workspaces unsupported" && existing != gatewayapi.ClusterAvailable {
				t.Error("existing workspaces should still be available")
			}
			if got.State != tc.state {
				t.Fatalf("state = %s, want %s", got.State, tc.state)
			}
			if tc.state == gatewayapi.ClusterAvailable {
				if got.Code != nil || got.Message != nil {
					t.Fatalf("availability = %+v, want no cause", got)
				}
				return
			}
			if *got.Code != tc.code || !strings.Contains(*got.Message, tc.message) {
				t.Fatalf("cause = %s %q, want %s with %q", *got.Code, *got.Message, tc.code, tc.message)
			}
		})
	}
}
