package gateway

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type sandboxTarget struct {
	list    func(context.Context, *pb.ListSandboxRequest) (*pb.SandboxPage, error)
	stage   func(context.Context, *pb.SandboxWrite) (*pb.SandboxRecord, error)
	save    func(context.Context, *pb.SandboxWrite) (*pb.SandboxRecord, error)
	resolve func(context.Context, *pb.ConfigurationChange) (*pb.SandboxRecord, error)
	remove  func(context.Context, *pb.ConfigurationChange) (*pb.SandboxDeletion, error)
}

func (s *Service) sandboxTarget(a resourceAccess) (sandboxTarget, error) {
	if a.installationID == "" {
		target := configuration.Target{Reader: s.kube.authorityReader(), Writer: s.kube.client}
		local := runtime.HostedSandboxes(target, a.namespace, a.owner)
		return sandboxTarget{local.List, local.Stage, local.Save, local.Resolve, local.Delete}, nil
	}
	conn, err := s.clusterConn(a.installationID)
	if err != nil {
		return sandboxTarget{}, err
	}
	remote := pb.NewSandboxesClient(conn)
	return sandboxTarget{
		list:    remoteCall(remote.List),
		stage:   remoteCall(remote.Stage),
		save:    remoteCall(remote.Save),
		resolve: remoteCall(remote.Resolve),
		remove:  remoteCall(remote.Delete),
	}, nil
}

func (s *Service) sandboxAccess(ctx context.Context, workspaceID, name string, operation authorization.Operation, nested bool) (resourceAccess, *apiutil.APIError) {
	return s.configurationAccess(ctx, workspaceID, name, operation, nested, s.requireSandboxCreator)
}

func (s *Service) requireSandboxCreator(ctx context.Context, a resourceAccess, name string) *apiutil.APIError {
	sandbox, apiErr := s.readSandbox(ctx, a, name)
	if apiErr != nil {
		return apiErr
	}
	if sandbox.Spec.CreatedByUserID != a.userID {
		return resourceForbidden(errors.New("sandbox creator privilege required"))
	}
	return nil
}

func decodeSandbox(item *pb.SandboxRecord) (api.Sandbox, error) {
	var obj api.Sandbox
	err := decodeConfiguration(item, "", &obj.ObjectMeta, &obj.Spec, &obj.Status)
	return obj, err
}

func (s *Service) readSandbox(ctx context.Context, a resourceAccess, name string) (api.Sandbox, *apiutil.APIError) {
	var obj api.Sandbox
	target, err := s.sandboxTarget(a)
	if err != nil {
		return obj, configurationError(err)
	}
	page, err := target.list(ctx, &pb.ListSandboxRequest{Scope: a.configurationScope(), Name: name})
	if err != nil {
		return obj, configurationError(err)
	}
	if len(page.Items) != 1 || page.Items[0].Name != name {
		return obj, configurationConflict()
	}
	obj, err = decodeSandbox(page.Items[0])
	if err != nil {
		return obj, apiutil.RequestFailed(err)
	}
	return obj, nil
}

func (s *Service) listWorkerSandboxes(ctx context.Context, a resourceAccess, selected map[string]struct{}) ([]gatewayapi.Sandbox, error) {
	target, err := s.sandboxTarget(a)
	if err != nil {
		return nil, err
	}
	req := &pb.ListSandboxRequest{Scope: a.configurationScope()}
	var objects []api.Sandbox
	var users []string
	refs := map[string]bool{}
	for {
		page, err := target.list(ctx, req)
		if err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			if _, ok := selected[item.Name]; selected != nil && !ok {
				continue
			}
			obj, err := decodeSandbox(item)
			if err != nil {
				return nil, err
			}
			users = append(users, obj.Spec.CreatedByUserID, obj.Spec.LastModifiedByUserID)
			objects = append(objects, obj)
			refs[item.Name] = item.Referenced
		}
		if page.NextPageToken == "" {
			break
		}
		if req.PageToken == page.NextPageToken {
			return nil, status.Error(codes.Unavailable, "Sandbox list did not advance")
		}
		req.PageToken = page.NextPageToken
	}
	actors, err := s.resourceActors(ctx, users...)
	if err != nil {
		return nil, err
	}
	result := make([]gatewayapi.Sandbox, 0, len(objects))
	observe := gatewaydb.ObserveConfigurationsParams{
		OrganizationID: a.organizationID,
		InstallationID: a.installationID,
		WorkspaceID:    a.workspaceID,
		Kind:           "Sandbox",
	}
	for _, obj := range objects {
		view := sandboxFromCRD(obj, refs[obj.Name], a, actors)
		result = append(result, view)
		observe.Revisions = append(observe.Revisions, view.Revision)
		observe.States = append(observe.States, string(view.State))
	}
	if len(objects) > 0 {
		err = s.db.queries.ObserveConfigurations(ctx, observe)
	}
	return result, err
}

