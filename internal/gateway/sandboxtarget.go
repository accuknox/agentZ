package gateway

import (
	"context"
	"errors"
	"net/http"
	"slices"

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

func (s *Service) sandboxTarget(a resourceAccess) (pb.SandboxesClient, error) {
	return runtimeClient(s, a, &pb.Sandboxes_ServiceDesc, pb.NewSandboxesClient, func(target configuration.Target) any {
		return runtime.HostedSandboxes(target, a.namespace, a.owner)
	})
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
	target, err := s.sandboxTarget(a)
	if err != nil {
		return api.Sandbox{}, configurationError(err)
	}
	page, err := target.List(ctx, &pb.ListSandboxRequest{Scope: a.configurationScope(), Name: name})
	if err != nil {
		return api.Sandbox{}, configurationError(err)
	}
	if len(page.Items) != 1 || page.Items[0].Name != name {
		return api.Sandbox{}, configurationConflict()
	}
	obj, err := decodeSandbox(page.Items[0])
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
	records, err := listAll(func(token string) (*pb.SandboxPage, error) {
		req.PageToken = token
		return target.List(ctx, req)
	})
	if err != nil {
		return nil, err
	}
	records = slices.DeleteFunc(records, func(item *pb.SandboxRecord) bool {
		_, ok := selected[item.Name]
		return selected != nil && !ok
	})
	objects := make([]api.Sandbox, len(records))
	users := make([]string, 0, 2*len(records))
	for i, item := range records {
		if objects[i], err = decodeSandbox(item); err != nil {
			return nil, err
		}
		users = append(users, objects[i].Spec.CreatedByUserID, objects[i].Spec.LastModifiedByUserID)
	}
	actors, err := s.resourceActors(ctx, users...)
	if err != nil {
		return nil, err
	}
	result := make([]gatewayapi.Sandbox, len(objects))
	observe := gatewaydb.ObserveConfigurationsParams{
		OrganizationID: a.organizationID,
		InstallationID: a.installationID,
		WorkspaceID:    a.workspaceID,
		Kind:           "Sandbox",
	}
	for i, obj := range objects {
		result[i] = sandboxFromCRD(obj, records[i].Referenced, a, actors)
		observe.Revisions = append(observe.Revisions, result[i].Revision)
		observe.States = append(observe.States, string(result[i].State))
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
	summaries := confirmedSummaries[gatewayapi.SandboxSummary](rows)
	page, next := offsetPage(summaries, offset, limit)
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListSandboxesResponse{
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
		if _, failure := s.readyCluster(ctx, a); failure != nil {
			return zero, failure
		}
		_, err = target.List(ctx, &pb.ListSandboxRequest{Scope: a.configurationScope(), Name: name})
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
		stage:   withChange(write, &write.Change, target.Stage),
		save:    withChange(write, &write.Change, target.Save),
		resolve: remoteCall(target.Resolve),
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
	deletion, err := target.Delete(ctx, configurationChange(a, row))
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
	item, err := target.Resolve(ctx, configurationChange(a, row))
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
