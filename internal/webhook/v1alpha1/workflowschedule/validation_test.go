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
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestCollectScheduleAfterWorkflowDeletion allows cleanup after the owner disappears.
func TestCollectScheduleAfterWorkflowDeletion(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	v := NewValidator(workflow.Definitions{
		Reader: fake.NewClientBuilder().WithScheme(scheme).Build(),
	})
	now := metav1.Now()
	old := &agentzv1alpha1.WorkflowSchedule{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:         "lab",
			Name:              "daily",
			DeletionTimestamp: &now,
			Finalizers:        []string{metav1.FinalizerDeleteDependents},
		},
		Spec: agentzv1alpha1.WorkflowScheduleSpec{
			AgentName:    "reports",
			WorkflowName: "digest",
			Schedule:     "0 9 * * *",
			TimeZone:     "UTC",
		},
	}
	next := old.DeepCopy()
	next.Finalizers = nil
	if _, err := v.ValidateUpdate(t.Context(), old, next); err != nil {
		t.Errorf("collect schedule: %v", err)
	}
	next.Spec.Schedule = "0 10 * * *"
	if _, err := v.ValidateUpdate(t.Context(), old, next); !apierrors.IsInvalid(err) {
		t.Errorf("schedule change without a workflow returned %v", err)
	}
}
