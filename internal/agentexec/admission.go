package agentexec

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	coordination "k8s.io/client-go/kubernetes/typed/coordination/v1"
	"k8s.io/client-go/util/retry"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Target binds a conversation to a specific agent incarnation and workspace.
type Target struct {
	Namespace, WorkspaceID, Agent, AgentUID, Session string
	Generation                                       int64
}

// Input is the immutable admission request for a reserved queue head.
type Input struct {
	Target
	ID                        uuid.UUID
	MessageID                 string
	DispatchID                int64
	Actor                     gatewayapi.MessageActor
	Delivery                  gatewayapi.OpencodeSessionInboxDelivery
	Content                   gatewayapi.ChatInputContent
	StepIDs, UnprocessedSteps []string
	Synthetic                 bool
	// SessionCreatedAt is when the control plane created the chat, in Unix
	// microseconds. Work started from the turn needs it to deliver back.
	SessionCreatedAt int64 `json:",omitempty"`
}

var (
	// ErrConflict rejects identity reuse or an obsolete dispatch.
	ErrConflict = errors.New("input does not match the reserved dispatch")
	// ErrUncertain leaves a reservation pending until there is positive evidence.
	ErrUncertain = errors.New("agent admission is uncertain")
	// ErrHeld identifies a reservation stopped before issue.
	ErrHeld = errors.New("dispatch held by Stop")
)

const turnAnnotation = "agentz.accuknox.com/turn"

// Each reservation gets an increasing dispatch ID, including a steer that
// overtakes an older draft. A settled receipt fences all earlier dispatches.
type turn struct {
	Target
	DispatchID       int64
	InputID          uuid.UUID
	AttemptID        uuid.UUID // Only set when a replica claims the right to send.
	MessageID        string
	ActorID          string
	Participant      bool
	Plan             bool
	Digest           string
	Status           int
	Held             bool
	SessionCreatedAt int64 `json:",omitempty"`
}

func (t turn) pending() bool { return t.Status == 0 && !t.Held }

// raced reports a lost race with another writer of the same Lease.
func raced(err error) bool { return apierrors.IsAlreadyExists(err) || apierrors.IsConflict(err) }

func (l Local) client(ctx context.Context, target Target) (gatewayapi.ClientWithResponsesInterface, error) {
	incomplete := target.WorkspaceID == "" || target.Namespace == "" || target.Agent == "" || target.AgentUID == ""
	if incomplete || target.Session == "" || target.Generation < 0 {
		return nil, ErrConflict
	}
	var client gatewayapi.ClientWithResponsesInterface
	var openErr error
	var open sync.WaitGroup
	open.Go(func() { client, openErr = l.Open(ctx, target) })
	workspace := &agentzv1alpha1.Workspace{}
	err := l.Resources.Get(ctx, types.NamespacedName{Name: target.Namespace}, workspace)
	open.Wait()
	if err != nil {
		return nil, err
	}
	matches := workspace.Spec.WorkspaceID == target.WorkspaceID && workspace.Status.Namespace == target.Namespace
	if !matches || !workspace.DeletionTimestamp.IsZero() {
		return nil, ErrConflict
	}
	return client, openErr
}

// Admit issues at most one native prompt. If its reply is lost, only a
// matching inbox entry or delivered message can establish acceptance.
func (l Local) Admit(ctx context.Context, input Input) (int, error) {
	return l.Dispatch(ctx, input, false, func() error { return nil })
}

// Hold wins against an unissued reservation or resolves an already issued one.
func (l Local) Hold(ctx context.Context, input Input) (int, error) {
	return l.Dispatch(ctx, input, true, func() error { return nil })
}

