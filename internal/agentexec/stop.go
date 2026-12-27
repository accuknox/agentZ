package agentexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/steps"
	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

var (
	ErrClosed  = errors.New("turn is closed by Stop")
	ErrBacklog = errors.New("conversation has too many unfinished step batches")
)

const (
	closureAnnotation = "agentz.accuknox.com/closure"
	// maxBatches keeps the record well below the Kubernetes annotation limit.
	maxBatches = 512
)

// closure outlives the turns it closes. Dispatch IDs only increase, so a later
// turn never reopens an earlier one.
type closure struct {
	Through        int64   `json:"through,omitempty"`
	InterruptUntil int64   `json:"interruptUntil,omitempty"`
	Batches        []batch `json:"batches,omitempty"`
}

type batch struct {
	Dispatch int64     `json:"dispatch"`
	Name     string    `json:"name"`
	UID      types.UID `json:"uid"`
}

func readClosure(lease *coordinationv1.Lease) (closure, error) {
	var c closure
	if raw, ok := lease.Annotations[closureAnnotation]; ok {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			return closure{}, fmt.Errorf("read closure of %s: %w", lease.Name, err)
		}
	}
	return c, nil
}

func writeClosure(lease *coordinationv1.Lease, c closure) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	metav1.SetMetaDataAnnotation(&lease.ObjectMeta, closureAnnotation, string(raw))
	return nil
}

// Register admits held batches to an open dispatch. Only a registered batch
// may be released. It competes with Stop for the conversation's record, so
// Stop either sees a batch or prevents it from ever starting.
func (l Local) Register(ctx context.Context, target Target, dispatch int64, workflows []*wfv1.Workflow) error {
	leases := l.Leases.Leases(target.Namespace)
	name := turnLease(target).Name
	var settled []batch
	known := false
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		lease, err := leases.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		current, err := readTurn(lease)
		if err != nil {
			return err
		}
		if current.Target != target || dispatch <= 0 || dispatch > current.DispatchID {
			return ErrConflict
		}
		record, err := readClosure(lease)
		if err != nil {
			return err
		}
		if record.Through >= dispatch || current.Held && current.DispatchID == dispatch {
			return ErrClosed
		}
		if !known {
			settled, err = l.settledBatches(ctx, target.Namespace, record.Batches)
			if err != nil {
				return err
			}
			known = true
		}
		record.Batches = slices.DeleteFunc(record.Batches, func(b batch) bool { return slices.Contains(settled, b) })
		for _, wf := range workflows {
			if !slices.ContainsFunc(record.Batches, func(b batch) bool { return b.UID == wf.UID }) {
				record.Batches = append(record.Batches, batch{Dispatch: dispatch, Name: wf.Name, UID: wf.UID})
			}
		}
		if len(record.Batches) > maxBatches {
			return ErrBacklog
		}
		if err := writeClosure(lease, record); err != nil {
			return err
		}
		_, err = leases.Update(ctx, lease, metav1.UpdateOptions{})
		return err
	})
}

func (l Local) settledBatches(ctx context.Context, namespace string, batches []batch) ([]batch, error) {
	var settled []batch
	for _, b := range batches {
		_, done, err := l.batch(ctx, namespace, b)
		if err != nil {
			return nil, err
		}
		if done {
			settled = append(settled, b)
		}
	}
	return settled, nil
}

// batch reads a registered Workflow and whether it has settled. The Workflow
// is nil once it is gone, but its pods can outlive it.
func (l Local) batch(ctx context.Context, namespace string, b batch) (*wfv1.Workflow, bool, error) {
	wf := &wfv1.Workflow{}
	err := l.Resources.Get(ctx, types.NamespacedName{Namespace: namespace, Name: b.Name}, wf)
	if ctrlclient.IgnoreNotFound(err) != nil {
		return nil, false, err
	}
	if err == nil && wf.UID == b.UID {
		return wf, steps.Settled(wf), nil
	}
	var pods corev1.PodList
	err = l.Resources.List(
		ctx, &pods, ctrlclient.InNamespace(namespace),
		ctrlclient.MatchingLabels{agentzv1alpha1.ArgoWorkflowLabel: b.Name},
	)
	return nil, len(pods.Items) == 0, err
}

