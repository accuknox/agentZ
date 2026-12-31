// Package configuration implements conditional activation and edits on the owning cluster.
package configuration

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

const (
	// ResourceID binds the staged object to its control-plane reservation.
	ResourceID = "agentz.accuknox.com/resource-id"
	// Decision records the last accepted or closed operation with the object.
	Decision = "agentz.accuknox.com/decision"
)

// Revision is an opaque entity tag. ResourceVersion also changes on status writes.
func Revision(obj v1.Object) string {
	annotations := obj.GetAnnotations()
	return RevisionTag{
		ResourceID: annotations[ResourceID],
		UID:        string(obj.GetUID()),
		Generation: obj.GetGeneration(),
		Decision:   annotations[Decision],
	}.String()
}

// RevisionTag identifies an edit across status updates and object recreation.
type RevisionTag struct {
	ResourceID, UID string
	Generation      int64
	Decision        string
}

// String returns the quoted entity tag sent to clients.
func (r RevisionTag) String() string {
	return fmt.Sprintf(`"%s:%s:%d:%s"`, r.ResourceID, r.UID, r.Generation, r.Decision)
}

// ParseRevision accepts an empty UID for a stage awaiting its first cluster report.
func ParseRevision(value string) (RevisionTag, bool) {
	parts := strings.Split(strings.Trim(value, `"`), ":")
	if len(parts) != 4 {
		return RevisionTag{}, false
	}
	generation, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || generation < 1 {
		return RevisionTag{}, false
	}
	return RevisionTag{parts[0], parts[1], generation, parts[3]}, true
}

// Target separates authoritative reads from the manager's cached client.
type Target struct {
	client.Reader
	client.Writer
}

// Staged objects may exist before the control plane has bound a UID.
func Staged(obj v1.Object) bool {
	return obj.GetAnnotations()[stage] != ""
}

// Live reports whether obj is neither staged nor being deleted.
func Live(obj v1.Object) bool {
	return obj.GetDeletionTimestamp().IsZero() && !Staged(obj)
}

const stage = "agentz.accuknox.com/stage"

// Stage creates an inert object or recovers its identity after a lost reply.
func Stage(ctx context.Context, c Target, obj client.Object, change *pb.ConfigurationChange) error {
	incomplete := change.GetResourceId() == "" || change.OperationId == ""
	if incomplete || change.Uid != "" || obj.GetName() != change.Name {
		return status.Error(codes.InvalidArgument, "Invalid reservation")
	}
	a := obj.GetAnnotations()
	if a == nil {
		a = map[string]string{}
	}
	a[ResourceID] = change.ResourceId
	a[stage] = change.OperationId + "." + change.Digest
	obj.SetAnnotations(a)
	err := c.Create(ctx, obj)
	if !apierrors.IsAlreadyExists(err) {
		return err
	}
	if err = c.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
		return err
	}
	current := obj.GetAnnotations()
	marker := change.OperationId + "." + change.Digest
	if current[ResourceID] != change.ResourceId || current[stage] != marker {
		return status.Error(codes.AlreadyExists, "This name is already in use")
	}
	return nil
}

// Delete removes obj as it was last read. One that is already gone is deleted.
func Delete(ctx context.Context, writer client.Writer, obj client.Object, options ...client.DeleteOption) error {
	uid, version := obj.GetUID(), obj.GetResourceVersion()
	options = append(options, client.Preconditions{UID: &uid, ResourceVersion: &version})
	return client.IgnoreNotFound(writer.Delete(ctx, obj, options...))
}

// DiscardStage removes only the inert object reserved for this creation.
// A lost Stage reply leaves the resource ID as the only known identity.
// An activation between the read and delete must win.
func DiscardStage(ctx context.Context, target Target, obj client.Object, change *pb.ConfigurationChange) error {
	if change.GetResourceId() == "" || change.Name == "" || change.Name != obj.GetName() {
		return status.Error(codes.InvalidArgument, "Missing reservation")
	}
	// Decide already read the reservation for bound saves.
	if obj.GetResourceVersion() == "" {
		if err := target.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
			return client.IgnoreNotFound(err)
		}
	}
	if !Staged(obj) || obj.GetAnnotations()[ResourceID] != change.ResourceId {
		return nil
	}
	replaced := string(obj.GetUID()) != change.Uid || obj.GetAnnotations()[stage] != change.OperationId+"."+change.Digest
	if change.Uid != "" && replaced {
		return nil
	}
	return Delete(ctx, target, obj)
}

// Activate makes a staged object live, recording the change that staged it as
// saved. It has no effect on a live object.
func Activate(obj v1.Object) {
	a := obj.GetAnnotations()
	if a[stage] == "" {
		return
	}
	a[Decision] = a[stage]
	delete(a, stage)
	obj.SetAnnotations(a)
}

// Decide commits the effect and its receipt in one update. A nil apply closes
// an uncertain operation against the same predecessor, fencing delayed delivery.
func Decide(ctx context.Context, c Target, obj client.Object, change *pb.ConfigurationChange, apply func() error) error {
	bound := change.GetUid() != "" && change.OperationId != "" && change.Digest != ""
	if !bound || obj.GetName() != change.Name {
		return status.Error(codes.InvalidArgument, "Missing bound identity")
	}
	marker := change.OperationId + "." + change.Digest
	key := client.ObjectKeyFromObject(obj)
	// RetryOnConflict can replace a lost reply (context deadline) with the
	// previous conflict. Only retry the current write's explicit conflict.
	for range retry.DefaultRetry.Steps {
		if err := c.Get(ctx, key, obj); err != nil {
			return err
		}
		a := obj.GetAnnotations()
		replaced := string(obj.GetUID()) != change.Uid || a[ResourceID] != change.ResourceId
		if replaced || !obj.GetDeletionTimestamp().IsZero() {
			return status.Error(codes.Aborted, "The resource has been replaced or deleted")
		}
		if a[Decision] == marker {
			return nil
		}
		closed := a[Decision] == "-"+marker
		if closed || a[Decision] != change.Predecessor || obj.GetGeneration() != change.Generation {
			return status.Error(codes.Aborted, "The configuration changed. Review the latest version before saving again.")
		}
		if a[stage] != "" && a[stage] != marker {
			return status.Error(codes.Aborted, "Activation does not match the reservation")
		}
		if a == nil {
			a = map[string]string{}
			obj.SetAnnotations(a)
		}
		decision := "-" + marker
		if apply != nil {
			if err := apply(); err != nil {
				return err
			}
			decision = marker
			delete(a, stage)
		}
		a[Decision] = decision
		err := c.Update(ctx, obj)
		if apierrors.IsConflict(err) {
			continue
		}
		if err != nil {
			return err
		}
		if apply == nil {
			return status.Error(codes.Aborted, "The save did not take effect. Review your draft and try again.")
		}
		return nil
	}
	return status.Error(codes.Unavailable, "The configuration is busy. Retry to confirm the decision.")
}