func (s *Service) sandboxSummaries(w http.ResponseWriter, r *http.Request, a resourceAccess, offset, limit int) {
	rows, err := s.confirmedConfigurations(r.Context(), a, "Sandbox")
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	summaries := make([]gatewayapi.SandboxSummary, len(rows))
	for i, row := range rows {
		summaries[i] = gatewayapi.SandboxSummary{
			Name:        row.Name,
			Revision:    row.Revision,
			State:       row.State,
			ConfirmedAt: row.ConfirmedAt,
		}
	}
	page, next := offsetPage(summaries, offset, limit)
	apiutil.WriteJSON(w, 200, gatewayapi.ListSandboxesResponse{
		Sandboxes:     []gatewayapi.Sandbox{},
		Summaries:     &page,
		NextPageToken: next,
	})
}

func (s *Service) saveSandbox(ctx context.Context, a resourceAccess, name string, id uuid.UUID, revision string, write *pb.SandboxWrite) (gatewayapi.Sandbox, *apiutil.APIError) {
	var zero gatewayapi.Sandbox
	target, err := s.sandboxTarget(a)
	if err != nil {
		return zero, configurationError(err)
	}
	if a.installationID != "" {
		if failure := s.configurationReady(ctx, a); failure != nil {
			return zero, failure
		}
		_, err = target.list(ctx, &pb.ListSandboxRequest{Scope: a.configurationScope(), Name: name})
		if err != nil {
			return zero, configurationError(err)
		}
	}
	action := "edit"
	if revision == "" {
		action = "create"
	}
	row, fresh, apiErr := s.reserveConfiguration(ctx, a, "Sandbox", name, action, id, revision, write)
	if apiErr != nil {
		return zero, apiErr
	}
	calls := configurationWriter[*pb.SandboxRecord]{
		stage:   withChange(write, &write.Change, target.stage),
		save:    withChange(write, &write.Change, target.save),
		resolve: target.resolve,
	}
	row, item, apiErr := submitConfiguration(ctx, s, a, row, fresh, calls)
	if apiErr != nil {
		return zero, apiErr
	}
	return s.savedSandbox(ctx, a, row, item)
}

func (s *Service) savedSandbox(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange, item *pb.SandboxRecord) (gatewayapi.Sandbox, *apiutil.APIError) {
	var zero gatewayapi.Sandbox
	if !confirms(item, row) {
		return zero, configurationConflict()
	}
	obj, err := decodeSandbox(item)
	if err != nil {
		return zero, apiutil.RequestFailed(err)
	}
	actors, err := s.resourceActors(ctx, obj.Spec.CreatedByUserID, obj.Spec.LastModifiedByUserID)
	if err != nil {
		return zero, apiutil.RequestFailed(err)
	}
	view := sandboxFromCRD(obj, item.Referenced, a, actors)
	return view, s.settleConfiguration(ctx, a, row, "saved", view.Revision, string(view.State))
}

func (s *Service) removeSandbox(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	if row.Outcome == "deleted" {
		return nil
	}
	target, err := s.sandboxTarget(a)
	if err != nil {
		return configurationError(err)
	}
	deletion, err := target.remove(ctx, configurationChange(a, row))
	if err != nil {
		return s.failedConfiguration(ctx, row, err)
	}
	if !deletion.Complete {
		return configurationError(status.Error(codes.Unavailable, "Cleaning up sandbox"))
	}
	return s.settleConfiguration(ctx, a, row, "deleted", "", "")
}

func (s *Service) repairSandbox(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	a.eventTarget = gatewaydb.EventTrailTargetSandbox
	switch row.Action {
	case "delete":
		a.operation = authorization.OperationDeleteSandbox
		return s.removeSandbox(ctx, a, row)
	case "create":
		a.operation = authorization.OperationCreateSandbox
		// Binding and abandonment contend on the same pending, unbound row.
		if row.Uid == "" {
			return s.completeConfiguration(ctx, row, "rejected", "")
		}
	default:
		a.operation = authorization.OperationUpdateSandbox
	}
	target, err := s.sandboxTarget(a)
	if err != nil {
		return configurationError(err)
	}
	item, err := target.resolve(ctx, configurationChange(a, row))
	if err != nil {
		return s.failedConfiguration(ctx, row, err)
	}
	_, apiErr := s.savedSandbox(ctx, a, row, item)
	return apiErr
}

func (s *Service) addSandboxHosts(ctx context.Context, workspaceID, name string, hosts []string, operationID uuid.UUID) *apiutil.APIError {
	a, apiErr := s.sandboxAccess(ctx, workspaceID, name, authorization.OperationUpdateSandbox, true)
	if apiErr != nil {
		return apiErr
	}
	revision, err := s.attemptedRevision(ctx, operationID)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	if revision == "" {
		obj, apiErr := s.readSandbox(ctx, a, name)
		if apiErr != nil {
			return apiErr
		}
		revision = configuration.Revision(&obj)
	}
	if len(hosts) == 0 {
		return nil
	}
	_, apiErr = s.saveSandbox(ctx, a, name, operationID, revision, &pb.SandboxWrite{AddHosts: hosts})
	return apiErr
}
