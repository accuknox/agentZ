package runtime

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type updateNoticeCase struct {
	disabled bool
	status   metav1.ConditionStatus
	want     string
}

func TestUpdateNotice(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	const waiting = "The update to 1.1.0 is waiting for all agents to sleep. Awake now: 2"
	cases := map[string]updateNoticeCase{
		"waiting":    {status: metav1.ConditionFalse, want: waiting},
		"up to date": {status: metav1.ConditionTrue},
		"turned off": {disabled: true, status: metav1.ConditionFalse},
		"no check":   {},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			installation := &agentzv1alpha1.Installation{
				ObjectMeta: metav1.ObjectMeta{Name: agentzv1alpha1.InstallationName},
			}
			if tc.status != "" {
				installation.Status.SetCondition(metav1.Condition{
					Type:    agentzv1alpha1.InstallationConditionUpToDate,
					Status:  tc.status,
					Reason:  "Reason",
					Message: waiting,
				})
			}
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(installation).Build()
			got := (&readiness{cfg: Config{Client: c, Updates: !tc.disabled}}).updateNotice(t.Context())
			if got != tc.want {
				t.Errorf("notice = %q, want %q", got, tc.want)
			}
		})
	}
}
