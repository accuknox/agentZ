package steps

import (
	"testing"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// timeline is a run's steps at now, an hour after it started. Its helpers take
// minutes from the start.
type timeline struct {
	t         *testing.T
	wfs       []*wfv1.Workflow
	pods      []corev1.Pod
	workloads []kueue.Workload
}

var timelineStart = time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)

const timelineNow = 60

func minute(m int) metav1.Time {
	return metav1.NewTime(timelineStart.Add(time.Duration(m) * time.Minute))
}

func (l *timeline) batch(key string, tasks map[string][]string) *wfv1.Workflow {
	b := Batch{Key: key}
	for _, name := range []string{"a", "b", "c"} {
		if deps, ok := tasks[name]; ok {
			b.Steps = append(b.Steps, Step{
				Name:      name,
				Node:      "collect",
				Kind:      agentzv1alpha1.StepKindScript,
				DependsOn: deps,
				Timeout:   60,
			})
		}
	}
	wf := Compile(testStepRun(), "acme", b, testTemplates(), "")
	wf.CreationTimestamp, wf.Status.Nodes = minute(0), wfv1.Nodes{}
	l.wfs = append(l.wfs, wf)
	return wf
}

// node has Argo start a step's node, which finishes unless finished is negative.
func (l *timeline) node(wf *wfv1.Workflow, task string, started, finished int) {
	node := wfv1.NodeStatus{
		ID:        wf.Name + "-" + task,
		Name:      stepID(wf, task),
		Type:      wfv1.NodeTypePod,
		Phase:     wfv1.NodePending,
		StartedAt: minute(started),
	}
	if finished >= 0 {
		node.Phase, node.FinishedAt = wfv1.NodeSucceeded, minute(finished)
	}
	wf.Status.Nodes[node.ID] = node
}

// pod creates a step's pod, which Kueue admits unless admitted is negative.
func (l *timeline) pod(wf *wfv1.Workflow, task string, uid types.UID, created, admitted int) {
	pod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              string(uid),
			UID:               uid,
			CreationTimestamp: minute(created),
			Labels:            map[string]string{agentzv1alpha1.ArgoWorkflowLabel: wf.Name},
			Annotations:       map[string]string{agentzv1alpha1.ArgoNodeIDAnnotation: wf.Name + "-" + task},
		},
	}
	workload := kueue.Workload{
		ObjectMeta: metav1.ObjectMeta{
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Pod", UID: uid, Controller: new(true)}},
		},
	}
	if admitted >= 0 {
		workload.Status.Conditions = []metav1.Condition{{
			Type:               kueue.WorkloadAdmitted,
			Status:             metav1.ConditionTrue,
			LastTransitionTime: minute(admitted),
		}}
	}
	l.pods, l.workloads = append(l.pods, pod), append(l.workloads, workload)
}