// Dispatch is Admit, or Hold, for a caller still verifying the target. It reads
// meanwhile, but writes and sends nothing before verified returns nil.
func (l Local) Dispatch(ctx context.Context, input Input, hold bool, verified func() error) (int, error) {
	anonymous := input.ID == uuid.Nil || input.Actor.Id == ""
	unnumbered := input.MessageID == "" || input.DispatchID <= 0
	if anonymous || unnumbered {
		return 0, cmp.Or(verified(), ErrConflict)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	leases := l.Leases.Leases(input.Namespace)
	fresh := turnLease(input.Target)
	var existing *coordinationv1.Lease
	var readErr error
	var read sync.WaitGroup
	read.Go(func() { existing, readErr = leases.Get(ctx, fresh.Name, metav1.GetOptions{}) })
	client, err := l.client(ctx, input.Target)
	read.Wait()
	if err := verified(); err != nil {
		return 0, err
	}
	if err != nil {
		return 0, err
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return 0, err
	}
	desired := turn{
		Target:           input.Target,
		DispatchID:       input.DispatchID,
		InputID:          input.ID,
		MessageID:        input.MessageID,
		ActorID:          input.Actor.Id,
		Participant:      input.Actor.Type == gatewayapi.EventTrailActorTypeUser && (!input.Synthetic || len(input.StepIDs) > 0),
		Plan:             input.Content.Agent != nil && *input.Content.Agent == "plan",
		Digest:           fmt.Sprintf("%x", sha256.Sum256(raw)),
		SessionCreatedAt: input.SessionCreatedAt,
	}
	var lease *coordinationv1.Lease
	var current turn
	var selected chan bool
	reread := false
	err = retry.OnError(retry.DefaultRetry, raced, func() error {
		if reread {
			existing, readErr = leases.Get(ctx, fresh.Name, metav1.GetOptions{})
		}
		reread = true
		err := readErr
		create := apierrors.IsNotFound(err)
		if err != nil && !create {
			return err
		}
		if create {
			existing = fresh.DeepCopy()
		}
		var write bool
		current, write, err = desired.reserve(existing, hold)
		if err != nil {
			return err
		}
		if current.pending() && current.AttemptID == uuid.Nil && !input.Synthetic {
			// The Lease shows every earlier dispatch settled, so none can
			// still change the selection.
			result := make(chan bool, 1)
			selected = result
			go func() { result <- input.selected(ctx, client) }()
		}
		if !write {
			lease = existing
			return nil
		}
		if err := writeTurn(existing, current); err != nil {
			return err
		}
		if create {
			lease, err = leases.Create(ctx, existing, metav1.CreateOptions{})
			return err
		}
		lease, err = leases.Update(ctx, existing, metav1.UpdateOptions{})
		return err
	})
	switch {
	case err != nil:
		return 0, err
	case current.Held:
		return 0, ErrHeld
	case current.Status != 0:
		return current.Status, nil
	case current.AttemptID != uuid.Nil:
		if err := input.resolve(ctx, client); err != nil {
			return 0, err
		}
		current.Status = http.StatusOK
	default:
		if !input.Synthetic && !<-selected {
			current.Status, err = input.selectModel(ctx, client)
			if err != nil {
				return 0, err
			}
		}
		// Only the replica that closes selection on this exact Lease version
		// may send. Until then a restart can safely resume or Stop the turn.
		current.AttemptID = uuid.New()
		if err := writeTurn(lease, current); err != nil {
			return 0, err
		}
		lease, err = leases.Update(ctx, lease, metav1.UpdateOptions{})
		if raced(err) {
			return 0, ErrUncertain
		}
		if current.Status != 0 {
			return current.Status, err
		}
		if err := cmp.Or(err, ctx.Err()); err != nil {
			// A lost update reply can leave our attempt marked as issued.
			// Only this caller knows it never sent the prompt.
			recoverCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_ = current.record(recoverCtx, leases, nil)
			return 0, err
		}
		current.Status, err = input.send(ctx, client)
		if err != nil {
			return 0, err
		}
	}
	if err := current.record(ctx, leases, lease); err != nil {
		return 0, err
	}
	return current.Status, nil
}

// A concurrent step registration or Stop may have changed the same Lease.
func (current turn) record(ctx context.Context, leases coordination.LeaseInterface, lease *coordinationv1.Lease) error {
	attempt := current.AttemptID
	if current.pending() {
		// No prompt was sent. Reopen only the attempt we claimed.
		current.AttemptID = uuid.Nil
	}
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		if lease == nil {
			latest, err := leases.Get(ctx, turnLease(current.Target).Name, metav1.GetOptions{})
			if err != nil {
				return err
			}
			lease = latest
		}
		prior, err := readTurn(lease)
		if err != nil {
			return err
		}
		redispatched := prior.DispatchID != current.DispatchID || prior.AttemptID != attempt
		if prior.Digest != current.Digest || redispatched {
			return ErrConflict
		}
		if !prior.pending() {
			if prior.Status != current.Status {
				return ErrConflict
			}
			return nil
		}
		if err := writeTurn(lease, current); err != nil {
			return err
		}
		_, err = leases.Update(ctx, lease, metav1.UpdateOptions{})
		lease = nil
		return err
	})
}

