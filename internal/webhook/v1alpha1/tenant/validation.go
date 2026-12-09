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

package v1alpha1

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/accuknox/agentz/internal/resources"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// +kubebuilder:webhook:path=/validate-agentz-accuknox-com-v1alpha1-tenant,mutating=false,failurePolicy=fail,sideEffects=None,groups=agentz.accuknox.com,resources=tenants,verbs=create;update;delete,versions=v1alpha1,name=vtenant-v1alpha1.kb.io,admissionReviewVersions=v1

// Validator validates Tenant resources.
type Validator struct {
	pods resources.TenantPods
}

type dashboardQuotaCount struct {
	path  *field.Path
	value int64
}

type dashboardQuotaQuantity struct {
	path     *field.Path
	quantity resource.Quantity
}

type dashboardQuotaDecrease struct {
	path      *field.Path
	decreased bool
}

var _ admission.Validator[*agentzv1alpha1.Tenant] = &Validator{}

var tenantGroupKind = schema.GroupKind{Group: agentzv1alpha1.SchemeGroupVersion.Group, Kind: "Tenant"}

// ValidateCreate validates Tenant creation.
func (v *Validator) ValidateCreate(_ context.Context, obj *agentzv1alpha1.Tenant) (admission.Warnings, error) {
	return nil, validateTenant(nil, obj, v.pods)
}

// ValidateUpdate validates Tenant updates.
func (v *Validator) ValidateUpdate(_ context.Context, oldObj, newObj *agentzv1alpha1.Tenant) (admission.Warnings, error) {
	return nil, validateTenant(oldObj, newObj, v.pods)
}

// ValidateDelete validates Tenant deletion.
func (v *Validator) ValidateDelete(_ context.Context, _ *agentzv1alpha1.Tenant) (admission.Warnings, error) {
	return nil, nil
}

func validateTenant(oldObj, newObj *agentzv1alpha1.Tenant, pods resources.TenantPods) error {
	issues := field.ErrorList{}
	if oldObj == nil {
		expectedName := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, newObj.Spec.OrganizationID)
		if newObj.Name != expectedName {
			issues = append(
				issues,
				field.Invalid(field.NewPath("metadata").Child("name"), newObj.Name, fmt.Sprintf("must equal %q", expectedName)),
			)
		}
	}

	if oldObj != nil && oldObj.Spec.OrganizationID != newObj.Spec.OrganizationID {
		issues = append(issues, field.Forbidden(field.NewPath("spec").Child("organizationID"), "is immutable"))
	}
	issues = append(issues, validateTier(newObj.Spec, pods)...)
	issues = append(issues, validateDashboardQuota(oldObj, newObj)...)
	if quota := newObj.Spec.StepQuota; quota != nil {
		path := field.NewPath("spec", "stepQuota", "resources")
		if quota.Resources.CPU.Sign() < 0 {
			value := quota.Resources.CPU.String()
			issues = append(issues, field.Invalid(path.Child("cpu"), value, "must not be negative"))
		}
		if quota.Resources.Memory.Sign() < 0 {
			value := quota.Resources.Memory.String()
			issues = append(issues, field.Invalid(path.Child("memory"), value, "must not be negative"))
		}
	}

	if len(issues) == 0 {
		return nil
	}
	return apierrors.NewInvalid(tenantGroupKind, newObj.Name, issues)
}

