package agentexec_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	coordination "k8s.io/client-go/kubernetes/typed/coordination/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/steps"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// casLeases serves Leases with the API server's version conflicts, which the
// clientset fake does not implement.
type casLeases struct {
	coordination.LeaseInterface
	client    ctrlclient.Client
	namespace string
}

func (l casLeases) Leases(namespace string) coordination.LeaseInterface {
	l.namespace = namespace
	return l
}

func (l casLeases) Get(ctx context.Context, name string, _ metav1.GetOptions) (*coordinationv1.Lease, error) {
	lease := &coordinationv1.Lease{}
	return lease, l.client.Get(ctx, types.NamespacedName{Namespace: l.namespace, Name: name}, lease)
}

func (l casLeases) Create(ctx context.Context, lease *coordinationv1.Lease, _ metav1.CreateOptions) (*coordinationv1.Lease, error) {
	return lease, l.client.Create(ctx, lease)
}

func (l casLeases) Update(ctx context.Context, lease *coordinationv1.Lease, _ metav1.UpdateOptions) (*coordinationv1.Lease, error) {
	return lease, l.client.Update(ctx, lease)
}

// stopLab is one cluster's durable state. Every runtime it returns is a new
// process that remembers nothing else.
type stopLab struct {
	t       *testing.T
	client  ctrlclient.Client
	prompts *promptServer
}

func newStopLab(t *testing.T) *stopLab {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{api.AddToScheme, wfv1.AddToScheme, corev1.AddToScheme, coordinationv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	ws := &api.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: "ns"},
		Spec:       api.WorkspaceSpec{WorkspaceID: "ws"},
		Status:     api.WorkspaceStatus{Namespace: "ns"},
	}
	return &stopLab{
		t:       t,
		client:  fake.NewClientBuilder().WithScheme(scheme).WithObjects(ws).Build(),
		prompts: newPromptServer(t),
	}
}

func (l *stopLab) runtime() agentexec.Local {
	return agentexec.Local{
		Leases:    casLeases{client: l.client},
		Resources: l.client,
		Activity:  &agentexec.Activity{},
		Open: func(context.Context, agentexec.Target) (gatewayapi.ClientWithResponsesInterface, error) {
			return l.prompts.client, nil
		},
	}
}

func (l *stopLab) admit(in agentexec.Input) {
	l.t.Helper()
	if status, err := l.runtime().Admit(l.t.Context(), in); status != 200 || err != nil {
		l.t.Fatalf("admit dispatch %d: %d %v", in.DispatchID, status, err)
	}
}

func (l *stopLab) hold(name string) *wfv1.Workflow {
	l.t.Helper()
	wf := &wfv1.Workflow{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", UID: types.UID("uid-" + name)},
		Spec:       wfv1.WorkflowSpec{Suspend: new(true)},
	}
	if err := l.client.Create(l.t.Context(), wf); err != nil {
		l.t.Fatal(err)
	}
	return wf
}

func (l *stopLab) read(name string) *wfv1.Workflow {
	l.t.Helper()
	wf := &wfv1.Workflow{}
	err := l.client.Get(l.t.Context(), types.NamespacedName{Namespace: "ns", Name: name}, wf)
	if err != nil {
		l.t.Fatal(err)
	}
	return wf
}

// clean confirms a stopped batch as the manager does once its pods are gone.
func (l *stopLab) clean(name string) {
	l.t.Helper()
	wf := l.read(name)
	if steps.Settled(wf) {
		return
	}
	if wf.Spec.Shutdown != wfv1.ShutdownStrategyStop {
		l.t.Fatalf("batch %s was released and not stopped", name)
	}
	if err := steps.ConfirmCanceled(l.t.Context(), l.client, wf); err != nil {
		l.t.Fatal(err)
	}
}

func TestStopRacesTwoBatches(t *testing.T) {
	t.Parallel()
	for i := range 40 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			lab, in := newStopLab(t), input()
			lab.admit(in)
			var race sync.WaitGroup
			start := make(chan struct{})
			released := [2]bool{}
			for b := range released {
				wf := lab.hold(fmt.Sprintf("batch-%d", b))
				race.Go(func() {
					<-start
					err := lab.runtime().Register(t.Context(), in.Target, in.DispatchID, []*wfv1.Workflow{wf})
					if errors.Is(err, agentexec.ErrClosed) {
						return
					}
					if err != nil {
						t.Errorf("register: %v", err)
						return
					}
					err = steps.Release(t.Context(), lab.client, wf)
					released[b] = err == nil
					if err != nil && !errors.Is(err, steps.ErrCanceled) {
						t.Errorf("release: %v", err)
					}
				})
			}
			race.Go(func() {
				<-start
				_, err := lab.runtime().Close(t.Context(), in.Target, in.DispatchID)
				if err != nil {
					t.Errorf("close: %v", err)
				}
			})
			close(start)
			race.Wait()

			settled, err := lab.runtime().Close(t.Context(), in.Target, in.DispatchID)
			if err != nil || settled == (released[0] || released[1]) {
				t.Fatalf("after restart settled=%v err=%v, released=%v", settled, err, released)
			}
			for b, won := range released {
				name := fmt.Sprintf("batch-%d", b)
				if !won {
					if !steps.Held(lab.read(name)) && !steps.Settled(lab.read(name)) {
						t.Fatalf("%s could run after losing to Stop", name)
					}
					continue
				}
				lab.clean(name)
			}
			settled, err = lab.runtime().Close(t.Context(), in.Target, in.DispatchID)
			if !settled || err != nil {
				t.Fatalf("after cleanup settled=%v err=%v", settled, err)
			}
		})
	}
}