// Registered reports whether a conversation's batch may be released. It
// returns ErrClosed once Stop closed the batch's turn.
func Registered(ctx context.Context, reader ctrlclient.Reader, run *agentzv1alpha1.StepRun, wf *wfv1.Workflow) (bool, error) {
	owner := metav1.GetControllerOf(run)
	if owner == nil {
		return false, nil
	}
	target := Target{
		Namespace: run.Namespace,
		AgentUID:  string(owner.UID),
		Session:   run.Spec.SessionID,
	}
	lease := &coordinationv1.Lease{}
	key := types.NamespacedName{Namespace: run.Namespace, Name: turnLease(target).Name}
	if err := reader.Get(ctx, key, lease); err != nil {
		return false, ctrlclient.IgnoreNotFound(err)
	}
	if !lease.DeletionTimestamp.IsZero() {
		return false, nil
	}
	record, err := readClosure(lease)
	if err != nil {
		return false, err
	}
	i := slices.IndexFunc(record.Batches, func(b batch) bool { return b.UID == wf.UID })
	if i < 0 {
		return false, nil
	}
	if record.Batches[i].Dispatch <= record.Through {
		return false, ErrClosed
	}
	return true, nil
}

// Close durably ends every dispatch up to and including through, cancels the
// step batches they registered, and reports whether those have settled. It
// needs no running agent. Repeat it until they have.
func (l Local) Close(ctx context.Context, target Target, through int64) (bool, error) {
	batches, err := l.closeTurn(ctx, target, through)
	if err != nil {
		return false, err
	}
	settled := true
	for _, b := range batches {
		if b.Dispatch > through {
			continue
		}
		wf, done, err := l.batch(ctx, target.Namespace, b)
		if err != nil {
			return false, err
		}
		if done || wf == nil {
			settled = settled && done
			continue
		}
		err = steps.Cancel(ctx, l.Resources, wf)
		if ctrlclient.IgnoreNotFound(err) != nil {
			return false, fmt.Errorf("cancel step batch %s: %w", b.Name, err)
		}
		settled = settled && err == nil && steps.Settled(wf)
	}
	return settled, nil
}

func (l Local) closeTurn(ctx context.Context, target Target, through int64) ([]batch, error) {
	leases := l.Leases.Leases(target.Namespace)
	fresh := turnLease(target)
	var batches []batch
	err := retry.OnError(retry.DefaultBackoff, func(err error) bool { return apierrors.IsAlreadyExists(err) || apierrors.IsConflict(err) }, func() error {
		lease, err := leases.Get(ctx, fresh.Name, metav1.GetOptions{})
		create := apierrors.IsNotFound(err)
		if err != nil && !create {
			return err
		}
		if create {
			lease = fresh.DeepCopy()
		}
		current, err := readTurn(lease)
		if err != nil {
			return err
		}
		if through <= 0 || current.DispatchID != 0 && current.Target != target {
			return ErrConflict
		}
		record, err := readClosure(lease)
		if err != nil {
			return err
		}
		batches = record.Batches
		if record.Through >= through {
			return nil
		}
		record.Through = through
		if err := writeClosure(lease, record); err != nil {
			return err
		}
		if create {
			_, err = leases.Create(ctx, lease, metav1.CreateOptions{})
			return err
		}
		_, err = leases.Update(ctx, lease, metav1.UpdateOptions{})
		return err
	})
	return batches, err
}

// Interrupt stops a session's native execution and the background jobs of its
// descendants. OpenCode can resume a turn by itself after a restart, so
// settled is true only when the session, read after the interrupt, has none
// left.
func Interrupt(ctx context.Context, client gatewayapi.ClientWithResponsesInterface, agent, session string) (interrupted, settled bool, err error) {
	response, err := client.SessionInterruptWithResponse(ctx, agent, session, nil)
	if err != nil {
		return false, false, fmt.Errorf("interrupt session: %w", err)
	}
	if response.StatusCode() == http.StatusNotFound {
		return false, false, workflow.ErrSessionNotFound
	}
	if response.JSON200 == nil {
		return false, false, fmt.Errorf("interrupt session returned status %d", response.StatusCode())
	}
	interrupted = response.JSON200.Interrupted
	running := gatewayapi.OpencodeJobStatusRunning
	jobs, err := workflow.SessionJobs(ctx, client, agent, session, &running)
	if err != nil {
		return interrupted, false, err
	}
	for _, job := range jobs {
		canceled, err := client.ExperimentalJobCancelWithResponse(ctx, agent, job.Id)
		if err != nil {
			return interrupted, false, fmt.Errorf("cancel background job %s: %w", job.Id, err)
		}
		if canceled.StatusCode() >= http.StatusBadRequest && canceled.StatusCode() != http.StatusNotFound {
			return interrupted, false, fmt.Errorf("cancel background job %s returned status %d", job.Id, canceled.StatusCode())
		}
	}
	settled, err = workflow.SessionSettled(ctx, client, agent, session)
	return interrupted, settled, err
}

