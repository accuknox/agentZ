package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	inferenceProvider = pb.InferenceKind_INFERENCE_KIND_PROVIDER
	inferencePool     = pb.InferenceKind_INFERENCE_KIND_POOL
)

func init() {
	configurationRepairs["InferenceProvider"] = (*Service).repairInference
	configurationRepairs["InferencePool"] = (*Service).repairInference
}

type inferenceRuntime struct {
	list     func(context.Context, *pb.InferenceQuery) (*pb.InferencePage, error)
	stage    func(context.Context, *pb.InferenceWrite) (*pb.InferenceRecord, error)
	save     func(context.Context, *pb.InferenceWrite) (*pb.InferenceRecord, error)
	resolve  func(context.Context, *pb.InferenceChange) (*pb.InferenceRecord, error)
	remove   func(context.Context, *pb.InferenceChange) (*pb.InferenceDeletion, error)
	discover func(context.Context, *pb.DiscoverModelsRequest) (*pb.DiscoveredModels, error)
}

func (s *Service) inferenceRuntime(a resourceAccess, prepare func(context.Context, *api.InferenceProvider) error) (inferenceRuntime, error) {
	if a.installationID == "" {
		local := runtime.HostedInference(
			configuration.Target{Reader: s.kube.authorityReader(), Writer: s.kube.client}, a.namespace, a.owner,
			prepare, s.hostedAuthorizations(a),
		)
		return inferenceRuntime{local.List, local.Stage, local.Save, local.Resolve, local.Delete, local.Discover}, nil
	}
	conn, err := s.clusterConn(a.installationID)
	if err != nil {
		return inferenceRuntime{}, err
	}
	remote := pb.NewInferenceClient(conn)
	return inferenceRuntime{
		list:     remoteCall(remote.List),
		stage:    remoteCall(remote.Stage),
		save:     remoteCall(remote.Save),
		resolve:  remoteCall(remote.Resolve),
		remove:   remoteCall(remote.Delete),
		discover: remoteCall(remote.Discover),
	}, nil
}

func (s *Service) inferenceAccess(ctx context.Context, workspaceID, name string, op authorization.Operation) (resourceAccess, *apiutil.APIError) {
	return s.configurationAccess(ctx, workspaceID, name, op, false, s.requireInferenceCreator)
}

func (s *Service) requireInferenceCreator(ctx context.Context, a resourceAccess, name string) *apiutil.APIError {
	var creator string
	if a.eventTarget == gatewaydb.EventTrailTargetInferencePool {
		pool, _, e := s.poolAndUsage(ctx, a, name)
		if e != nil {
			return e
		}
		creator = pool.Spec.CreatorUserID
	} else {
		p, _, e := s.providerAndUsage(ctx, a, name)
		if e != nil {
			return e
		}
		creator = p.Spec.CreatedByUserID
	}
	if creator != a.userID {
		return resourceForbidden(errors.New("creator privilege required"))
	}
	return nil
}

func (s *Service) inferenceRecords(ctx context.Context, a resourceAccess, kind pb.InferenceKind, name string, filter map[string]struct{}) ([]*pb.InferenceRecord, error) {
	t, err := s.inferenceRuntime(a, nil)
	if err != nil {
		return nil, err
	}
	q := &pb.InferenceQuery{Scope: a.configurationScope(), Kind: kind, Name: name}
	var items []*pb.InferenceRecord
	for {
		page, err := t.list(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			if _, ok := filter[item.Name]; filter != nil && !ok {
				continue
			}
			if name != "" && item.Name != name || item.Staged {
				continue
			}
			items = append(items, item)
		}
		if page.NextPageToken == "" {
			break
		}
		q.PageToken = page.NextPageToken
	}
	if name != "" && len(items) != 1 {
		return nil, status.Error(codes.NotFound, "Inference resource not found")
	}
	slices.SortFunc(items, func(a, b *pb.InferenceRecord) int { return strings.Compare(a.Name, b.Name) })
	return items, nil
}

