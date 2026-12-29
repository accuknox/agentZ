package agentexec_test

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coordination "k8s.io/client-go/kubernetes/typed/coordination/v1"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/workflow"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func input() agentexec.Input {
	in := agentexec.Input{
		Target: agentexec.Target{
			WorkspaceID: "ws",
			Namespace:   "ns",
			Agent:       "agent",
			AgentUID:    "uid",
			Session:     "ses_1",
			Generation:  4,
		},
		ID:         uuid.New(),
		MessageID:  workflow.MessageID(time.Now(), rand.Text()[:14]),
		DispatchID: 1,
		Actor: gatewayapi.MessageActor{
			Type:    gatewayapi.EventTrailActorTypeUser,
			Id:      "author",
			Name:    "Author",
			Version: 1,
		},
		Delivery: gatewayapi.OpencodeSessionInboxDeliveryQueue,
	}
	in.Content.Text = "local prompt"
	in.Content.Model.ProviderID = "lab"
	in.Content.Model.ModelID = "test"
	return in
}

type reservationFault struct {
	coordination.LeaseInterface
	after func()
	stale bool
}

func (f *reservationFault) Leases(string) coordination.LeaseInterface { return f }

func (f *reservationFault) Get(ctx context.Context, name string, opts metav1.GetOptions) (*coordinationv1.Lease, error) {
	if f.stale {
		f.stale = false
		return nil, apierrors.NewNotFound(coordinationv1.Resource("leases"), name)
	}
	return f.LeaseInterface.Get(ctx, name, opts)
}

func (f *reservationFault) reply(l *coordinationv1.Lease, err error) (*coordinationv1.Lease, error) {
	if f.after != nil {
		f.after()
		f.after = nil
		return nil, io.ErrUnexpectedEOF
	}
	return l, err
}

func (f *reservationFault) Create(ctx context.Context, l *coordinationv1.Lease, opts metav1.CreateOptions) (*coordinationv1.Lease, error) {
	return f.reply(f.LeaseInterface.Create(ctx, l, opts))
}

func (f *reservationFault) Update(ctx context.Context, l *coordinationv1.Lease, opts metav1.UpdateOptions) (*coordinationv1.Lease, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f.reply(f.LeaseInterface.Update(ctx, l, opts))
}

type lostReservationCase struct {
	name                string
	update, stop, issue bool
}

func TestLostReservationReply(t *testing.T) {
	tests := []lostReservationCase{
		{name: "create"},
		{name: "update", update: true},
		{name: "Stop", stop: true},
		{name: "issue", issue: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lab, in := newStopLab(t), input()
			if tc.update {
				lab.admit(input())
				in.DispatchID++
			}
			if tc.issue {
				lab.prompts.failSelection.Store(true)
				if _, err := lab.runtime().Admit(t.Context(), in); err == nil {
					t.Fatal("expected selection failure before issue")
				}
			}
			want := lab.prompts.sent.Load()
			local := lab.runtime()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			local.Leases = &reservationFault{
				LeaseInterface: local.Leases.Leases(in.Namespace),
				after: func() {
					cancel()
					if tc.stop {
						_, err := lab.runtime().Close(t.Context(), in.Target, in.DispatchID)
						if err != nil {
							t.Fatal(err)
						}
					}
				},
			}
			if _, err := local.Admit(ctx, in); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("lost reservation: %v", err)
			}
			if lab.prompts.sent.Load() != want {
				t.Fatal("unconfirmed reservation sent a prompt")
			}
			switch {
			case tc.stop:
				_, err := lab.runtime().Admit(t.Context(), in)
				if !errors.Is(err, agentexec.ErrHeld) {
					t.Fatalf("delayed admission after Stop: %v", err)
				}
			default:
				lab.admit(in)
				lab.admit(in)
				want++
			}
			if got := lab.prompts.sent.Load(); got != want {
				t.Fatalf("prompts = %d, want %d", got, want)
			}
		})
	}
}

