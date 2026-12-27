package workflow

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// BelongsTo reports whether run was created for this incarnation of agent. A
// run reaches its Agent through the schedule and published workflow that own
// it, each by UID, so a replacement Agent with the same name never matches.
func BelongsTo(ctx context.Context, reader client.Reader, run *agentzv1alpha1.WorkflowRun, agent *agentzv1alpha1.Agent) (bool, error) {
	if run.Namespace != agent.Namespace || run.Spec.AgentName != agent.Name || agent.UID == "" {
		return false, nil
	}
	var current client.Object = run
	for range 3 {
		owner := metav1.GetControllerOf(current)
		if owner == nil {
			return false, nil
		}
		switch owner.Kind {
		case "Agent":
			return owner.UID == agent.UID, nil
		case "WorkflowSchedule":
			current = &agentzv1alpha1.WorkflowSchedule{}
		case "WorkflowDefinition":
			current = &agentzv1alpha1.WorkflowDefinition{}
		default:
			return false, nil
		}
		err := reader.Get(ctx, client.ObjectKey{Namespace: run.Namespace, Name: owner.Name}, current)
		if client.IgnoreNotFound(err) != nil {
			return false, fmt.Errorf("get %s %q: %w", owner.Kind, owner.Name, err)
		}
		if err != nil || current.GetUID() != owner.UID {
			return false, nil
		}
	}
	return false, nil
}
