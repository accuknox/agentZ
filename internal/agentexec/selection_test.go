package agentexec_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coordination "k8s.io/client-go/kubernetes/typed/coordination/v1"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

type selectionCase struct {
	name           string
	session        *gatewayapi.OpencodeSessionInfo
	variant, agent *string
	switches       int32
}

// A message switches the model and agent unless the session already uses them.
func TestSelectionSkipsCurrentModelAndAgent(t *testing.T) {
	t.Parallel()
	model := func(provider, id string, variant *string) *gatewayapi.OpencodeModelRef {
		return &gatewayapi.OpencodeModelRef{ProviderID: provider, Id: id, Variant: variant}
	}
	cases := []selectionCase{
		{
			name: "same",
			session: &gatewayapi.OpencodeSessionInfo{
				Model: model("lab", "test", new("default")),
				Agent: new("build"),
			},
			agent: new("build"),
		},
		{
			name:    "same variant",
			session: &gatewayapi.OpencodeSessionInfo{Model: model("lab", "test", new("high"))},
			variant: new("high"),
		},
		{
			name: "no agent wanted",
			session: &gatewayapi.OpencodeSessionInfo{
				Model: model("lab", "test", nil),
				Agent: new("plan"),
			},
		},
		{name: "unreadable", agent: new("build"), switches: 2},
		{
			name:     "new session",
			session:  &gatewayapi.OpencodeSessionInfo{},
			agent:    new("build"),
			switches: 2,
		},
		{
			name:     "other model",
			session:  &gatewayapi.OpencodeSessionInfo{Model: model("lab", "other", nil)},
			switches: 1,
		},
		{
			name:     "other provider",
			session:  &gatewayapi.OpencodeSessionInfo{Model: model("other", "test", nil)},
			switches: 1,
		},
		{
			name:     "variant cleared",
			session:  &gatewayapi.OpencodeSessionInfo{Model: model("lab", "test", new("high"))},
			switches: 1,
		},
		{
			name: "other agent",
			session: &gatewayapi.OpencodeSessionInfo{
				Model: model("lab", "test", nil),
				Agent: new("plan"),
			},
			agent:    new("build"),
			switches: 2,
		},
		{
			name:     "agent unknown",
			session:  &gatewayapi.OpencodeSessionInfo{Model: model("lab", "test", nil)},
			agent:    new("build"),
			switches: 2,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			lab, in := newStopLab(t), input()
			lab.prompts.session.Store(tt.session)
			in.Content.Variant, in.Content.Agent = tt.variant, tt.agent
			lab.admit(in)
			if got := lab.prompts.switches.Load(); got != tt.switches {
				t.Errorf("switches = %d, want %d", got, tt.switches)
			}
			if got := lab.prompts.sent.Load(); got != 1 {
				t.Errorf("prompts = %d", got)
			}
		})
	}
}

type heldWrites struct {
	coordination.LeasesGetter
	coordination.LeaseInterface
	before func()
}

func (l heldWrites) Leases(namespace string) coordination.LeaseInterface {
	l.LeaseInterface = l.LeasesGetter.Leases(namespace)
	return l
}

func (l heldWrites) Create(ctx context.Context, lease *coordinationv1.Lease, opts metav1.CreateOptions) (*coordinationv1.Lease, error) {
	l.before()
	return l.LeaseInterface.Create(ctx, lease, opts)
}

func (l heldWrites) Update(ctx context.Context, lease *coordinationv1.Lease, opts metav1.UpdateOptions) (*coordinationv1.Lease, error) {
	l.before()
	return l.LeaseInterface.Update(ctx, lease, opts)
}

// The session is read beside the reservation, but nothing may change it or
// reach the agent until that write succeeds.
func TestSelectionWaitsForReservation(t *testing.T) {
	t.Parallel()
	lab, in := newStopLab(t), input()
	reading := make(chan struct{}, 1)
	lab.prompts.reading = func() { reading <- struct{}{} }
	local := lab.runtime()
	local.Leases = heldWrites{
		LeasesGetter: local.Leases,
		before: sync.OnceFunc(func() {
			select {
			case <-reading:
			case <-time.After(5 * time.Second):
				t.Error("the session read waited for the reservation")
			}
			if _, err := lab.runtime().Close(t.Context(), in.Target, in.DispatchID); err != nil {
				t.Error(err)
			}
		}),
	}
	if _, err := local.Admit(t.Context(), in); !errors.Is(err, agentexec.ErrHeld) {
		t.Fatalf("admission after Stop: %v", err)
	}
	if lab.prompts.switches.Load() != 0 || lab.prompts.sent.Load() != 0 {
		t.Fatal("a refused message changed the session")
	}
}