func TestClosedTurnStaysClosed(t *testing.T) {
	t.Parallel()
	lab, first := newStopLab(t), input()
	lab.admit(first)
	late := lab.hold("late")
	settled, err := lab.runtime().Close(t.Context(), first.Target, first.DispatchID)
	if !settled || err != nil {
		t.Fatalf("close = %v %v", settled, err)
	}
	second := input()
	second.DispatchID = 2
	lab.admit(second)
	err = lab.runtime().Register(t.Context(), first.Target, first.DispatchID, []*wfv1.Workflow{late})
	if !errors.Is(err, agentexec.ErrClosed) {
		t.Fatalf("late registration after a new turn: %v", err)
	}
	current := lab.hold("current")
	err = lab.runtime().Register(t.Context(), second.Target, second.DispatchID, []*wfv1.Workflow{current})
	if err != nil {
		t.Fatal(err)
	}
	if err := steps.Release(t.Context(), lab.client, current); err != nil {
		t.Fatal(err)
	}
	settled, err = lab.runtime().Close(t.Context(), first.Target, first.DispatchID)
	if !settled || err != nil {
		t.Fatalf("delayed Stop = %v %v", settled, err)
	}
	if wf := lab.read("current"); wf.Spec.Shutdown != "" || steps.Held(wf) {
		t.Fatal("a delayed Stop canceled the new turn's batch")
	}
}

func TestStopBeforeDelivery(t *testing.T) {
	t.Parallel()
	lab, in := newStopLab(t), input()
	settled, err := lab.runtime().Close(t.Context(), in.Target, in.DispatchID)
	if !settled || err != nil {
		t.Fatalf("close = %v %v", settled, err)
	}
	for range 2 {
		if _, err := lab.runtime().Admit(t.Context(), in); !errors.Is(err, agentexec.ErrHeld) {
			t.Fatalf("delayed admission: %v", err)
		}
	}
	if sent := lab.prompts.sent.Load(); sent != 0 {
		t.Fatalf("delayed admission sent %d prompts", sent)
	}
	wf := lab.hold("batch")
	err = lab.runtime().Register(t.Context(), in.Target, in.DispatchID, []*wfv1.Workflow{wf})
	if !errors.Is(err, agentexec.ErrClosed) {
		t.Fatalf("register on a held dispatch: %v", err)
	}
}

func TestStepsRegisteredWhilePromptIsSending(t *testing.T) {
	t.Parallel()
	lab, in := newStopLab(t), input()
	wf := lab.hold("batch")
	lab.prompts.during = func() {
		err := lab.runtime().Register(t.Context(), in.Target, in.DispatchID, []*wfv1.Workflow{wf})
		if err != nil {
			t.Error(err)
		}
	}
	lab.admit(in)
	settled, err := lab.runtime().Close(t.Context(), in.Target, in.DispatchID)
	if !settled || err != nil {
		t.Fatalf("close = %v %v", settled, err)
	}
	if !steps.Canceled(lab.read("batch")) {
		t.Fatal("the receipt dropped a batch registered while the prompt was sending")
	}
}

func TestDeletedBatchSettlesAfterItsPods(t *testing.T) {
	t.Parallel()
	lab, in := newStopLab(t), input()
	lab.admit(in)
	wf := lab.hold("batch")
	err := lab.runtime().Register(t.Context(), in.Target, in.DispatchID, []*wfv1.Workflow{wf})
	if err != nil {
		t.Fatal(err)
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "batch-a",
			Namespace: "ns",
			Labels:    map[string]string{api.ArgoWorkflowLabel: "batch"},
		},
	}
	if err := lab.client.Create(t.Context(), pod); err != nil {
		t.Fatal(err)
	}
	if err := lab.client.Delete(t.Context(), wf); err != nil {
		t.Fatal(err)
	}
	// A later submission must not forget the batch while its pod runs.
	err = lab.runtime().Register(t.Context(), in.Target, in.DispatchID, []*wfv1.Workflow{lab.hold("next")})
	if err != nil {
		t.Fatal(err)
	}
	settled, err := lab.runtime().Close(t.Context(), in.Target, in.DispatchID)
	if settled || err != nil {
		t.Fatalf("with a running pod: %v %v", settled, err)
	}
	if err := lab.client.Delete(t.Context(), pod); err != nil {
		t.Fatal(err)
	}
	settled, err = lab.runtime().Close(t.Context(), in.Target, in.DispatchID)
	if !settled || err != nil {
		t.Fatalf("after its pod left: %v %v", settled, err)
	}
}