// TestLocalWakeAndConcurrentAdmission exercises admission without a control plane.
func TestLocalWakeAndConcurrentAdmission(t *testing.T) {
	ctx := t.Context()
	in := input()
	lab := newStopLab(t)
	started, finish := make(chan struct{}), make(chan struct{})
	lab.prompts.during = func() {
		if lab.prompts.sent.Load() == 1 {
			close(started)
			<-finish
		}
	}
	activity := &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{
			Name:      in.Agent + api.AgentActivityLeaseSuffix,
			Namespace: in.Namespace,
		},
	}
	if err := lab.client.Create(ctx, activity); err != nil {
		t.Fatal(err)
	}
	first := lab.runtime()
	if err := first.Wake(ctx, in.Namespace, in.Agent, false); err != nil {
		t.Fatal(err)
	}
	leases := first.Leases.Leases(in.Namespace)
	renewed, err := leases.Get(ctx, activity.Name, metav1.GetOptions{})
	if err != nil || renewed.Spec.RenewTime == nil {
		t.Fatalf("activity was not renewed: %v", err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		if status, err := first.Admit(ctx, in); status != 200 || err != nil {
			t.Errorf("first admission: %d %v", status, err)
		}
	})
	defer func() { close(finish); wg.Wait() }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("prompt never reached OpenCode")
	}
	// A losing replica that misses the AlreadyExists reply cannot reopen
	// the winner's pending reservation, even for the very same dispatch.
	loser := lab.runtime()
	loser.Leases = &reservationFault{LeaseInterface: leases, stale: true, after: func() {}}
	if _, err := loser.Admit(ctx, in); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("lost conflict reply: %v", err)
	}
	second := lab.runtime()
	var retries sync.WaitGroup
	for range 32 {
		retries.Go(func() {
			if _, err := second.Admit(ctx, in); !errors.Is(err, agentexec.ErrUncertain) {
				t.Errorf("empty inbox: %v", err)
			}
		})
	}
	retries.Wait()
	changed := in
	changed.Content.Text = "changed"
	if _, err := second.Admit(ctx, changed); !errors.Is(err, agentexec.ErrConflict) {
		t.Fatalf("content mismatch: %v", err)
	}
	changed = in
	changed.Actor.Id = "another"
	if _, err := second.Admit(ctx, changed); !errors.Is(err, agentexec.ErrConflict) {
		t.Fatalf("actor mismatch: %v", err)
	}
	changed = in
	changed.WorkspaceID = "unrelated"
	if _, err := second.Admit(ctx, changed); !errors.Is(err, agentexec.ErrConflict) {
		t.Fatalf("workspace mismatch: %v", err)
	}
	changed = in
	changed.Generation++
	if _, err := second.Admit(ctx, changed); !errors.Is(err, agentexec.ErrConflict) {
		t.Fatalf("generation mismatch: %v", err)
	}
	next := input()
	next.DispatchID++
	if _, err := second.Admit(ctx, next); !errors.Is(err, agentexec.ErrUncertain) {
		t.Fatalf("advanced past unresolved prompt: %v", err)
	}
	item := gatewayapi.OpencodeSessionInboxUser{
		Id:        in.MessageID,
		SessionID: in.Session,
		Type:      "user",
		Delivery:  in.Delivery,
	}
	item.Payload.Text = in.Content.Text
	item.Payload.Metadata = &map[string]any{agentexec.InputKey: in.ID.String()}
	lab.prompts.inbox.Store(&item)
	if _, err := second.Admit(ctx, in); !errors.Is(err, agentexec.ErrUncertain) {
		t.Fatalf("unattributed inbox item: %v", err)
	}
	matched := item
	matched.Payload.Metadata = &map[string]any{
		agentexec.InputKey: in.ID.String(),
		agentexec.ActorKey: in.Actor,
	}
	lab.prompts.inbox.Store(&matched)
	lab.admit(in)
	lab.prompts.inbox.Store(nil)
	lab.admit(in)
	other := next
	other.Session = "ses_other"
	if status, err := second.Admit(ctx, other); status != 200 || err != nil {
		t.Fatalf("unrelated conversation: %d %v", status, err)
	}
	if status, err := first.Admit(ctx, other); status != 200 || err != nil {
		t.Fatalf("lost acknowledgement: %d %v", status, err)
	}
	if lab.prompts.sent.Load() != 2 {
		t.Fatalf("managed dispatches = %d", lab.prompts.sent.Load())
	}
}

// TestHoldBeforeDispatch covers Stop between queue reservation and local admission.
func TestHoldBeforeDispatch(t *testing.T) {
	lab := newStopLab(t)
	in := input()
	if _, err := lab.runtime().Hold(t.Context(), in); !errors.Is(err, agentexec.ErrHeld) {
		t.Fatal(err)
	}
	_, err := lab.runtime().Admit(t.Context(), in)
	if !errors.Is(err, agentexec.ErrHeld) {
		t.Fatal(err)
	}
	if lab.prompts.sent.Load() != 0 {
		t.Fatal("held prompt reached OpenCode")
	}
}

// TestTransientSelectionFailure retries only the work known to precede delivery.
func TestTransientSelectionFailure(t *testing.T) {
	lab, in := newStopLab(t), input()
	lab.prompts.failSelection.Store(true)
	if _, err := lab.runtime().Admit(t.Context(), in); err == nil {
		t.Fatal("failed selection reported successful admission")
	}
	lab.admit(in)
	lab.admit(in)
	if lab.prompts.sent.Load() != 1 {
		t.Fatalf("managed dispatches = %d", lab.prompts.sent.Load())
	}
}

