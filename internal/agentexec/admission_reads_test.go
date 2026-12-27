package agentexec_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coordination "k8s.io/client-go/kubernetes/typed/coordination/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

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

type failingWorkspace struct {
	ctrlclient.Client
	err error
}

func (c failingWorkspace) Get(ctx context.Context, key ctrlclient.ObjectKey, obj ctrlclient.Object, opts ...ctrlclient.GetOption) error {
	if _, ok := obj.(*api.Workspace); ok && c.err != nil {
		return c.err
	}
	return c.Client.Get(ctx, key, obj, opts...)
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

type admissionErrorCase struct {
	name                          string
	workspace, agent, lease, want error
}

// Reads that finish in any order must refuse for the same reason as before.
func TestAdmissionKeepsErrorPrecedence(t *testing.T) {
	t.Parallel()
	workspace, agent, lease := errors.New("workspace"), errors.New("agent"), errors.New("lease")
	cases := []admissionErrorCase{
		{name: "all", workspace: workspace, agent: agent, lease: lease, want: workspace},
		{name: "agent and lease", agent: agent, lease: lease, want: agent},
		{name: "lease", lease: lease, want: lease},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			lab := newStopLab(t)
			local := lab.runtime()
			local.Resources = failingWorkspace{lab.client, tt.workspace}
			local.Leases = leaseReads{
				LeasesGetter: local.Leases,
				done:         make(chan struct{}, 1),
				fail:         tt.lease,
			}
			open := local.Open
			local.Open = func(ctx context.Context, target agentexec.Target) (gatewayapi.ClientWithResponsesInterface, error) {
				if tt.agent != nil {
					return nil, tt.agent
				}
				return open(ctx, target)
			}
			if _, err := local.Admit(t.Context(), input()); !errors.Is(err, tt.want) {
				t.Fatalf("refused with %v, want %v", err, tt.want)
			}
			if lab.prompts.sent.Load() != 0 {
				t.Fatal("a refused message reached the agent")
			}
		})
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
			if _, dispatch, _, err := lab.runtime().Disposition(t.Context(), in.Target); dispatch != 0 || err != nil {
				t.Fatalf("a refused dispatch was recorded: %d %v", dispatch, err)
			}
			if lab.prompts.sent.Load()+lab.prompts.switches.Load()+sessionReads.Load() != 0 {
				t.Fatal("a refused dispatch reached the agent")
			}
			in.Actor.Id = ""
			if _, err := local.Dispatch(t.Context(), in, hold, func() error { return refused }); !errors.Is(err, refused) {
				t.Fatalf("an invalid input hid the refusal: %v", err)
			}
		})
	}
}
