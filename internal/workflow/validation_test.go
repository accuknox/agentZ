package workflow

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// A missing workflow is the caller's mistake. A failed read is not, so it must
// stay retryable rather than reject the request.
func TestLocalDefinitionsReadFailure(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	load := func(get error) error {
		reader := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if get != nil {
					return get
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).Build()
		_, err := LocalDefinitions{Reader: reader}.Load(
			t.Context(), "workspace", schema.GroupKind{}, "nightly", "helper", "digest",
			field.NewPath("spec", "inputs"),
		)
		return err
	}
	if err := load(nil); !apierrors.IsInvalid(err) {
		t.Errorf("missing workflow = %v, want invalid", err)
	}
	forbidden := apierrors.NewForbidden(agentzv1alpha1.Resource("workflowdefinitions"), "digest", errors.New("no access"))
	if err := load(forbidden); !apierrors.IsInternalError(err) {
		t.Errorf("failed read = %v, want a retryable internal error", err)
	}
}