func TestCanceledSelection(t *testing.T) {
	lab, in := newStopLab(t), input()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lab.prompts.cancelSelection = cancel
	local := lab.runtime()
	local.Leases = &reservationFault{LeaseInterface: local.Leases.Leases(in.Namespace)}
	if _, err := local.Admit(ctx, in); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted selection: %v", err)
	}
	lab.admit(in)
	lab.admit(in)
	if lab.prompts.sent.Load() != 1 {
		t.Fatalf("managed dispatches = %d", lab.prompts.sent.Load())
	}
}

// TestConcurrentQueueHead races several replicas on the same existing record.
func TestConcurrentQueueHead(t *testing.T) {
	lab := newStopLab(t)
	first := input()
	lab.admit(first)
	next := input()
	next.DispatchID++
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			_, err := lab.runtime().Admit(t.Context(), next)
			if err != nil && !errors.Is(err, agentexec.ErrUncertain) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	lab.admit(next)
	if _, err := lab.runtime().Admit(t.Context(), first); !errors.Is(err, agentexec.ErrConflict) {
		t.Fatal("stale dispatch was not fenced")
	}
	if got := lab.prompts.sent.Load(); got != 2 {
		t.Fatalf("managed dispatches = %d", got)
	}
}

func TestStepInputBinding(t *testing.T) {
	lab, in := newStopLab(t), input()
	lab.admit(in)
	scope := in.Target
	scope.Generation = 0
	got, err := lab.runtime().StepInput(t.Context(), scope, in.ID, true)
	recovered := got.Target == in.Target && got.DispatchID == in.DispatchID
	if err != nil || !recovered || got.Actor.Id != in.Actor.Id {
		t.Fatalf("recovered input = %+v, %v", got, err)
	}
	mutations := []func(*agentexec.Target){
		func(target *agentexec.Target) { target.AgentUID = "replacement" },
		func(target *agentexec.Target) { target.Agent = "other" },
		func(target *agentexec.Target) { target.Session = "ses_other" },
		func(target *agentexec.Target) { target.WorkspaceID = "other" },
		func(target *agentexec.Target) { target.Namespace = "other" },
	}
	for _, mutate := range mutations {
		other := scope
		mutate(&other)
		_, err := lab.runtime().StepInput(t.Context(), other, in.ID, false)
		if !errors.Is(err, agentexec.ErrConflict) {
			t.Fatalf("wrong scope %+v: %v", other, err)
		}
	}
	_, err = lab.runtime().StepInput(t.Context(), scope, uuid.New(), true)
	if !errors.Is(err, agentexec.ErrConflict) {
		t.Fatalf("unknown input = %v", err)
	}
	_, err = lab.runtime().Close(t.Context(), in.Target, in.DispatchID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = lab.runtime().StepInput(t.Context(), scope, in.ID, true)
	if !errors.Is(err, agentexec.ErrClosed) {
		t.Fatalf("closed input = %v", err)
	}
}

func TestPlanCannotStartSteps(t *testing.T) {
	lab, in := newStopLab(t), input()
	in.Content.Agent = new("plan")
	lab.admit(in)
	if _, err := lab.runtime().StepInput(t.Context(), in.Target, in.ID, false); err != nil {
		t.Fatal(err)
	}
	_, err := lab.runtime().StepInput(t.Context(), in.Target, in.ID, true)
	if !errors.Is(err, agentexec.ErrConflict) {
		t.Fatalf("plan write = %v", err)
	}
}

// leaseReads reports each Lease read, and fails it if fail is set.
type leaseReads struct {
	coordination.LeasesGetter
	coordination.LeaseInterface
	done chan struct{}
	fail error
}

func (l leaseReads) Leases(namespace string) coordination.LeaseInterface {
	l.LeaseInterface = l.LeasesGetter.Leases(namespace)
	return l
}

func (l leaseReads) Get(ctx context.Context, name string, opts metav1.GetOptions) (*coordinationv1.Lease, error) {
	lease, err := l.LeaseInterface.Get(ctx, name, opts)
	select {
	case l.done <- struct{}{}:
	default:
	}
	if l.fail != nil {
		return nil, l.fail
	}
	return lease, err
}

// afterRead runs change once the first Lease read has finished and before the
// reservation, however the reads are ordered.
func afterRead(t *testing.T, lab *stopLab, change func()) agentexec.Local {
	t.Helper()
	local := lab.runtime()
	reads := leaseReads{LeasesGetter: local.Leases, done: make(chan struct{}, 1)}
	local.Leases = reads
	open := local.Open
	local.Open = func(ctx context.Context, target agentexec.Target) (gatewayapi.ClientWithResponsesInterface, error) {
		select {
		case <-reads.done:
			change()
		case <-time.After(5 * time.Second):
			t.Error("the Lease read waited for the agent")
		}
		return open(ctx, target)
	}
	return local
}

// A Stop that lands after the Lease was read must still win over the prompt.
func TestStopBetweenLeaseReadAndReservation(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"first message", "later message"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lab, in := newStopLab(t), input()
			if name == "later message" {
				lab.admit(input())
				in.DispatchID++
			}
			sent := lab.prompts.sent.Load()
			local := afterRead(t, lab, func() {
				settled, err := lab.runtime().Close(t.Context(), in.Target, in.DispatchID)
				if !settled || err != nil {
					t.Errorf("close = %v %v", settled, err)
				}
			})
			if _, err := local.Admit(t.Context(), in); !errors.Is(err, agentexec.ErrHeld) {
				t.Fatalf("admission after Stop: %v", err)
			}
			if lab.prompts.sent.Load() != sent {
				t.Fatal("a stopped message reached the agent")
			}
		})
	}
}

