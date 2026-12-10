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

// Package resources loads the manager's resources.yaml: the tier catalog and
// the sizing of Tenant pods.
package resources

import (
	"context"
	"fmt"
	"os"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/yaml"

	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Config is the content of resources.yaml.
type Config struct {
	Tiers      Tiers      `json:"tiers"`
	TenantPods TenantPods `json:"tenantPods"`
}

// Tiers is the catalog of the tiers a Tenant can name.
type Tiers struct {
	Free agentzv1alpha1.TierSpec `json:"free"`
	Pro  agentzv1alpha1.TierSpec `json:"pro"`
	Max  agentzv1alpha1.TierSpec `json:"max"`
}

// For returns the TierSpec in effect for tenant.
func (t Tiers) For(tenant *agentzv1alpha1.Tenant) (agentzv1alpha1.TierSpec, error) {
	spec := &t.Free
	switch tenant.Spec.Tier {
	case agentzv1alpha1.TierPro:
		spec = &t.Pro
	case agentzv1alpha1.TierMax:
		spec = &t.Max
	case agentzv1alpha1.TierCustom:
		spec = tenant.Spec.TierSpec
		if spec == nil {
			return agentzv1alpha1.TierSpec{}, fmt.Errorf("tenant %s has the custom tier but no tierSpec", tenant.Name)
		}
	}
	return *spec.DeepCopy(), nil
}

// ForNamespace returns the TierSpec in effect for the Tenant that owns an
// Organisation or Workspace namespace.
func (t Tiers) ForNamespace(ctx context.Context, reader client.Reader, namespace string) (agentzv1alpha1.TierSpec, error) {
	tenantName, err := scope.Namespace(ctx, reader, namespace, agentzv1alpha1.ResourceScopeOrganisation)
	if err != nil {
		return agentzv1alpha1.TierSpec{}, fmt.Errorf("resolve Tenant of namespace %s: %w", namespace, err)
	}
	var tenant agentzv1alpha1.Tenant
	if err := reader.Get(ctx, client.ObjectKey{Name: tenantName}, &tenant); err != nil {
		return agentzv1alpha1.TierSpec{}, fmt.Errorf("get Tenant: %w", err)
	}
	return t.For(&tenant)
}

// TierChanged passes Tenant updates that can change the Tenant's TierSpec.
var TierChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		oldSpec := e.ObjectOld.(*agentzv1alpha1.Tenant).Spec
		newSpec := e.ObjectNew.(*agentzv1alpha1.Tenant).Spec
		return oldSpec.Tier != newSpec.Tier || !apiequality.Semantic.DeepEqual(oldSpec.TierSpec, newSpec.TierSpec)
	},
}

// TenantPods sizes the pods and containers a Tenant owns besides the Agent
// container itself.
type TenantPods struct {
	Sinjector       corev1.ResourceRequirements `json:"sinjector"`
	ExtAuth         corev1.ResourceRequirements `json:"extauth"`
	Proxy           corev1.ResourceRequirements `json:"proxy"`
	SkillsJob       corev1.ResourceRequirements `json:"skillsJob"`
	WorkflowTrigger corev1.ResourceRequirements `json:"workflowTrigger"`
	Filesystem      corev1.ResourceRequirements `json:"filesystem"`
	Browser         corev1.ResourceRequirements `json:"browser"`
	Init            corev1.ResourceRequirements `json:"init"`
}

// Load reads resources.yaml at path, rejecting unknown fields, invalid tiers
// and pods that fail ValidateRequirements.
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read resources file: %w", err)
	}
	var cfg Config
	if err := yaml.UnmarshalStrict(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse resources file %s: %w", path, err)
	}
	tiers := field.NewPath("tiers")
	errs := ValidateTierSpec(cfg.Tiers.Free, cfg.TenantPods, tiers.Child("free"))
	errs = append(errs, ValidateTierSpec(cfg.Tiers.Pro, cfg.TenantPods, tiers.Child("pro"))...)
	errs = append(errs, ValidateTierSpec(cfg.Tiers.Max, cfg.TenantPods, tiers.Child("max"))...)
	pods := field.NewPath("tenantPods")
	errs = append(errs, ValidateRequirements(cfg.TenantPods.Sinjector, pods.Child("sinjector"))...)
	errs = append(errs, ValidateRequirements(cfg.TenantPods.ExtAuth, pods.Child("extauth"))...)
	errs = append(errs, ValidateRequirements(cfg.TenantPods.Proxy, pods.Child("proxy"))...)
	errs = append(errs, ValidateRequirements(cfg.TenantPods.SkillsJob, pods.Child("skillsJob"))...)
	errs = append(errs, ValidateRequirements(cfg.TenantPods.WorkflowTrigger, pods.Child("workflowTrigger"))...)
	errs = append(errs, ValidateRequirements(cfg.TenantPods.Filesystem, pods.Child("filesystem"))...)
	errs = append(errs, ValidateRequirements(cfg.TenantPods.Browser, pods.Child("browser"))...)
	errs = append(errs, ValidateRequirements(cfg.TenantPods.Init, pods.Child("init"))...)
	if len(errs) > 0 {
		return Config{}, fmt.Errorf("resources file %s: %w", path, errs.ToAggregate())
	}
	return cfg, nil
}

// minIdleTimeout outlasts the activity Lease's lag behind the last user call,
// so an Agent never sleeps while a renewal is held back.
const minIdleTimeout = 2 * agentzv1alpha1.AgentActivityRenewInterval

