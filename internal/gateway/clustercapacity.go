package gateway

import (
	"log/slog"
	"slices"
	"strconv"

	"google.golang.org/protobuf/encoding/protojson"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
)

// clusterCapacity returns the capacity the worker last confirmed, or nil when
// it has never reported any.
func clusterCapacity(row gatewaydb.GatewayListClustersRow) *gatewayapi.ClusterCapacity {
	if row.Capacity == nil {
		return nil
	}
	var report runtimepb.Capacity
	// A newer worker can report fields this gateway does not know.
	err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(row.Capacity, &report)
	if err != nil {
		slog.Error("decode cluster capacity", slog.String("installation", row.ID.String()), slog.Any("err", err))
		return nil
	}
	agents, steps := report.GetAgents(), report.GetSteps()
	view := &gatewayapi.ClusterCapacity{ObservedAt: report.GetObservedAt().AsTime()}
	view.Agents.Limit = int(agents.GetSlots().GetLimit())
	view.Agents.Allocated = int(agents.GetSlots().GetUsed())
	view.Agents.Awake = int(agents.GetAwake())
	view.Steps.Running = int(steps.GetRunning())
	view.Steps.Queued = int(steps.GetQueued())
	usage := func(u *runtimepb.Usage, unit float64) gatewayapi.ClusterUsage {
		return gatewayapi.ClusterUsage{
			Limit: float64(u.GetLimit()) / unit,
			Used:  float64(u.GetUsed()) / unit,
		}
	}
	view.Steps.Cpu = usage(steps.GetMilliCpu(), 1000)
	view.Steps.Memory = usage(steps.GetMemoryBytes(), 1)
	view.Steps.Subagents = usage(steps.GetSubagents(), 1)
	view.Steps.Scripts = usage(steps.GetScripts(), 1)

	view.Exhausted = []gatewayapi.ClusterExhaustedLimit{}
	exhausted := func(code gatewayapi.ClusterExhaustedLimitCode, usage gatewayapi.ClusterUsage, message string) {
		// A limit of zero turns that kind of step off.
		if usage.Limit > 0 && usage.Used >= usage.Limit {
			view.Exhausted = append(view.Exhausted, gatewayapi.ClusterExhaustedLimit{Code: code, Message: message})
		}
	}
	const wait = " New steps wait until running ones finish."
	number := func(value float64) string { return strconv.FormatFloat(value, 'f', -1, 64) }
	exhausted(gatewayapi.ClusterExhaustedAgents, usage(agents.GetSlots(), 1), runtime.AgentsFull(view.Agents.Limit))
	exhausted(gatewayapi.ClusterExhaustedStepCPU, view.Steps.Cpu,
		"Workflow steps are using all "+number(view.Steps.Cpu.Limit)+" CPU set aside for them."+wait)
	exhausted(gatewayapi.ClusterExhaustedStepMemory, view.Steps.Memory,
		"Workflow steps are using all "+number(view.Steps.Memory.Limit/(1<<30))+" GiB of memory set aside for them."+wait)
	exhausted(gatewayapi.ClusterExhaustedSubagentSteps, view.Steps.Subagents,
		"The limit of "+number(view.Steps.Subagents.Limit)+" running sub-agent steps is reached."+wait)
	exhausted(gatewayapi.ClusterExhaustedScriptSteps, view.Steps.Scripts,
		"The limit of "+number(view.Steps.Scripts.Limit)+" running script steps is reached."+wait)
	return view
}

const unconfirmed = "This cluster has not confirmed that it is ready yet. Try again shortly."

func unavailable(code gatewayapi.ClusterAvailabilityCode, message string) gatewayapi.ClusterAvailability {
	return gatewayapi.ClusterAvailability{
		State:   gatewayapi.ClusterUnavailable,
		Code:    &code,
		Message: &message,
	}
}

// Only placing a new workspace needs the Workspaces service.
func placementAvailability(cluster gatewayapi.Cluster) gatewayapi.ClusterAvailability {
	availability := clusterAvailability(cluster)
	if availability.State == gatewayapi.ClusterUnavailable {
		return availability
	}
	connection := cluster.Connection
	workspaces := slices.IndexFunc(connection.Features, func(feature gatewayapi.ClusterFeature) bool {
		return feature.Name == workspacesFeature
	})
	switch {
	case workspaces < 0 || connection.Features[workspaces].State == gatewayapi.ClusterFeatureUnknown:
		return unavailable(gatewayapi.ClusterCauseNotReady, unconfirmed)
	case connection.Features[workspaces].State == gatewayapi.ClusterFeatureIncompatible:
		return unavailable(gatewayapi.ClusterCauseIncompatible, incompatibleMessage(connection.Features[workspaces].Guidance))
	}
	return availability
}

func clusterAvailability(cluster gatewayapi.Cluster) gatewayapi.ClusterAvailability {
	enrollment, connection := cluster.Enrollment, cluster.Connection
	if removal := cluster.Removal; removal != nil {
		message := "This cluster is being deleted."
		switch removal.State {
		case gatewayapi.ClusterRemovalDeleted:
			message = "This cluster was deleted."
		case gatewayapi.ClusterRemovalAbandoned:
			message = "This cluster was abandoned. Data and work may remain on it."
		}
		return unavailable(gatewayapi.ClusterCauseRemoved, message)
	}
	switch {
	case !cluster.Joined:
		return unavailable(
			gatewayapi.ClusterCauseNotJoined,
			"The worker has not joined yet. An organization superadmin can finish its setup in Clusters.",
		)
	case enrollment == nil || enrollment.State != gatewayapi.ClusterEnrollmentActive:
		return unavailable(gatewayapi.ClusterCauseDisconnected,
			"This cluster was disconnected. An organization superadmin can rejoin it in Clusters.")
	case connection.State == gatewayapi.ClusterConnectionIncompatible:
		return unavailable(gatewayapi.ClusterCauseIncompatible, incompatibleMessage(connection.Guidance))
	case connection.State != gatewayapi.ClusterConnectionConnected:
		return unavailable(gatewayapi.ClusterCauseOffline,
			"This cluster is offline. Ask its administrator to check that the worker is running and can reach the control plane.")
	case connection.Readiness.State != gatewayapi.ClusterReady:
		message := unconfirmed
		for _, check := range connection.Readiness.Checks {
			if !check.Ready {
				message = "This cluster is not ready. " + check.Message
				break
			}
		}
		return unavailable(gatewayapi.ClusterCauseNotReady, message)
	}
	capacity := cluster.Capacity
	if capacity != nil && capacity.Agents.Allocated >= capacity.Agents.Limit {
		return gatewayapi.ClusterAvailability{
			State:   gatewayapi.ClusterFull,
			Code:    new(gatewayapi.ClusterCauseAgents),
			Message: new(runtime.AgentsFull(capacity.Agents.Limit)),
		}
	}
	return gatewayapi.ClusterAvailability{State: gatewayapi.ClusterAvailable}
}

// workspacesFeature is the runtime service that creates workspaces.
const workspacesFeature = "Workspaces"

func incompatibleMessage(guidance *string) string {
	if guidance != nil {
		return *guidance
	}
	return "This worker version does not support this operation. Ask the cluster's administrator to upgrade it."
}
