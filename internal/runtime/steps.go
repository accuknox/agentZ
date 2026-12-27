package runtime

import (
	"context"
	"log/slog"
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	visibility "sigs.k8s.io/kueue/apis/visibility/v1beta2"
	visibilityclient "sigs.k8s.io/kueue/client-go/clientset/versioned/typed/visibility/v1beta2"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// RunSteps reads one run's attempts, including queue positions for gated pods.
func RunSteps(ctx context.Context, reader ctrlclient.Reader, queues visibilityclient.VisibilityV1beta2Interface, run *agentzv1alpha1.StepRun, detail bool) (gatewayapi.GetStepsResponse, error) {
	if run == nil {
		return steps.Status(nil, nil, nil)
	}
	batches, pods, err := steps.List(ctx, reader, run)
	if err != nil {
		return gatewayapi.GetStepsResponse{}, err
	}
	gated := slices.ContainsFunc(pods, func(pod corev1.Pod) bool { return len(pod.Spec.SchedulingGates) > 0 })
	var positions []visibility.PendingWorkload
	if gated {
		queue := queues.LocalQueues(run.Namespace)
		pending, err := queue.GetPendingWorkloadsSummary(ctx, run.Spec.AgentName, metav1.GetOptions{})
		if err != nil {
			slog.WarnContext(ctx, "read Kueue queue positions", "namespace", run.Namespace, "queue", run.Spec.AgentName, "error", err)
			pending = &visibility.PendingWorkloadsSummary{}
		}
		positions = pending.Items
	}
	if detail {
		return steps.Details(batches, pods, positions, run.Spec.Environment.Image)
	}
	return steps.Status(batches, pods, positions)
}

// ActiveChatIndex indexes active conversation runs and pending handoffs.
const ActiveChatIndex = "ActiveStepChats"

// ActiveStepChats returns the lookup keys for the local step delivery loop.
func ActiveStepChats(obj ctrlclient.Object) []string {
	run := obj.(*agentzv1alpha1.StepRun)
	owner := metav1.GetControllerOf(run)
	chatStep := owner != nil && owner.Kind == "Agent"
	if !chatStep || !run.DeletionTimestamp.IsZero() {
		return nil
	}
	var keys []string
	if run.Status.Active {
		keys = []string{"*", run.Spec.AgentName + "/" + run.Spec.SessionID}
	}
	for _, claim := range run.Status.Receipts {
		if claim.State == "Pending" || claim.State == "Sending" {
			return append(keys, "pending")
		}
	}
	return keys
}