// ValidateTierSpec checks a catalog entry or a custom tierSpec. Any of its
// Agents may enable the browser, so its request must cover the browser too.
func ValidateTierSpec(spec agentzv1alpha1.TierSpec, pods TenantPods, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	agents := path.Child("agents")
	if spec.Agents.Count < 1 {
		errs = append(errs, field.Invalid(agents.Child("count"), spec.Agents.Count, "must be at least 1"))
	}
	request := spec.Agents.Request
	if request.CPU.Sign() <= 0 {
		errs = append(errs, field.Invalid(agents.Child("request", "cpu"), request.CPU.String(), "must be positive"))
	}
	if request.Memory.Sign() <= 0 {
		errs = append(errs, field.Invalid(agents.Child("request", "memory"), request.Memory.String(), "must be positive"))
	}
	podRequests := corev1.ResourceList{
		corev1.ResourceCPU:    request.CPU,
		corev1.ResourceMemory: request.Memory,
	}
	errs = append(errs, pods.ValidateAgentPodRequests(podRequests, true, agents.Child("request"))...)
	limit := spec.Agents.Limit.Memory
	if limit.Sign() <= 0 || limit.Cmp(request.Memory) < 0 {
		message := "must be positive and at least the memory request"
		errs = append(errs, field.Invalid(agents.Child("limit", "memory"), limit.String(), message))
	}
	if idle := spec.Agents.IdleTimeout.Duration; idle != 0 && idle < minIdleTimeout {
		message := "must be empty or at least " + minIdleTimeout.String()
		errs = append(errs, field.Invalid(agents.Child("idleTimeout"), idle.String(), message))
	}
	steps := path.Child("steps")
	stepRequest := spec.Steps.Request
	if stepRequest.CPU.Sign() <= 0 {
		errs = append(errs, field.Invalid(steps.Child("request", "cpu"), stepRequest.CPU.String(), "must be positive"))
	}
	if stepRequest.Memory.Sign() <= 0 {
		errs = append(errs, field.Invalid(steps.Child("request", "memory"), stepRequest.Memory.String(), "must be positive"))
	}
	// Kueue meters a step pod at its script's request or its init container's,
	// whichever is larger, and never admits a pod larger than the whole pool.
	stepPod := corev1.ResourceList{
		corev1.ResourceCPU:    stepRequest.CPU,
		corev1.ResourceMemory: stepRequest.Memory,
	}
	pool := corev1.ResourceList{
		corev1.ResourceCPU:    spec.Steps.Quota.Resources.CPU,
		corev1.ResourceMemory: spec.Steps.Quota.Resources.Memory,
	}
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		needed, capacity := stepPod[name], pool[name]
		if init := pods.Init.Requests[name]; init.Cmp(needed) > 0 {
			needed = init
		}
		if capacity.Cmp(needed) < 0 {
			message := "must be at least " + needed.String() + ", what a step pod requests"
			errs = append(errs, field.Invalid(steps.Child("quota", "resources", string(name)), capacity.String(), message))
		}
	}
	stepLimit := spec.Steps.Limit.Memory
	if stepLimit.Sign() <= 0 || stepLimit.Cmp(stepRequest.Memory) < 0 {
		message := "must be positive and at least the memory request"
		errs = append(errs, field.Invalid(steps.Child("limit", "memory"), stepLimit.String(), message))
	}
	quota := steps.Child("quota")
	if sessions := spec.Steps.Quota.SubAgentSessions; sessions < 0 {
		errs = append(errs, field.Invalid(quota.Child("subAgentSessions"), sessions, "must not be negative"))
	}
	if scripts := spec.Steps.Quota.ScriptPods; scripts < 0 {
		errs = append(errs, field.Invalid(quota.Child("scriptPods"), scripts, "must not be negative"))
	}
	if len(spec.Placement.Tolerations) > 0 && len(spec.Placement.NodeSelector) == 0 {
		errs = append(errs, field.Required(path.Child("placement", "nodeSelector"), "tolerations alone let pods land on shared nodes"))
	}
	return errs
}

// ValidateRequirements requires a positive memory request within a memory
// limit and rejects CPU limits, so the pod is never BestEffort and never
// CPU-throttled.
func ValidateRequirements(requirements corev1.ResourceRequirements, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	request, limit := requirements.Requests.Memory(), requirements.Limits.Memory()
	requestPath := path.Child("requests").Key(string(corev1.ResourceMemory))
	limitPath := path.Child("limits").Key(string(corev1.ResourceMemory))
	if request.Sign() <= 0 {
		errs = append(errs, field.Required(requestPath, "must be positive"))
	}
	switch {
	case limit.Sign() <= 0:
		errs = append(errs, field.Required(limitPath, "must be positive"))
	case request.Cmp(*limit) > 0:
		errs = append(errs, field.Invalid(requestPath, request.String(), "must not exceed the memory limit"))
	}
	if _, ok := requirements.Limits[corev1.ResourceCPU]; ok {
		errs = append(errs, field.Forbidden(path.Child("limits").Key(string(corev1.ResourceCPU)), "CPU limits are not allowed"))
	}
	return errs
}

// ValidateAgentPodRequests requires an Agent pod's requests to cover its
// other containers as Kubernetes sums them: the filesystem plus the browser if
// enabled, or the init container if larger. Omitted requests are not checked.
func (p TenantPods) ValidateAgentPodRequests(requests corev1.ResourceList, browser bool, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
		request, ok := requests[name]
		if !ok {
			continue
		}
		needed := p.Filesystem.Requests[name].DeepCopy()
		if browser {
			needed.Add(p.Browser.Requests[name])
		}
		if init := p.Init.Requests[name]; init.Cmp(needed) > 0 {
			needed = init.DeepCopy()
		}
		if request.Cmp(needed) < 0 {
			message := "must be at least " + needed.String() + ", what the Agent pod's other containers request"
			errs = append(errs, field.Invalid(path.Key(string(name)), request.String(), message))
		}
	}
	return errs
}