func decodeInference(item *pb.InferenceRecord, ns string, meta *metav1.ObjectMeta, spec, observed any) error {
	err := decodeConfiguration(item, ns, meta, spec, observed)
	meta.Annotations[runtime.InferenceUpdatedAt] = item.UpdatedAt
	return err
}

func (s *Service) saveInference(ctx context.Context, a resourceAccess, name string, id uuid.UUID, revision string, w *pb.InferenceWrite, prepare func(context.Context, *api.InferenceProvider) error) (*pb.InferenceRecord, *apiutil.APIError) {
	t, err := s.inferenceRuntime(a, prepare)
	if err != nil {
		return nil, configurationError(err)
	}
	if a.installationID != "" {
		if failure := s.configurationReady(ctx, a); failure != nil {
			return nil, failure
		}
	}
	action := "edit"
	if revision == "" {
		action = "create"
	}
	kind := "InferenceProvider"
	if w.Kind == inferencePool {
		kind = "InferencePool"
	} else if err := s.discardUnsubmittedEdit(ctx, a, name, id, revision); err != nil {
		return nil, credentialStoreError(err)
	}
	row, fresh, e := s.reserveConfiguration(ctx, a, kind, name, action, id, revision, w)
	if e != nil {
		return nil, e
	}
	row, item, e := submitConfiguration(ctx, s, a, row, fresh, configurationWriter[*pb.InferenceRecord]{
		stage: withChange(w, &w.Change, t.stage),
		save:  withChange(w, &w.Change, t.save),
		resolve: func(ctx context.Context, c *pb.ConfigurationChange) (*pb.InferenceRecord, error) {
			return t.resolve(ctx, &pb.InferenceChange{Change: c, Kind: w.Kind})
		},
	})
	if e != nil {
		return nil, e
	}
	return item, s.savedInference(ctx, a, row, item)
}

func (s *Service) savedInference(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange, item *pb.InferenceRecord) *apiutil.APIError {
	if !confirms(item, row) {
		return configurationConflict()
	}
	revision := configuration.Revision(new(recordMeta(item)))
	if a.installationID != "" && row.Kind == "InferenceProvider" && row.Action == "edit" {
		var spec api.InferenceProviderSpec
		if err := json.Unmarshal(item.SpecJson, &spec); err != nil {
			return apiutil.RequestFailed(err)
		}
		if spec.CredentialRevision == "" {
			return s.settleProviderWithoutCredential(ctx, a, row, "saved", revision, "Accepted")
		}
	}
	return s.settleConfiguration(ctx, a, row, "saved", revision, "Accepted")
}