func (t turn) reserve(lease *coordinationv1.Lease, hold bool) (turn, bool, error) {
	prior, err := readTurn(lease)
	if err != nil {
		return turn{}, false, err
	}
	if prior.DispatchID != 0 {
		switch {
		case prior.Target != t.Target || prior.DispatchID > t.DispatchID:
			return turn{}, false, ErrConflict
		case prior.DispatchID == t.DispatchID:
			if prior.Digest != t.Digest {
				return turn{}, false, ErrConflict
			}
			if !prior.pending() || prior.AttemptID != uuid.Nil {
				return prior, false, nil
			}
		case prior.pending():
			return turn{}, false, ErrUncertain
		case prior.Status == http.StatusOK && prior.InputID == t.InputID:
			return turn{}, false, ErrConflict
		}
	}
	closed, err := readClosure(lease)
	if err != nil {
		return turn{}, false, err
	}
	if !hold && t.DispatchID > closed.Through && closed.InterruptUntil > time.Now().UnixMilli() {
		return turn{}, false, ErrUncertain
	}
	t.Held = hold || closed.Through >= t.DispatchID
	return t, t.Held || prior.DispatchID != t.DispatchID, nil
}

// turnLease names the durable record of a conversation. Dispatches, step
// registrations and closure all contend on its resource version.
func turnLease(target Target) *coordinationv1.Lease {
	key := sha256.Sum256([]byte(target.AgentUID + "\x00" + target.Session))
	return &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{
			Name:      fmt.Sprintf("turn-%x", key[:24]),
			Namespace: target.Namespace,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
				Kind:       "Agent",
				Name:       target.Agent,
				UID:        types.UID(target.AgentUID),
			}},
		},
	}
}

// readTurn reads the latest dispatch. It is zero before the first one.
func readTurn(lease *coordinationv1.Lease) (turn, error) {
	var t turn
	if !lease.DeletionTimestamp.IsZero() {
		return t, ErrConflict
	}
	raw, ok := lease.Annotations[turnAnnotation]
	if !ok {
		return t, nil
	}
	err := json.Unmarshal([]byte(raw), &t)
	if err == nil && (t.DispatchID <= 0 || t.Digest == "") {
		return t, ErrConflict
	}
	return t, err
}

func writeTurn(lease *coordinationv1.Lease, t turn) error {
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	metav1.SetMetaDataAnnotation(&lease.ObjectMeta, turnAnnotation, string(raw))
	return nil
}

// StepInput resolves the originating participant on the target. The caller
// supplies the Agent incarnation and session. Only the Lease supplies the
// generation, dispatch, mode and actor.
func (l Local) StepInput(ctx context.Context, scope Target, id uuid.UUID, write bool) (Input, error) {
	lease, err := l.Leases.Leases(scope.Namespace).Get(ctx, turnLease(scope).Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return Input{}, ErrConflict
	}
	if err != nil {
		return Input{}, err
	}
	t, err := readTurn(lease)
	if err != nil {
		return Input{}, err
	}
	scope.Generation = t.Generation
	bound := t.Target == scope && id != uuid.Nil && t.InputID == id && t.ActorID != ""
	admitted := t.Participant && t.AttemptID != uuid.Nil && (t.pending() || t.Status == http.StatusOK)
	if !bound || !admitted || write && t.Plan {
		return Input{}, ErrConflict
	}
	c, err := readClosure(lease)
	if err != nil {
		return Input{}, err
	}
	if c.Through >= t.DispatchID {
		return Input{}, ErrClosed
	}
	return Input{
		Target:           scope,
		DispatchID:       t.DispatchID,
		ID:               id,
		Actor:            gatewayapi.MessageActor{Id: t.ActorID},
		SessionCreatedAt: t.SessionCreatedAt,
	}, nil
}
