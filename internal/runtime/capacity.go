package runtime

import (
	"context"
	"fmt"
	"log/slog"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"

	"google.golang.org/protobuf/types/known/timestamppb"
	"sigs.k8s.io/controller-runtime/pkg/client"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// readCapacity reports the limits in effect and what is taken out of them.
func readCapacity(ctx context.Context, c client.Reader) (*runtimepb.Capacity, error) {
	observedAt := timestamppb.Now()
	var installation agentzv1alpha1.Installation
	err := c.Get(ctx, client.ObjectKey{Name: agentzv1alpha1.InstallationName}, &installation)
	if err != nil {
		return nil, fmt.Errorf("get Installation: %w", err)
	}
	if installation.Spec.Identity == nil {
		return nil, fmt.Errorf("the cluster has not joined AgentZ yet")
	}
	name := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, installation.Spec.Identity.OrganizationID)
	var tenant agentzv1alpha1.Tenant
	if err := c.Get(ctx, client.ObjectKey{Name: name}, &tenant); err != nil {
		return nil, fmt.Errorf("get Tenant: %w", err)
	}
	// The Tenant holds the tier in effect. It can lag the Installation.
	tier := tenant.Spec.TierSpec
	if tier == nil {
		return nil, fmt.Errorf("the Tenant %s has no custom tier", name)
	}
	agents, err := scope.TenantAgents(ctx, c, name)
	if err != nil {
		return nil, err
	}
	var queue kueue.ClusterQueue
	if err := c.Get(ctx, client.ObjectKey{Name: name}, &queue); err != nil {
		return nil, fmt.Errorf("get ClusterQueue: %w", err)
	}

	var awake int64
	for i := range agents {
		if configuration.Staged(&agents[i]) {
			continue
		}
		ready := apimeta.FindStatusCondition(agents[i].Status.Conditions, agentzv1alpha1.ConditionTypeReady.String())
		if ready == nil || ready.Reason != agentzv1alpha1.ReasonAsleep {
			awake++
		}
	}
	quota := tier.Steps.Quota
	pods := func(kind agentzv1alpha1.StepKind) int64 {
		used := reserved(&queue, agentzv1alpha1.StepFlavorPrefix+string(kind), corev1.ResourcePods)
		return used.Value()
	}
	cpu := reserved(&queue, agentzv1alpha1.StepComputeFlavor, corev1.ResourceCPU)
	memory := reserved(&queue, agentzv1alpha1.StepComputeFlavor, corev1.ResourceMemory)
	return &runtimepb.Capacity{
		ObservedAt: observedAt,
		Agents: &runtimepb.Agents{
			Slots: &runtimepb.Usage{Limit: int64(tier.Agents.Count), Used: int64(len(agents))},
			Awake: awake,
		},
		Steps: &runtimepb.Steps{
			Running:     int64(queue.Status.AdmittedWorkloads),
			Queued:      int64(queue.Status.PendingWorkloads),
			MilliCpu:    &runtimepb.Usage{Limit: quota.Resources.CPU.MilliValue(), Used: cpu.MilliValue()},
			MemoryBytes: &runtimepb.Usage{Limit: quota.Resources.Memory.Value(), Used: memory.Value()},
			Subagents: &runtimepb.Usage{
				Limit: int64(quota.SubAgentSessions),
				Used:  pods(agentzv1alpha1.StepKindSubagent),
			},
			Scripts: &runtimepb.Usage{
				Limit: int64(quota.ScriptPods),
				Used:  pods(agentzv1alpha1.StepKindScript),
			},
		},
	}, nil
}

// organization reports whether this cluster is set up for its organization.
func (r *readiness) organization(ctx context.Context) *runtimepb.Check {
	check := &runtimepb.Check{
		Name:    "organization",
		Message: "Cluster setup is still in progress. Try again shortly.",
	}
	var installation agentzv1alpha1.Installation
	err := r.cfg.Client.Get(ctx, client.ObjectKey{Name: agentzv1alpha1.InstallationName}, &installation)
	if err != nil {
		slog.WarnContext(ctx, "check Installation", slog.Any("err", err))
		return check
	}
	applied := apimeta.FindStatusCondition(installation.Status.Conditions, agentzv1alpha1.InstallationConditionTierApplied)
	if applied != nil && applied.Reason == agentzv1alpha1.InstallationReasonRejected {
		check.Message = "The resource limits set for this cluster are not valid. Ask its administrator to correct them in the cluster's Helm values."
	}
	if installation.Spec.Identity == nil {
		return check
	}
	var tenant agentzv1alpha1.Tenant
	name := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, installation.Spec.Identity.OrganizationID)
	if err := r.cfg.Client.Get(ctx, client.ObjectKey{Name: name}, &tenant); err != nil {
		slog.WarnContext(ctx, "check Tenant", slog.Any("err", err))
		return check
	}
	// A Tenant keeps its earlier limits when new ones are rejected.
	ready := apimeta.IsStatusConditionTrue(tenant.Status.Conditions, agentzv1alpha1.TenantConditionReady)
	if ready {
		check.Ready, check.Message = true, ""
	}
	return check
}

func reserved(queue *kueue.ClusterQueue, flavor string, name corev1.ResourceName) resource.Quantity {
	for _, usage := range queue.Status.FlavorsReservation {
		if string(usage.Name) != flavor {
			continue
		}
		for _, used := range usage.Resources {
			if used.Name == name {
				return used.Total
			}
		}
	}
	return resource.Quantity{}
}