func (s *Service) deleteInference(w http.ResponseWriter, r *http.Request, a resourceAccess, name string, id uuid.UUID, revision string) {
	ctx := r.Context()
	kind := "InferenceProvider"
	if a.eventTarget == gatewaydb.EventTrailTargetInferencePool {
		kind = "InferencePool"
	} else if err := s.discardUnsubmittedEdit(ctx, a, name, id, revision); err != nil {
		s.rejectResource(w, r, a, name, credentialStoreError(err))
		return
	}
	row, e := s.reserveConfigurationDelete(ctx, a, kind, name, id, revision)
	if e == nil {
		e = s.removeInference(ctx, a, row)
	}
	if e != nil {
		if row.OperationID == id && row.Outcome == "pending" && e.Status == http.StatusServiceUnavailable {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		s.rejectResource(w, r, a, name, e)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) removeInference(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	if row.Outcome == "deleted" {
		return nil
	}
	t, err := s.inferenceRuntime(a, nil)
	if err != nil {
		return configurationError(err)
	}
	kind := inferenceProvider
	if row.Kind == "InferencePool" {
		kind = inferencePool
	}
	result, err := t.remove(ctx, &pb.InferenceChange{Change: configurationChange(a, row), Kind: kind})
	if err != nil {
		return s.failedConfiguration(ctx, row, err)
	}
	if !result.Complete {
		return configurationError(status.Error(codes.Unavailable, "Removing inference resources"))
	}
	if a.installationID != "" && kind == inferenceProvider {
		return s.settleProviderWithoutCredential(ctx, a, row, "deleted", "", "")
	}
	return s.settleConfiguration(ctx, a, row, "deleted", "", "")
}

func (s *Service) repairInference(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	kind := inferenceProvider
	a.eventTarget = gatewaydb.EventTrailTargetInferenceProvider
	if row.Kind == "InferencePool" {
		kind = inferencePool
		a.eventTarget = gatewaydb.EventTrailTargetInferencePool
	}
	a.eventAction = row.Action
	if row.Action == "delete" {
		return s.removeInference(ctx, a, row)
	}
	if kind == inferenceProvider && a.installationID != "" {
		_, err := s.db.queries.GatewayGetCredential(ctx, row.OperationID)
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return apiutil.RequestFailed(err)
		}
	}
	if row.Uid == "" {
		return s.completeConfiguration(ctx, row, "rejected", "")
	}
	t, err := s.inferenceRuntime(a, nil)
	if err != nil {
		return configurationError(err)
	}
	item, err := t.resolve(ctx, &pb.InferenceChange{Change: configurationChange(a, row), Kind: kind})
	if err != nil {
		return s.failedConfiguration(ctx, row, err)
	}
	return s.savedInference(ctx, a, row, item)
}

func inferenceWatch(a resourceAccess, update func(context.Context, sseWriter) (time.Duration, error)) *stream {
	if a.installationID == "" {
		return &stream{update: update}
	}
	return &stream{
		update: func(ctx context.Context, out sseWriter) (time.Duration, error) {
			_, err := update(ctx, out)
			return 5 * time.Second, err
		},
	}
}

func (s *Service) providerAndUsage(ctx context.Context, a resourceAccess, name string) (*api.InferenceProvider, providerUsage, *apiutil.APIError) {
	rows, err := s.inferenceRecords(ctx, a, inferenceProvider, name, nil)
	if err != nil {
		return nil, providerUsage{}, configurationError(err)
	}
	var p api.InferenceProvider
	row := rows[0]
	if err := decodeInference(row, a.namespace, &p.ObjectMeta, &p.Spec, &p.Status); err != nil {
		return nil, providerUsage{}, apiutil.RequestFailed(err)
	}
	return &p, providerUsage{
		pools:     append([]string{}, row.Pools...),
		sandboxes: append([]string{}, row.Sandboxes...),
	}, nil
}

func (s *Service) poolAndUsage(ctx context.Context, a resourceAccess, name string) (*api.InferencePool, []string, *apiutil.APIError) {
	rows, err := s.inferenceRecords(ctx, a, inferencePool, name, nil)
	if err != nil {
		return nil, nil, configurationError(err)
	}
	var p api.InferencePool
	row := rows[0]
	if err := decodeInference(row, a.namespace, &p.ObjectMeta, &p.Spec, &p.Status); err != nil {
		return nil, nil, apiutil.RequestFailed(err)
	}
	return &p, append([]string{}, row.Sandboxes...), nil
}

// listInferenceProviderItems includes providers that wait for their first credential.
func (s *Service) listInferenceProviderItems(ctx context.Context, filter map[string]struct{}, a resourceAccess) ([]gatewayapi.InferenceProvider, error) {
	// A provider that activates between these reads is still reported.
	pending, err := s.listPendingCredentials(ctx, a, custody.KindInferenceProvider)
	if err != nil {
		return nil, err
	}
	rows, err := s.inferenceRecords(ctx, a, inferenceProvider, "", filter)
	if err != nil {
		return nil, err
	}
	objects := make([]api.InferenceProvider, len(rows), len(rows)+len(pending))
	live := make(map[string]bool, len(pending))
	var users []string
	for i, row := range rows {
		p := &objects[i]
		if err := decodeInference(row, a.namespace, &p.ObjectMeta, &p.Spec, &p.Status); err != nil {
			return nil, err
		}
		users = append(users, p.Spec.CreatedByUserID, p.Spec.LastModifiedByUserID)
		if _, ok := pending[row.ResourceId]; ok {
			live[row.ResourceId] = true
		}
	}
	for id, row := range pending {
		_, ok := filter[row.ResourceName]
		if live[id] || filter != nil && !ok || row.State == gatewaydb.CredentialStateRemoving {
			continue
		}
		var cfg runtime.ProviderConfiguration
		if err := json.Unmarshal(row.Configuration, &cfg); err != nil {
			return nil, err
		}
		if cfg.Predecessor != "" {
			continue
		}
		p := api.InferenceProvider{
			ObjectMeta: metav1.ObjectMeta{
				Name:              row.ResourceName,
				CreationTimestamp: metav1.NewTime(row.ResourceCreatedAt),
				Annotations:       map[string]string{configuration.ResourceID: id},
			},
		}
		if err := json.Unmarshal(cfg.Spec, &p.Spec); err != nil {
			return nil, err
		}
		p.Spec.CreatedByUserID, p.Spec.LastModifiedByUserID = row.ActorID, row.ActorID
		objects, users = append(objects, p), append(users, row.ActorID)
	}
	actors, err := s.resourceActors(ctx, users...)
	if err != nil {
		return nil, err
	}
	items := make([]gatewayapi.InferenceProvider, len(objects))
	for i, p := range objects {
		staged, usage := i >= len(rows), 0
		if !staged {
			usage = len(rows[i].Sandboxes)
		}
		items[i], err = providerToAPI(&p, usage, a, actors)
		if err != nil {
			return nil, err
		}
		item := &items[i]
		if row, ok := pending[p.Annotations[configuration.ResourceID]]; ok {
			canCancel := item.CanModify && (!staged || a.allows(authorization.OperationCreateInferenceProvider))
			reportCredential(item, row, canCancel)
		}
		if staged {
			item.ResourceVersion, item.CanModify, item.CanDelete = "", false, false
		}
	}
	if len(items) > len(rows) {
		slices.SortFunc(items, func(a, b gatewayapi.InferenceProvider) int { return strings.Compare(a.Id, b.Id) })
	}
	return items, nil
}

// reportCredential shows unfinished work to every reader. Only people who may
// change the provider can cancel it.
func reportCredential(item *gatewayapi.InferenceProvider, row gatewaydb.GatewayListCredentialsRow, canCancel bool) {
	credential := listedCredentialView(row)
	credential.CanCancel = credential.CanCancel && canCancel
	item.Credential = &credential
}

func (s *Service) listInferencePoolItems(ctx context.Context, a resourceAccess, filter map[string]struct{}) ([]gatewayapi.InferencePool, error) {
	rows, err := s.inferenceRecords(ctx, a, inferencePool, "", filter)
	if err != nil {
		return nil, err
	}
	items := make([]gatewayapi.InferencePool, len(rows))
	for i, row := range rows {
		var p api.InferencePool
		if err := decodeInference(row, a.namespace, &p.ObjectMeta, &p.Spec, &p.Status); err != nil {
			return nil, err
		}
		items[i] = poolToAPI(&p, len(row.Sandboxes), a)
	}
	return items, nil
}

func (s *Service) providerReadAccess(ctx context.Context, workspaceID, name string, scope gatewayapi.ResourceScope, op authorization.Operation) (resourceAccess, *apiutil.APIError) {
	a, e := s.inferenceAccess(ctx, workspaceID, name, op)
	if e != nil || scope == resourceScope(workspaceID) {
		return a, e
	}
	if workspaceID == "" || scope != gatewayapi.ResourceScopeOrganisation {
		return a, resourceForbidden(errors.New("invalid inference scope"))
	}
	names, err := s.selectedOrganizationResourceNames(ctx, workspaceID, a.organizationID, api.OrganizationResourceKindInferenceProvider)
	if err != nil {
		return a, apiutil.RequestFailed(err)
	}
	if _, ok := names[name]; !ok {
		return a, resourceForbidden(errors.New("provider is not selected by this workspace"))
	}
	return a.organization(), nil
}
