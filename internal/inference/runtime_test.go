package inference

import (
	"strconv"
	"testing"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestUpstreamAuthErrorHidesBody replaces only upstream 401 bodies, which can
// echo part of the credential, and keeps every other body untouched.
func TestUpstreamAuthErrorHidesBody(t *testing.T) {
	t.Parallel()
	provider := &agentzv1alpha1.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "openai", Namespace: "default"},
		Spec:       providerSpec(agentzv1alpha1.InferenceProviderKindOpenAI),
	}
	target, err := RenderProviderTarget(provider, "")
	if err != nil {
		t.Fatal(err)
	}
	response := target.Policies.Transformation.Response
	if response == nil || response.Body == nil {
		t.Fatalf("response transformation = %#v, want body", response)
	}
	env, err := cel.NewEnv(cel.Variable("response", cel.DynType))
	if err != nil {
		t.Fatal(err)
	}
	// AgentGateway evaluates CEL dynamically, so a null branch needs no check.
	expression, issues := env.Parse(string(*response.Body))
	if issues.Err() != nil {
		t.Fatal(issues.Err())
	}
	program, err := env.Program(expression)
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []int{200, 400, 401, 403, 429, 500} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			got, _, err := program.Eval(map[string]any{"response": map[string]any{"code": code}})
			if err != nil {
				t.Fatal(err)
			}
			if replaced := got != types.NullValue; replaced != (code == 401) {
				t.Fatalf("body for %d = %v", code, got)
			}
		})
	}
}