// A newer dispatch that lands after the Lease was read must fence the older one.
func TestDispatchBetweenLeaseReadAndReservation(t *testing.T) {
	t.Parallel()
	lab, in := newStopLab(t), input()
	lab.admit(input())
	in.DispatchID = 2
	newer := input()
	newer.DispatchID = 3
	local := afterRead(t, lab, func() { lab.admit(newer) })
	if _, err := local.Admit(t.Context(), in); !errors.Is(err, agentexec.ErrConflict) {
		t.Fatalf("obsolete dispatch: %v", err)
	}
	if sent := lab.prompts.sent.Load(); sent != 2 {
		t.Fatalf("sent %d prompts, want the first and the newer one", sent)
	}
}

// Retries of one dispatch that overlap must still send one prompt.
func TestSameDispatchBetweenLeaseReadAndReservation(t *testing.T) {
	t.Parallel()
	lab, in := newStopLab(t), input()
	local := afterRead(t, lab, func() { lab.admit(in) })
	if status, err := local.Admit(t.Context(), in); status != 200 || err != nil {
		t.Fatalf("overlapping retry: %d %v", status, err)
	}
	if sent := lab.prompts.sent.Load(); sent != 1 {
		t.Fatalf("sent %d prompts for one dispatch", sent)
	}
}

// A caller verifies the target while Dispatch reads. A refusal must leave the
// conversation and the agent untouched, and must win over any other error.
func TestDispatchWaitsForVerification(t *testing.T) {
	t.Parallel()
	refused := errors.New("refused")
	for _, hold := range []bool{false, true} {
		t.Run(map[bool]string{false: "admit", true: "hold"}[hold], func(t *testing.T) {
			t.Parallel()
			lab, in := newStopLab(t), input()
			var sessionReads atomic.Int32
			lab.prompts.reading = func() { sessionReads.Add(1) }
			local := lab.runtime()
			reads := leaseReads{LeasesGetter: local.Leases, done: make(chan struct{}, 1)}
			local.Leases = reads
			_, err := local.Dispatch(t.Context(), in, hold, func() error {
				select {
				case <-reads.done:
				case <-time.After(5 * time.Second):
					t.Error("the reads waited for verification")
				}
				return refused
			})
			if !errors.Is(err, refused) {
				t.Fatalf("dispatch = %v", err)
			}
			if lab.prompts.sent.Load()+lab.prompts.switches.Load()+sessionReads.Load() != 0 {
				t.Fatal("a refused dispatch reached the agent")
			}
			// An unrecorded refusal leaves the dispatch free to admit.
			lab.admit(in)
			in.Actor.Id = ""
			_, err = local.Dispatch(t.Context(), in, hold, func() error { return refused })
			if !errors.Is(err, refused) {
				t.Fatalf("an invalid input hid the refusal: %v", err)
			}
		})
	}
}

func TestRestartAfterReservation(t *testing.T) {
	lab, in := newStopLab(t), input()
	local := lab.runtime()
	local.Leases = &reservationFault{
		LeaseInterface: local.Leases.Leases(in.Namespace),
		after:          func() { panic("worker stopped") },
	}
	func() {
		defer func() {
			if recover() != "worker stopped" {
				t.Fatal("did not stop at reservation")
			}
		}()
		local.Admit(t.Context(), in)
	}()
	lab.admit(in)
	lab.admit(in)
	next := input()
	next.DispatchID++
	lab.admit(next)
	if got := lab.prompts.sent.Load(); got != 2 {
		t.Fatalf("sent %d prompts for two dispatches", got)
	}
}
