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
	"encoding/json"

	admissionv1 "k8s.io/api/admission/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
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

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflowdefinitions,verbs=get;list;watch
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
	if len(run.Spec.Definition.Raw) == 0 {
		if err := d.freeze(ctx, run); err != nil {
			return err
		}
	}
	// Runs that end before they execute still owe their conversation a result.
	if run.Spec.Delivery != nil {
		controllerutil.AddFinalizer(run, agentzv1alpha1.WorkflowRunSessionFinalizer)
	}
	// A changed prompt or inputs makes the previous observation no baseline.
	key := run.Annotations[agentzv1alpha1.WorkflowRunAnnotationBaselineKey]
	if key != "" && key != workflow.WorkKey(run.Spec.Definition.Raw, run.Spec.Inputs.Raw) {
		run.Spec.Baseline = ""
	}
	return nil
}

func (d *Defaulter) freeze(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	definition, err := d.definitions.Load(
		ctx, run.Namespace,
		run.GroupVersionKind().GroupKind(), run.Name,
		run.Spec.AgentName, run.Spec.WorkflowName,
		field.NewPath("spec", "workflowName"),
	)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(definition.Workflow)
	if err != nil {
		return err
	}
	run.Spec.Definition = apiextensionsv1.JSON{Raw: raw}
	run.Spec.Revision = definition.Revision
	return nil
}