// Disposition returns the durable closure and latest dispatch for this
// incarnation. Local cancellation and gateway repair read the same record.
func (l Local) Disposition(ctx context.Context, target Target) (through, dispatch int64, pending bool, err error) {
	lease, err := l.Leases.Leases(target.Namespace).Get(ctx, turnLease(target).Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, err
	}
	current, err := readTurn(lease)
	if err != nil {
		return 0, 0, false, err
	}
	if current.DispatchID != 0 && current.Target != target {
		return 0, 0, false, ErrConflict
	}
	closed, err := readClosure(lease)
	return closed.Through, current.DispatchID, current.DispatchID != 0 && current.pending(), err
}

// InterruptClosed never interrupts a later turn on a delayed Stop.
func (l Local) InterruptClosed(ctx context.Context, target Target, through int64) (bool, bool, error) {
	// A duplicate repair can still be in flight when the first gateway
	// releases its barrier. Reserve the native interrupt against a later
	// dispatch on the same Lease. A crash leaves only a bounded wait.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	leases := l.Leases.Leases(target.Namespace)
	lease, err := leases.Get(ctx, turnLease(target).Name, metav1.GetOptions{})
	if err != nil {
		return false, false, err
	}
	current, err := readTurn(lease)
	if err != nil {
		return false, false, err
	}
	closed, err := readClosure(lease)
	if err != nil {
		return false, false, err
	}
	if through <= 0 || closed.Through != through || current.DispatchID > through || current.DispatchID != 0 && current.Target != target {
		return false, false, ErrConflict
	}
	if closed.InterruptUntil > time.Now().UnixMilli() {
		return false, false, ErrUncertain
	}
	closed.InterruptUntil = time.Now().Add(10 * time.Second).UnixMilli()
	if err := writeClosure(lease, closed); err != nil {
		return false, false, err
	}
	lease, err = leases.Update(ctx, lease, metav1.UpdateOptions{})
	if err != nil {
		return false, false, err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer stop()
		closed.InterruptUntil = 0
		if writeClosure(lease, closed) == nil {
			// A different version keeps the fence until it expires.
			_, _ = leases.Update(cleanup, lease, metav1.UpdateOptions{})
		}
	}()
	pending := current.DispatchID != 0 && current.pending()
	if err := l.Wake(ctx, target.Namespace, target.Agent, false); err != nil {
		return false, false, err
	}
	native, err := l.client(ctx, target)
	if err != nil {
		return false, false, err
	}
	interrupted, settled, err := Interrupt(ctx, native, target.Agent, target.Session)
	if err != nil {
		return interrupted, false, err
	}
	settled = settled && !pending
	err = visitChildren(ctx, native, target.Agent, target.Session, func(child string) error {
		running, idle, err := Interrupt(ctx, native, target.Agent, child)
		interrupted = interrupted || running
		settled = settled && idle
		return err
	})
	return interrupted, settled && err == nil, err
}

func visitChildren(ctx context.Context, native gatewayapi.ClientWithResponsesInterface, agent, root string, visit func(string) error) error {
	queue := []string{root}
	seen := map[string]bool{root: true}
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]
		params := &gatewayapi.SessionListParams{ParentID: &parent}
		for {
			page, err := native.SessionListWithResponse(ctx, agent, params)
			if err != nil {
				return err
			}
			if page.JSON200 == nil {
				return errors.New("cannot read conversation descendants")
			}
			for _, child := range page.JSON200.Data {
				if child.Id == "" || child.ParentID == nil || *child.ParentID != parent || seen[child.Id] {
					return ErrConflict
				}
				seen[child.Id] = true
				queue = append(queue, child.Id)
				if err := visit(child.Id); err != nil {
					return err
				}
			}
			if len(page.JSON200.Data) == 0 || page.JSON200.Cursor.Next == nil {
				break
			}
			params = &gatewayapi.SessionListParams{Cursor: page.JSON200.Cursor.Next}
		}
	}
	return nil
}

// DeleteSession reads every page before deleting children. Removing a page
// while walking the native cursor could otherwise skip its siblings.
func DeleteSession(ctx context.Context, native gatewayapi.ClientWithResponsesInterface, agent, session string) error {
	var ids []string
	settled := true
	stop := func(id string) error {
		_, idle, err := Interrupt(ctx, native, agent, id)
		if err != nil {
			return err
		}
		settled = settled && idle
		ids = append(ids, id)
		return nil
	}
	err := stop(session)
	if errors.Is(err, workflow.ErrSessionNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := visitChildren(ctx, native, agent, session, stop); err != nil {
		return err
	}
	if !settled {
		return ErrUncertain
	}
	for _, id := range slices.Backward(ids) {
		deleted, err := native.SessionRemoveWithResponse(ctx, agent, id)
		if err != nil {
			return err
		}
		if deleted.StatusCode() != http.StatusNoContent && deleted.StatusCode() != http.StatusNotFound {
			return fmt.Errorf("delete conversation: %s", deleted.Status())
		}
	}
	return nil
}
