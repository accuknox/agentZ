package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	db "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type projectedGrant struct {
	row    db.GatewayListDelegationGrantsRow
	access *pb.DelegationAccess
}

func (s *Service) projectGrants(ctx context.Context, grants []db.GatewayListDelegationGrantsRow) error {
	grouped := map[string][]projectedGrant{}
	for _, row := range grants {
		g := row.DelegationGrant
		live, err := s.db.queries.GatewayGetDelegationGrant(ctx, db.GatewayGetDelegationGrantParams{
			ID:       g.ID,
			ClientID: g.ClientID,
			UserID:   g.UserID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		var selection gatewayapi.DelegationCatalog
		if json.Unmarshal(live.DelegationGrant.Selection, &selection) != nil {
			continue
		}
		a, err := delegationAccess(live, selection)
		if err != nil || len(a.Workspaces) == 0 {
			continue
		}
		row.DelegationGrant = live.DelegationGrant
		target := a.Workspaces[0].InstallationId
		grouped[target] = append(grouped[target], projectedGrant{row: row, access: a})
	}
	var calls errgroup.Group
	calls.SetLimit(5)
	calls.Go(func() error {
		projected, err := s.listProjected(ctx)
		if err != nil {
			return err
		}
		for _, g := range grouped[""] {
			s.applyGrant(ctx, projected, g)
		}
		return s.pruneGrants(ctx, projected)
	})
	if s.clusters != nil {
		workers, err := s.db.queries.GatewayDelegationWorkers(ctx)
		if err != nil {
			return errors.Join(err, calls.Wait())
		}
		for _, worker := range workers {
			calls.Go(func() error {
				owner := &pb.WorkspaceRef{
					OrganizationId: worker.OrganizationID,
					InstallationId: worker.InstallationID.String(),
				}
				remote := pb.NewDelegationsClient(s.clusters.Conn(worker.InstallationID))
				allowed, err := s.claudeSubscriptionAllowed(ctx, owner.OrganizationId)
				if err != nil {
					return err
				}
				snapshot := &pb.DelegationProjection{Owner: owner, AllowClaudeSubscription: allowed}
				return sendGrants(ctx, remote, snapshot, grouped[owner.InstallationId])
			})
		}
	}
	return calls.Wait()
}

func sendGrants(ctx context.Context, remote pb.DelegationsClient, snapshot *pb.DelegationProjection, grants []projectedGrant) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stream, err := remote.Project(ctx)
	if err != nil {
		return err
	}
	if err := stream.Send(snapshot); err != nil {
		return err
	}
	for _, g := range grants {
		if g.row.DelegationGrant.OrganizationID.String != snapshot.Owner.OrganizationId {
			return errors.New("delegation organization mismatch")
		}
		header := &pb.DelegationProjection{
			Access:   g.access,
			AppName:  g.row.AppName,
			ApiKeyId: g.row.ApiKeyID,
		}
		if err := stream.Send(header); err != nil {
			return err
		}
		for data := g.row.DelegationGrant.Selection; len(data) > 0; {
			n := min(len(data), 128<<10)
			if err := stream.Send(&pb.DelegationProjection{SelectionJson: data[:n]}); err != nil {
				return err
			}
			data = data[n:]
		}
	}
	_, err = stream.CloseAndRecv()
	return err
}

// Project replaces the grants this cluster serves with the control plane's snapshot.
func (w *workerDelegations) Project(stream pb.Delegations_ProjectServer) error {
	ctx := stream.Context()
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	owner := first.Owner
	invalid := status.Error(codes.InvalidArgument, "Invalid delegation snapshot")
	if owner.GetInstallationId() == "" || owner.WorkspaceId != "" {
		return invalid
	}
	if _, err := runtime.ReadyScope(ctx, w.kube.live, owner); err != nil {
		return err
	}
	if err := w.projectClaudeSubscription(ctx, owner, first.AllowClaudeSubscription); err != nil {
		return err
	}
	projected, err := w.listProjected(ctx)
	if err != nil {
		return err
	}
	var grant projectedGrant
	for {
		part, err := stream.Recv()
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if part.GetAccess() != nil || errors.Is(err, io.EOF) {
			if grant.access != nil {
				hash := sha256.Sum256(grant.row.DelegationGrant.Selection)
				if !bytes.Equal(hash[:], grant.access.Revision) {
					return invalid
				}
				w.applyGrant(ctx, projected, grant)
			}
			if errors.Is(err, io.EOF) {
				break
			}
			a := part.Access
			if a.GrantId == "" || len(a.Workspaces) == 0 {
				return invalid
			}
			for _, ref := range a.Workspaces {
				sameOwner := ref.OrganizationId == owner.OrganizationId && ref.InstallationId == owner.InstallationId
				if !sameOwner {
					return invalid
				}
			}
			grant = projectedGrant{
				access: a,
				row: db.GatewayListDelegationGrantsRow{
					DelegationGrant: db.DelegationGrant{
						ID:             a.GrantId,
						UserID:         a.UserId,
						ClientID:       a.ClientId,
						OrganizationID: pgtype.Text{String: owner.OrganizationId, Valid: true},
					},
					AgentKind: a.AgentKind,
					AppName:   part.AppName,
					ApiKeyID:  part.ApiKeyId,
				},
			}
			continue
		}
		g := &grant.row.DelegationGrant
		oversized := len(g.Selection)+len(part.SelectionJson) > 512<<10
		if grant.access == nil || len(part.SelectionJson) == 0 || oversized {
			return invalid
		}
		g.Selection = append(g.Selection, part.SelectionJson...)
	}
	if err := w.pruneGrants(ctx, projected); err != nil {
		return err
	}
	return stream.SendAndClose(&emptypb.Empty{})
}

func (s *Service) claudeSubscriptionAllowed(ctx context.Context, org string) (bool, error) {
	var tenant api.Tenant
	key := client.ObjectKey{Name: api.ScopeNamespace(api.ResourceScopeOrganisation, org)}
	if err := s.kube.authorityReader().Get(ctx, key, &tenant); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	return tenant.Spec.OrganizationID == org && tenant.DeletionTimestamp.IsZero() && tenant.Spec.AllowClaudeSubscription, nil
}

// Only the installation controller can change the worker Tenant. The runtime
// records the last confirmed decision on the installation it was sent to.
func (w *workerDelegations) projectClaudeSubscription(ctx context.Context, owner *pb.WorkspaceRef, allowed bool) error {
	var installation api.Installation
	err := w.kube.live.Get(ctx, client.ObjectKey{Name: api.InstallationName}, &installation)
	if err != nil {
		return err
	}
	id := installation.Spec.Identity
	same := id != nil && id.OrganizationID == owner.OrganizationId && id.InstallationID == owner.InstallationId
	if !same || !installation.DeletionTimestamp.IsZero() {
		return status.Error(codes.PermissionDenied, "Installation changed")
	}
	const kind = api.InstallationConditionClaudeSubscription
	if meta.IsStatusConditionTrue(installation.Status.Conditions, kind) == allowed {
		return nil
	}
	patch := client.MergeFromWithOptions(installation.DeepCopy(), client.MergeFromWithOptimisticLock{})
	cond := metav1.Condition{
		Type:               kind,
		ObservedGeneration: installation.Generation,
		Status:             metav1.ConditionFalse,
		Reason:             "Disabled",
		Message:            "Claude subscriptions are disabled",
	}
	if allowed {
		cond.Status, cond.Reason, cond.Message = metav1.ConditionTrue, "Enabled", "Claude subscriptions are enabled"
	}
	installation.Status.SetCondition(cond)
	return w.kube.client.Status().Patch(ctx, &installation, patch)
}

func (s *Service) applyGrant(ctx context.Context, projected grantObjects, g projectedGrant) {
	id := g.row.DelegationGrant.ID
	current := projected[id]
	delete(projected, id)
	if err := s.reconcileGrant(ctx, g, current); err != nil {
		slog.ErrorContext(ctx, "project delegation", "grant", id, "error", err)
	}
}

func (s *Service) pruneGrants(ctx context.Context, projected grantObjects) error {
	for _, objects := range projected {
		if err := s.deleteProjected(ctx, objects); err != nil {
			return err
		}
	}
	return nil
}