func TestLateInterruptCannotCrossNewDispatch(t *testing.T) {
	lab := newStopLab(t)
	first := input()
	lab.admit(first)
	local := lab.runtime()
	if _, err := local.Close(t.Context(), first.Target, first.DispatchID); err != nil {
		t.Fatal(err)
	}
	opening, finish := make(chan struct{}), make(chan struct{})
	local.Open = func(context.Context, agentexec.Target) (gatewayapi.ClientWithResponsesInterface, error) {
		close(opening)
		<-finish
		return nil, agentexec.ErrAsleep
	}
	stopped := make(chan error, 1)
	go func() {
		_, _, err := local.InterruptClosed(t.Context(), first.Target, first.DispatchID)
		stopped <- err
	}()
	select {
	case <-opening:
	case err := <-stopped:
		t.Fatal(err)
	}
	next := input()
	next.DispatchID = first.DispatchID + 1
	_, err := lab.runtime().Admit(t.Context(), next)
	close(finish)
	if !errors.Is(err, agentexec.ErrUncertain) {
		t.Fatalf("raced active interrupt: %v", err)
	}
	if err := <-stopped; !errors.Is(err, agentexec.ErrAsleep) {
		t.Fatal(err)
	}
	lab.admit(next)
	_, _, err = lab.runtime().InterruptClosed(t.Context(), first.Target, first.DispatchID)
	if !errors.Is(err, agentexec.ErrConflict) {
		t.Fatalf("obsolete interrupt reached a later turn: %v", err)
	}
}

func TestStopChecksEveryPageAndDescendant(t *testing.T) {
	lab, in := newStopLab(t), input()
	lab.admit(in)
	local := lab.runtime()
	if _, err := local.Close(t.Context(), in.Target, in.DispatchID); err != nil {
		t.Fatal(err)
	}
	var busy atomic.Bool
	busy.Store(true)
	var mu sync.Mutex
	var interrupted, removed []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/api/opencode/agent/api/")
		switch {
		case path == "session":
			switch {
			case r.URL.Query().Get("cursor") == "next":
				fmt.Fprint(w, `{"data":[{"id":"ses_3","parentID":"ses_1"}]}`)
			case r.URL.Query().Get("parentID") == "ses_1":
				fmt.Fprint(w, `{"data":[{"id":"ses_2","parentID":"ses_1"}],"cursor":{"next":"next"}}`)
			case r.URL.Query().Get("parentID") == "ses_3":
				fmt.Fprint(w, `{"data":[{"id":"ses_4","parentID":"ses_3"}]}`)
			default:
				fmt.Fprint(w, `{"data":[]}`)
			}
		case path == "session/active":
			body := `{"data":{}}`
			if busy.Load() {
				body = `{"data":{"ses_1":{"type":"running"},"ses_4":{"type":"running"}}}`
			}
			fmt.Fprint(w, body)
		case path == "experimental/job":
			fmt.Fprint(w, `{"data":[]}`)
		case strings.HasSuffix(path, "/interrupt"):
			mu.Lock()
			interrupted = append(interrupted, strings.Split(path, "/")[1])
			mu.Unlock()
			fmt.Fprint(w, `{"data":{"interrupted":true}}`)
		case strings.HasPrefix(path, "session/") && r.Method == "DELETE":
			mu.Lock()
			removed = append(removed, strings.TrimPrefix(path, "session/"))
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case strings.HasPrefix(path, "session/"):
			fmt.Fprint(w, `{"data":{}}`)
		default:
			t.Errorf("unexpected call: %s", path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	native, err := gatewayapi.NewClientWithResponses(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	local.Open = func(context.Context, agentexec.Target) (gatewayapi.ClientWithResponsesInterface, error) {
		return native, nil
	}
	_, settled, err := local.InterruptClosed(t.Context(), in.Target, in.DispatchID)
	if err != nil || settled {
		t.Fatalf("premature settlement: %v %v", settled, err)
	}
	mu.Lock()
	seen := slices.Clone(interrupted)
	mu.Unlock()
	if !slices.Equal(seen, []string{"ses_1", "ses_2", "ses_3", "ses_4"}) {
		t.Fatalf("interrupt order: %v", seen)
	}
	busy.Store(false)
	_, settled, err = local.InterruptClosed(t.Context(), in.Target, in.DispatchID)
	if err != nil || !settled {
		t.Fatalf("idle: %v %v", settled, err)
	}
	if err := agentexec.DeleteSession(t.Context(), native, in.Agent, in.Session); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(removed, []string{"ses_4", "ses_3", "ses_2", "ses_1"}) {
		t.Fatalf("retirement order: %v", removed)
	}
}