// record has the manager save the batch's times.
func (l *timeline) record(wf *wfv1.Workflow) {
	l.t.Helper()
	scheme := runtime.NewScheme()
	if err := wfv1.AddToScheme(scheme); err != nil {
		l.t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(wf.DeepCopy()).Build()
	if !TimesUnrecorded(wf, l.workloads) {
		l.t.Fatal("no unrecorded times")
	}
	if err := RecordTimes(l.t.Context(), c, wf, l.pods, l.workloads); err != nil {
		l.t.Fatal(err)
	}
	if TimesUnrecorded(wf, l.workloads) {
		l.t.Fatal("admissions still unrecorded")
	}
}

func (l *timeline) wait() time.Duration {
	l.t.Helper()
	wfs := make([]wfv1.Workflow, len(l.wfs))
	for i, wf := range l.wfs {
		wfs[i] = *wf
	}
	wait, err := CapacityWait(wfs, l.pods, l.workloads, timelineStart, minute(timelineNow).Time)
	if err != nil {
		l.t.Fatal(err)
	}
	return wait
}

type capacityWaitCase struct {
	build func(*timeline)
	want  int
}

// TestCapacityWait counts only the time every unfinished step waited for
// capacity, from what the cluster recorded.
func TestCapacityWait(t *testing.T) {
	t.Parallel()
	one := map[string][]string{"a": nil}
	two := map[string][]string{"a": nil, "b": nil}
	cases := map[string]capacityWaitCase{
		"no steps": {build: func(*timeline) {}},
		"Argo has not started the step": {
			build: func(l *timeline) {
				l.batch("one", one)
			},
		},
		"still queued": {
			want: 59,
			build: func(l *timeline) {
				wf := l.batch("one", one)
				l.node(wf, "a", 1, -1)
				l.pod(wf, "a", "a1", 1, -1)
			},
		},
		"admitted, then starting and running": {
			want: 39,
			build: func(l *timeline) {
				wf := l.batch("one", one)
				l.node(wf, "a", 1, -1)
				l.pod(wf, "a", "a1", 1, 40)
			},
		},
		"another step runs meanwhile": {
			want: 20,
			build: func(l *timeline) {
				wf := l.batch("one", two)
				l.node(wf, "a", 1, 30)
				l.pod(wf, "a", "a1", 1, 1)
				l.node(wf, "b", 1, -1)
				l.pod(wf, "b", "b1", 1, 50)
			},
		},
		"another batch is starting": {
			build: func(l *timeline) {
				wf := l.batch("one", one)
				l.node(wf, "a", 1, -1)
				l.pod(wf, "a", "a1", 1, -1)
				l.batch("two", one)
			},
		},
		"blocked steps wait with their dependencies": {
			want: 19 + 19,
			build: func(l *timeline) {
				wf := l.batch("one", map[string][]string{"a": nil, "c": {"a"}})
				l.node(wf, "a", 1, 30)
				l.pod(wf, "a", "a1", 1, 20)
				l.node(wf, "c", 31, -1)
				l.pod(wf, "c", "c1", 31, 50)
			},
		},
		"evicted before it started and queued again": {
			want: 9 + 18,
			build: func(l *timeline) {
				wf := l.batch("one", one)
				l.node(wf, "a", 1, -1)
				l.pod(wf, "a", "a1", 1, 10)
				l.record(wf)
				l.pods, l.workloads = nil, nil
				l.pod(wf, "a", "a2", 12, 30)
			},
		},
		"queued pod deleted and created again": {
			want: 59,
			build: func(l *timeline) {
				wf := l.batch("one", one)
				l.node(wf, "a", 1, -1)
				l.pod(wf, "a", "a2", 30, -1)
			},
		},
		"pods are gone": {
			want: 39,
			build: func(l *timeline) {
				wf := l.batch("one", one)
				l.node(wf, "a", 1, 45)
				l.pod(wf, "a", "a1", 1, 40)
				l.record(wf)
				l.pods, l.workloads = nil, nil
			},
		},
		"workload is gone": {
			want: 39,
			build: func(l *timeline) {
				wf := l.batch("one", one)
				l.node(wf, "a", 1, -1)
				l.pod(wf, "a", "a1", 1, -1)
				l.workloads, l.pods[0].Status.StartTime = nil, new(minute(40))
			},
		},
		"canceled batch no longer counts": {
			want: 40,
			build: func(l *timeline) {
				running := l.batch("one", one)
				l.node(running, "a", 0, -1)
				l.pod(running, "a", "a1", 0, 0)
				running.Annotations[cancelRequestedAnnotation] = minute(20).UTC().Format(time.RFC3339)
				queued := l.batch("two", one)
				l.node(queued, "a", 1, -1)
				l.pod(queued, "a", "b1", 1, -1)
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := &timeline{t: t}
			tc.build(l)
			if got := l.wait(); got != time.Duration(tc.want)*time.Minute {
				t.Fatalf("waited %s for capacity, want %dm", got, tc.want)
			}
		})
	}
}