func validateDashboardQuota(oldObj, newObj *agentzv1alpha1.Tenant) field.ErrorList {
	path := field.NewPath("spec").Child("dashboardQuota")
	if newObj.Spec.DashboardQuota == nil {
		if oldObj != nil && oldObj.Spec.DashboardQuota != nil {
			return field.ErrorList{field.Forbidden(path, "cannot be removed")}
		}
		return nil
	}

	quota := newObj.Spec.DashboardQuota
	publishPath, queryPath := path.Child("publish"), path.Child("query")
	issues := field.ErrorList{}
	positiveCounts := []dashboardQuotaCount{
		{path: path.Child("dashboardsPerAgent"), value: int64(quota.DashboardsPerAgent)},
		{
			path:  path.Child("widgetsPerDashboard"),
			value: int64(quota.WidgetsPerDashboard),
		},
		{
			path:  publishPath.Child("recordsPerRequest"),
			value: int64(quota.Publish.RecordsPerRequest),
		},
		{
			path:  publishPath.Child("requestsPerMinutePerAgent"),
			value: int64(quota.Publish.RequestsPerMinutePerAgent),
		},
		{
			path:  publishPath.Child("temporalRecordsPerDay"),
			value: quota.Publish.TemporalRecordsPerDay,
		},
		{
			path:  publishPath.Child("retainedTemporalRecords"),
			value: quota.Publish.RetainedTemporalRecords,
		},
		{
			path:  queryPath.Child("requestsPerMinutePerUser"),
			value: int64(quota.Query.RequestsPerMinutePerUser),
		},
		{
			path:  queryPath.Child("returnedCellsPerHour"),
			value: quota.Query.ReturnedCellsPerHour,
		},
		{
			path:  queryPath.Child("concurrentRequests"),
			value: int64(quota.Query.ConcurrentRequests),
		},
		{
			path:  queryPath.Child("cellsPerRequest"),
			value: int64(quota.Query.CellsPerRequest),
		},
		{
			path:  queryPath.Child("pointsPerSeries"),
			value: int64(quota.Query.PointsPerSeries),
		},
	}
	for _, value := range positiveCounts {
		if value.value < 1 {
			issues = append(issues, field.Invalid(value.path, value.value, "must be at least 1"))
		}
	}
	positiveQuantities := []dashboardQuotaQuantity{
		{path: publishPath.Child("requestBytes"), quantity: quota.Publish.RequestBytes},
		{
			path:     publishPath.Child("acceptedBytesPerDay"),
			quantity: quota.Publish.AcceptedBytesPerDay,
		},
		{
			path:     publishPath.Child("latestBytesPerAgent"),
			quantity: quota.Publish.LatestBytesPerAgent,
		},
		{path: queryPath.Child("responseBytes"), quantity: quota.Query.ResponseBytes},
	}
	for _, value := range positiveQuantities {
		if value.quantity.Sign() <= 0 {
			issues = append(issues, field.Invalid(value.path, value.quantity.String(), "must be positive"))
		}
	}
	if timeout := quota.Query.Timeout.Duration; timeout <= 0 {
		issues = append(issues, field.Invalid(queryPath.Child("timeout"), timeout.String(), "must be positive"))
	}
	if oldObj == nil || oldObj.Spec.DashboardQuota == nil {
		return issues
	}

	old := oldObj.Spec.DashboardQuota
	decreases := []dashboardQuotaDecrease{
		{
			path:      path.Child("dashboardsPerAgent"),
			decreased: quota.DashboardsPerAgent < old.DashboardsPerAgent,
		},
		{
			path:      path.Child("widgetsPerDashboard"),
			decreased: quota.WidgetsPerDashboard < old.WidgetsPerDashboard,
		},
		{
			path:      publishPath.Child("requestBytes"),
			decreased: quota.Publish.RequestBytes.Cmp(old.Publish.RequestBytes) < 0,
		},
		{
			path:      publishPath.Child("recordsPerRequest"),
			decreased: quota.Publish.RecordsPerRequest < old.Publish.RecordsPerRequest,
		},
		{
			path:      publishPath.Child("requestsPerMinutePerAgent"),
			decreased: quota.Publish.RequestsPerMinutePerAgent < old.Publish.RequestsPerMinutePerAgent,
		},
		{
			path:      publishPath.Child("acceptedBytesPerDay"),
			decreased: quota.Publish.AcceptedBytesPerDay.Cmp(old.Publish.AcceptedBytesPerDay) < 0,
		},
		{
			path:      publishPath.Child("temporalRecordsPerDay"),
			decreased: quota.Publish.TemporalRecordsPerDay < old.Publish.TemporalRecordsPerDay,
		},
		{
			path:      publishPath.Child("retainedTemporalRecords"),
			decreased: quota.Publish.RetainedTemporalRecords < old.Publish.RetainedTemporalRecords,
		},
		{
			path:      publishPath.Child("latestBytesPerAgent"),
			decreased: quota.Publish.LatestBytesPerAgent.Cmp(old.Publish.LatestBytesPerAgent) < 0,
		},
		{
			path:      queryPath.Child("requestsPerMinutePerUser"),
			decreased: quota.Query.RequestsPerMinutePerUser < old.Query.RequestsPerMinutePerUser,
		},
		{
			path:      queryPath.Child("returnedCellsPerHour"),
			decreased: quota.Query.ReturnedCellsPerHour < old.Query.ReturnedCellsPerHour,
		},
		{
			path:      queryPath.Child("concurrentRequests"),
			decreased: quota.Query.ConcurrentRequests < old.Query.ConcurrentRequests,
		},
		{
			path:      queryPath.Child("cellsPerRequest"),
			decreased: quota.Query.CellsPerRequest < old.Query.CellsPerRequest,
		},
		{
			path:      queryPath.Child("responseBytes"),
			decreased: quota.Query.ResponseBytes.Cmp(old.Query.ResponseBytes) < 0,
		},
		{
			path:      queryPath.Child("pointsPerSeries"),
			decreased: quota.Query.PointsPerSeries < old.Query.PointsPerSeries,
		},
		{
			path:      queryPath.Child("timeout"),
			decreased: quota.Query.Timeout.Duration < old.Query.Timeout.Duration,
		},
	}
	for _, value := range decreases {
		if value.decreased {
			issues = append(issues, field.Forbidden(value.path, "cannot decrease"))
		}
	}
	return issues
}

func validateTier(spec agentzv1alpha1.TenantSpec, pods resources.TenantPods) field.ErrorList {
	path := field.NewPath("spec").Child("tierSpec")
	switch {
	case spec.Tier != agentzv1alpha1.TierCustom && spec.TierSpec != nil:
		return field.ErrorList{field.Forbidden(path, "allowed only when tier is custom")}
	case spec.Tier == agentzv1alpha1.TierCustom && spec.TierSpec == nil:
		return field.ErrorList{field.Required(path, "required when tier is custom")}
	case spec.TierSpec != nil:
		return resources.ValidateTierSpec(*spec.TierSpec, pods, path)
	}
	return nil
}
