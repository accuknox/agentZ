package steps

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func WorkflowKey(parent metav1.Object) client.ObjectKey {
	return client.ObjectKey{Namespace: parent.GetNamespace(), Name: "workflow-" + string(parent.GetUID())}
}

func WorkflowOwner(parent *agentzv1alpha1.WorkflowRun) *agentzv1alpha1.StepRun {
	return &agentzv1alpha1.StepRun{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: parent.Namespace,
			Name:      WorkflowKey(parent).Name,
			Labels:    map[string]string{agentzv1alpha1.AgentLabel: parent.Spec.AgentName},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: agentzv1alpha1.SchemeGroupVersion.String(), Kind: "WorkflowRun", Name: parent.Name, UID: parent.UID, Controller: new(true),
			}},
		},
		Spec: agentzv1alpha1.StepRunSpec{AgentName: parent.Spec.AgentName, SessionID: parent.Status.SessionID, Environment: parent.Status.Environment},
	}
}

func ForWorkflow(ctx context.Context, reader client.Reader, parent *agentzv1alpha1.WorkflowRun) (*agentzv1alpha1.StepRun, error) {
	run := &agentzv1alpha1.StepRun{}
	if err := reader.Get(ctx, WorkflowKey(parent), run); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(run, parent) || run.Spec.AgentName != parent.Spec.AgentName || run.Spec.SessionID != parent.Status.SessionID || run.Spec.Environment != parent.Status.Environment || !run.DeletionTimestamp.IsZero() {
		return nil, fmt.Errorf("StepRun %s no longer belongs to WorkflowRun %s", run.Name, parent.Name)
	}
	return run, nil
}
