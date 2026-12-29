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

package workflowschedule

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Validator validates WorkflowSchedule resources.
//
// +kubebuilder:object:generate=false
type Validator struct{ definitions workflow.Definitions }

var _ admission.Validator[*agentzv1alpha1.WorkflowSchedule] = &Validator{}

// NewValidator builds a WorkflowSchedule validator.
func NewValidator(definitions workflow.Definitions) *Validator {
	return &Validator{definitions: definitions}
}

// +kubebuilder:webhook:path=/validate-agentz-accuknox-com-v1alpha1-workflowschedule,mutating=false,failurePolicy=fail,sideEffects=None,groups=agentz.accuknox.com,resources=workflowschedules,verbs=create;update,versions=v1alpha1,name=vworkflowschedule-v1alpha1.kb.io,admissionReviewVersions=v1

// ValidateCreate validates WorkflowSchedule creation.
func (v *Validator) ValidateCreate(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule) (admission.Warnings, error) {
	return nil, v.validateSchedule(ctx, schedule)
}

// ValidateUpdate validates WorkflowSchedule updates.
func (v *Validator) ValidateUpdate(ctx context.Context, oldSchedule, newSchedule *agentzv1alpha1.WorkflowSchedule) (admission.Warnings, error) {
	// Foreground deletion can finalize a schedule after its workflow is gone.
	deleting := !newSchedule.DeletionTimestamp.IsZero()
	if deleting && apiequality.Semantic.DeepEqual(oldSchedule.Spec, newSchedule.Spec) {
		return nil, nil
	}
	return nil, v.validateSchedule(ctx, newSchedule)
}

// ValidateDelete validates WorkflowSchedule deletion.
func (v *Validator) ValidateDelete(_ context.Context, _ *agentzv1alpha1.WorkflowSchedule) (admission.Warnings, error) {
	return nil, nil
}

func (v *Validator) validateSchedule(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule) error {
	var fields field.ErrorList
	gk := schedule.GroupVersionKind().GroupKind()
	specPath := field.NewPath("spec")
	if schedule.Spec.RunAt == nil {
		if err := workflow.ValidateCronSchedule(schedule.Spec.Schedule); err != nil {
			fields = append(fields, field.Invalid(specPath.Child("schedule"), schedule.Spec.Schedule, err.Error()))
		}
	}
	if err := workflow.ValidateTimeZone(schedule.Spec.TimeZone); err != nil {
		fields = append(fields, field.Invalid(specPath.Child("timeZone"), schedule.Spec.TimeZone, err.Error()))
	}
	if len(fields) > 0 {
		return apierrors.NewInvalid(gk, schedule.Name, fields)
	}
	inputsPath := specPath.Child("inputs")
	key := workflow.Revision{
		Namespace: schedule.Namespace,
		Agent:     schedule.Spec.AgentName,
		Workflow:  schedule.Spec.WorkflowName,
	}
	if owner := metav1.GetControllerOf(schedule); owner != nil && owner.Kind == "Workflow" {
		key.UID = string(owner.UID)
	}
	definition, err := v.definitions.Load(ctx, key, gk, schedule.Name, inputsPath)
	if err != nil {
		return err
	}
	return workflow.ValidateWorkflowInputs(definition.Workflow, gk, schedule.Name, schedule.Spec.Inputs.Raw, inputsPath)
}
