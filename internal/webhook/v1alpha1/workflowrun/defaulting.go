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

package workflowrun

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	admissionv1 "k8s.io/api/admission/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Defaulter applies defaults to WorkflowRun resources.
//
// +kubebuilder:object:generate=false
type Defaulter struct{ definitions workflow.Definitions }

var _ admission.Defaulter[*agentzv1alpha1.WorkflowRun] = &Defaulter{}

// NewDefaulter builds a WorkflowRun defaulter.
func NewDefaulter(definitions workflow.Definitions) *Defaulter {
	return &Defaulter{definitions: definitions}
}

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflows,verbs=get;list;watch
// +kubebuilder:webhook:path=/mutate-agentz-accuknox-com-v1alpha1-workflowrun,mutating=true,failurePolicy=fail,sideEffects=None,groups=agentz.accuknox.com,resources=workflowruns,verbs=create;update,versions=v1alpha1,name=mworkflowrun-v1alpha1.kb.io,admissionReviewVersions=v1

// Default applies defaults to a WorkflowRun resource and, on create, freezes
// the saved workflow it executes.
func (d *Defaulter) Default(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	request, err := admission.RequestFromContext(ctx)
	if err != nil {
		return err
	}
	if request.Operation != admissionv1.Create {
		return nil
	}
	key := workflow.RunRevision(run)
	if owner := metav1.GetControllerOf(run); owner != nil && owner.Kind == "Workflow" {
		key.UID = string(owner.UID)
	}
	if run.Labels[agentzv1alpha1.WorkflowRunLabelEvaluation] == "" {
		key.ID = ""
	}
	gk := run.GroupVersionKind().GroupKind()
	definition, err := d.definitions.Load(ctx, key, gk, run.Name, field.NewPath("spec", "workflowName"))
	if err != nil {
		return err
	}
	err = workflow.ValidateWorkflowInputs(definition.Workflow, gk, run.Name, run.Spec.Inputs.Raw, field.NewPath("spec", "inputs"))
	if err != nil {
		return err
	}
	run.Spec.Revision = definition.Key.ID
	run.Spec.WorkflowUID = definition.Key.UID
	run.Spec.NodeNames = make([]string, len(definition.Nodes))
	for i, node := range definition.Nodes {
		run.Spec.NodeNames[i] = node.Name
	}
	if run.Spec.Delivery != nil {
		controllerutil.AddFinalizer(run, agentzv1alpha1.WorkflowRunSessionFinalizer)
	}
	if run.Spec.ScheduleRef != nil {
		run.Spec.WorkKey = workflow.WorkKey(definition.Workflow, run.Spec.Inputs.Raw)
		if run.Annotations[agentzv1alpha1.WorkflowRunAnnotationBaselineKey] != run.Spec.WorkKey {
			run.Spec.Baseline = ""
		}
	}
	return nil
}
