package v1alpha1

import (
	"os"
	"strings"
	"testing"

	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apimachinery/pkg/util/json"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"sigs.k8s.io/yaml"
)

const joined = `
identity: {organizationID: org, installationID: 8f8a1a3c-52a8-4a0f-9d1b-2c6f6a3f5d11}
`

type installationUpdateCase struct {
	old, new, want string
}

// TestInstallationUpdate runs the shipped CRD's rules the way the API server
// does, so a rejected case also fails `helm upgrade`.
func TestInstallationUpdate(t *testing.T) {
	t.Parallel()

	const tier = `
tier:
  agents: {count: 5, request: {cpu: 300m, memory: 1Gi}, limit: {memory: 4Gi}}
  steps:
    quota: {resources: {cpu: "4", memory: 8Gi}, subAgentSessions: 4, scriptPods: 8}
    request: {cpu: 500m, memory: 1Gi}
    limit: {memory: 4Gi}
`
	const reduced = "the agent limit can only be increased"
	const moved = "a cluster cannot move to another installation"
	cases := map[string]installationUpdateCase{
		"same limit":         {old: tier, new: tier},
		"higher agent limit": {old: tier, new: strings.Replace(tier, "count: 5", "count: 6", 1)},
		"lower agent limit": {
			old:  tier,
			new:  strings.Replace(tier, "count: 5", "count: 4", 1),
			want: reduced,
		},
		"smaller step pool": {old: tier, new: strings.Replace(tier, `cpu: "4"`, `cpu: "2"`, 1)},
		"join":              {old: tier, new: tier + joined},
		"higher after join": {
			old: tier + joined,
			new: strings.Replace(tier, "count: 5", "count: 6", 1) + joined,
		},
		"forget identity": {old: tier + joined, new: tier, want: moved},
		"change identity": {
			old:  tier + joined,
			new:  tier + strings.Replace(joined, "8f8a", "9f8a", 1),
			want: moved,
		},
	}
	schema := installationSchema(t)
	validator := cel.NewValidator(schema, true, celconfig.PerCallLimit)
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			old, updated := installationObject(t, tc.old), installationObject(t, tc.new)
			errs, _ := validator.Validate(t.Context(), nil, schema, updated, old, celconfig.RuntimeCELCostBudget)
			if tc.want == "" {
				if len(errs) > 0 {
					t.Fatalf("update rejected: %v", errs)
				}
				return
			}
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), tc.want) {
				t.Fatalf("errors = %v, want one with %q", errs, tc.want)
			}
		})
	}
}

func installationSchema(t *testing.T) *structuralschema.Structural {
	t.Helper()

	raw, err := os.ReadFile("../../../../deploy/helm/charts/manager/crds/agentz.accuknox.com_installations.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.Unmarshal(raw, &crd); err != nil {
		t.Fatal(err)
	}
	var props apiextensions.JSONSchemaProps
	err = apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(
		crd.Spec.Versions[0].Schema.OpenAPIV3Schema, &props, nil)
	if err != nil {
		t.Fatal(err)
	}
	schema, err := structuralschema.NewStructural(&props)
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

func installationObject(t *testing.T, spec string) map[string]any {
	t.Helper()

	raw, err := yaml.YAMLToJSON([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	// Like the API server, decode whole numbers as int64.
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	return map[string]any{
		"apiVersion": SchemeGroupVersion.String(),
		"kind":       "Installation",
		"metadata":   map[string]any{"name": InstallationName},
		"spec":       parsed,
	}
}
