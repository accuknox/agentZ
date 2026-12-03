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

// Package resources loads the manager's resources.yaml.
package resources

import (
	"fmt"
	"os"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"
)

// Config is the content of resources.yaml.
type Config struct {
	TenantPods TenantPods `json:"tenantPods"`
}

// TenantPods sizes the pods and containers a Tenant owns besides the Agent
// container itself.
type TenantPods struct {
	Sinjector       corev1.ResourceRequirements `json:"sinjector"`
	ExtAuth         corev1.ResourceRequirements `json:"extauth"`
	Proxy           corev1.ResourceRequirements `json:"proxy"`
	NixJob          corev1.ResourceRequirements `json:"nixJob"`
	WorkflowTrigger corev1.ResourceRequirements `json:"workflowTrigger"`
	Filesystem      corev1.ResourceRequirements `json:"filesystem"`
	Browser         corev1.ResourceRequirements `json:"browser"`
	Init            corev1.ResourceRequirements `json:"init"`
}

// Load reads resources.yaml at path, rejecting unknown fields and pods that
// lack a memory request and limit.
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read resources file: %w", err)
	}
	var cfg Config
	if err := yaml.UnmarshalStrict(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse resources file %s: %w", path, err)
	}
	pods := []struct {
		name      string
		resources corev1.ResourceRequirements
	}{
		{"sinjector", cfg.TenantPods.Sinjector},
		{"extauth", cfg.TenantPods.ExtAuth},
		{"proxy", cfg.TenantPods.Proxy},
		{"nixJob", cfg.TenantPods.NixJob},
		{"workflowTrigger", cfg.TenantPods.WorkflowTrigger},
		{"filesystem", cfg.TenantPods.Filesystem},
		{"browser", cfg.TenantPods.Browser},
		{"init", cfg.TenantPods.Init},
	}
	for _, pod := range pods {
		request, limit := pod.resources.Requests.Memory(), pod.resources.Limits.Memory()
		_, cpuLimit := pod.resources.Limits[corev1.ResourceCPU]
		var problem string
		switch {
		case request.Sign() <= 0 || limit.Sign() <= 0:
			problem = "needs a positive memory request and limit"
		case request.Cmp(*limit) > 0:
			problem = "memory request exceeds its limit"
		case cpuLimit:
			problem = "must not set a CPU limit"
		default:
			continue
		}
		return Config{}, fmt.Errorf("resources file %s: tenantPods.%s %s", path, pod.name, problem)
	}
	return cfg, nil
}
