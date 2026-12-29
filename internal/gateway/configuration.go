package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/riverqueue/river"
	"golang.org/x/sync/errgroup"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func (a resourceAccess) configurationScope() *pb.ConfigurationScope {
	uid := string(a.owner.UID)
	if a.workspaceID == "" {
		uid = ""
	}
	return &pb.ConfigurationScope{
		InstallationId: a.installationID,
		ActorId:        a.userID,
		Workspace: &pb.WorkspaceRef{
			OrganizationId: a.organizationID,
			WorkspaceId:    a.workspaceID,
			InstallationId: a.installationID,
			Uid:            uid,
		},
	}
}

// A resource opts in only after its handlers have a typed runtime for every operation.
func (s *Service) configurationPlacement(ctx context.Context, a *resourceAccess) (gatewaydb.Workspace, *apiutil.APIError) {
	row, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             a.workspaceID,
		OrganizationID: a.organizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, workspaceNotFound(a.workspaceID)
	}
	if err != nil {
		return row, apiutil.RequestFailed(err)
	}
	if !row.InstallationID.Valid {
		return row, nil
	}
	ready := !row.DeletedAt.Valid && row.State == gatewaydb.WorkspaceStateReady && row.WorkerUid.String != ""
	if !ready {
		return row, apiutil.NewError(http.StatusConflict, "workspace_not_ready", "Workspace is not ready", errBadRequest)
	}
	a.installationID = uuid.UUID(row.InstallationID.Bytes).String()
	a.owner.UID = types.UID(row.WorkerUid.String)
	return row, nil
}

// readyCluster returns the last report of a ready cluster. A live call checks
// the workspace and contract. The report from that same connection also covers
// the manager and the installation's readiness.
func (s *Service) readyCluster(ctx context.Context, a resourceAccess) (*pb.Status, *apiutil.APIError) {
	id, err := uuid.Parse(a.installationID)
	if err != nil {
		return nil, configurationConflict()
	}
	route, err := s.db.queries.GatewayGetClusterRoute(ctx, id)
	if err != nil {
		return nil, configurationError(err)
	}
	reported, err := link.UnmarshalStatus(route.Status)
	if err != nil || !link.Ready(reported) {
		return nil, apiutil.NewError(
			http.StatusServiceUnavailable, "cluster_not_ready",
			"This cluster is not ready. Keep your draft and retry when it is available.", err,
		)
	}
	return reported, nil
}

func remoteCall[Req, Resp any](method func(context.Context, *Req, ...grpc.CallOption) (*Resp, error)) func(context.Context, *Req) (*Resp, error) {
	return func(ctx context.Context, r *Req) (*Resp, error) { return method(ctx, r) }
}

func configurationConflict() *apiutil.APIError {
	return apiutil.NewError(
		http.StatusConflict, "configuration_conflict",
		"This resource changed or a previous save is unresolved. Review the latest configuration before saving.",
		errBadRequest,
	)
}

func (s *Service) reserveConfiguration(ctx context.Context, a resourceAccess, kind, name, action string, id uuid.UUID, revision string, request proto.Message) (gatewaydb.ConfigurationChange, bool, *apiutil.APIError) {
	if !a.mayInherit(kind, action, request) {
		return reserveConfiguration(ctx, s.db.queries, a, kind, name, action, id, revision, request)
	}
	var zero, row gatewaydb.ConfigurationChange
	var fresh bool
	err := pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		var failure *apiutil.APIError
		row, fresh, failure = reserveConfiguration(ctx, gatewaydb.New(tx), a, kind, name, action, id, revision, request)
		if failure != nil {
			return failure
		}
		return nil
	})
	if failure, ok := errors.AsType[*apiutil.APIError](err); ok {
		return zero, false, failure
	}
	if err != nil {
		return zero, false, apiutil.RequestFailed(err)
	}
	return row, fresh, nil
}

// inheritingKinds are the kinds whose references runtime.InheritedConsumers reads.
var inheritingKinds = []string{agentConfiguration, "GuardrailPolicy", "InferencePool", "Sandbox"}

// mayInherit reports whether a change can add a reference to an organization
// resource that a deselection on a customer cluster must see.
func (a resourceAccess) mayInherit(kind, action string, request proto.Message) bool {
	if a.installationID == "" || a.workspaceID == "" || action == "delete" {
		return false
	}
	// These edits replace no settings, so they cannot carry a reference.
	switch write := request.(type) {
	case *pb.AgentWrite:
		if write.Tool != nil {
			return false
		}
	case *pb.SandboxWrite:
		if len(write.AddHosts) > 0 {
			return false
		}
	}
	return slices.Contains(inheritingKinds, kind)
}

// The selection check and the pending deletion must serialize with workspace inheritance.
func (s *Service) reserveConfigurationDelete(ctx context.Context, a resourceAccess, kind, name string, id uuid.UUID, revision string) (gatewaydb.ConfigurationChange, *apiutil.APIError) {
	if a.workspaceID != "" {
		row, _, failure := s.reserveConfiguration(ctx, a, kind, name, "delete", id, revision, nil)
		return row, failure
	}
	var row gatewaydb.ConfigurationChange
	var failure *apiutil.APIError
	err := pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		if _, err := q.GatewayLockOrganization(ctx, a.organizationID); err != nil {
			return err
		}
		conflict, err := organizationResourceConflict(ctx, q, a, api.OrganizationResourceKind(kind), name)
		if err != nil || conflict != nil {
			failure = conflict
			return err
		}
		row, _, failure = reserveConfiguration(ctx, q, a, kind, name, "delete", id, revision, nil)
		return nil
	})
	if err != nil {
		return row, apiutil.RequestFailed(err)
	}
	return row, failure
}

func changeTag(row gatewaydb.ConfigurationChange) string {
	return fmt.Sprintf(`"%s:%s:%d:%s"`, row.ResourceID, row.Uid, max(row.Generation, 1), row.Predecessor)
}

// attemptedRevision returns the revision that an earlier attempt of a request
// edited, which a repeated request must name again. It is empty without one.
func (s *Service) attemptedRevision(ctx context.Context, id uuid.UUID) (string, error) {
	previous, err := s.db.queries.ConfigurationAttempt(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return changeTag(previous), nil
}

func configurationDigest(revision string, request proto.Message) (string, error) {
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(request)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(append([]byte(revision+"\x00"), data...))
	return hex.EncodeToString(digest[:]), nil
}

// reserveConfiguration records a change before its target sees it. A change that
// mayInherit needs a transaction that rolls back on failure.
func reserveConfiguration(ctx context.Context, q gatewaydb.Querier, a resourceAccess, kind, name, action string, id uuid.UUID, revision string, request proto.Message) (gatewaydb.ConfigurationChange, bool, *apiutil.APIError) {
	var zero gatewaydb.ConfigurationChange
	if id == uuid.Nil {
		return zero, false, configurationConflict()
	}
	digest, err := configurationDigest(revision, request)
	if err != nil {
		return zero, false, apiutil.RequestFailed(err)
	}
	params := gatewaydb.ReserveConfigurationParams{
		OperationID:    id,
		OrganizationID: a.organizationID,
		WorkspaceID:    a.workspaceID,
		InstallationID: a.installationID,
		OwnerUid:       string(a.owner.UID),
		ActorID:        a.userID,
		Kind:           kind,
		Name:           name,
		Action:         action,
		Digest:         digest,
		ResourceID:     uuid.NewString(),
	}
	if action != "create" {
		parts := strings.Split(strings.Trim(revision, `"`), ":")
		// A workflow can be deleted before its cluster reports the stage's UID.
		unbound := kind == workflowConfiguration && action == "delete"
		if len(parts) != 4 || parts[1] == "" && !unbound {
			return zero, false, configurationConflict()
		}
		params.ResourceID = parts[0]
		params.Uid = parts[1]
		params.Generation, err = strconv.ParseInt(parts[2], 10, 64)
		if err != nil || params.Generation < 1 {
			return zero, false, configurationConflict()
		}
		params.Predecessor = parts[3]
	}
	row, err := q.ReserveConfiguration(ctx, params)
	if err == nil && a.mayInherit(kind, action, request) {
		// The insert's trigger share-locks the workspace, which a deselection locks
		// exclusively. Whichever commits second sees the other.
		pending, err := q.GatewayListPendingInheritance(ctx, gatewaydb.GatewayListPendingInheritanceParams{
			WorkspaceID:    a.workspaceID,
			OrganizationID: a.organizationID,
		})
		if err != nil {
			return zero, false, apiutil.RequestFailed(err)
		}
		deselecting := slices.ContainsFunc(pending, func(row gatewaydb.GatewayListPendingInheritanceRow) bool { return !row.Selected })
		if deselecting {
			return zero, false, apiutil.NewError(http.StatusConflict, "inheritance_pending",
				"This workspace is still removing an inherited resource. Keep your draft and try again after the cluster confirms it.", errBadRequest)
		}
	}
	if err == nil {
		return row, true, nil
	}
	if e, ok := errors.AsType[*pgconn.PgError](err); ok && e.Code == "23503" {
		switch e.ConstraintName {
		case "reservation_live_workspace":
			return zero, false, apiutil.Conflict("This workspace is no longer available", err)
		case "reservation_live_installation":
			return zero, false, apiutil.Conflict("This cluster is no longer available", err)
		}
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return zero, false, apiutil.RequestFailed(err)
	}
	row, err = q.ConfigurationAttempt(ctx, id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return zero, false, apiutil.RequestFailed(err)
	}
	sameTenant := row.OrganizationID == a.organizationID && row.WorkspaceID == a.workspaceID
	sameScope := sameTenant && row.InstallationID == a.installationID && row.OwnerUid == params.OwnerUid
	sameRequest := row.Kind == kind && row.Name == name && row.Action == action && row.ActorID == a.userID && row.Digest == params.Digest
	if !sameScope || !sameRequest || row.Outcome == "rejected" {
		return zero, false, configurationConflict()
	}
	return row, false, nil
}

func configurationChange(a resourceAccess, row gatewaydb.ConfigurationChange) *pb.ConfigurationChange {
	return &pb.ConfigurationChange{
		Scope:       a.configurationScope(),
		Name:        row.Name,
		OperationId: row.OperationID.String(),
		ResourceId:  row.ResourceID,
		Uid:         row.Uid,
		Generation:  row.Generation,
		Predecessor: row.Predecessor,
		Digest:      row.Digest,
	}
}

// settleConfiguration records a decision its target confirmed, together with
// its event trail. The event keeps the actor who asked for the change, even
// when a repair job finishes it.
func (s *Service) settleConfiguration(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange, outcome, revision, state string) *apiutil.APIError {
	if row.Outcome == outcome {
		return nil
	}
	settled, err := s.db.queries.SettleConfiguration(ctx, gatewaydb.SettleConfigurationParams{
		OperationID: row.OperationID,
		Uid:         row.Uid,
		Outcome:     outcome,
		Revision:    revision,
		State:       state,
		TargetType:  a.eventTarget,
		Action:      string(a.eventTarget) + "." + a.auditAction(),
	})
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	if settled == 0 {
		return s.confirmConfiguration(ctx, row, outcome)
	}
	return nil
}

// confirmConfiguration accepts a decision that another request already recorded.
func (s *Service) confirmConfiguration(ctx context.Context, row gatewaydb.ConfigurationChange, outcome string) *apiutil.APIError {
	current, err := s.db.queries.ConfigurationAttempt(ctx, row.OperationID)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	if current.Uid != row.Uid || current.Outcome != outcome {
		return configurationConflict()
	}
	return nil
}

func (s *Service) completeConfiguration(ctx context.Context, row gatewaydb.ConfigurationChange, outcome, revision string) *apiutil.APIError {
	if row.Outcome == outcome {
		return nil
	}
	_, err := s.db.queries.CompleteConfiguration(ctx, gatewaydb.CompleteConfigurationParams{
		OperationID: row.OperationID,
		Uid:         row.Uid,
		Outcome:     outcome,
		Revision:    revision,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return s.confirmConfiguration(ctx, row, outcome)
	}
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	return nil
}

func configurationError(err error) *apiutil.APIError {
	if runtime.SlotsExhausted(err) {
		return agentSlotsExhausted(status.Convert(err).Message(), err)
	}
	if link.Undelivered(err) {
		return clusterCallError(err)
	}
	switch status.Code(err) {
	case codes.AlreadyExists, codes.Aborted:
		return configurationConflict()
	case codes.PermissionDenied:
		return resourceForbidden(err)
	case codes.NotFound:
		return apiutil.NewError(http.StatusNotFound, "not_found", "The resource no longer exists.", err)
	case codes.InvalidArgument:
		st := status.Convert(err)
		var fields []gatewayapi.FieldError
		for _, detail := range st.Details() {
			if invalid, ok := detail.(*errdetails.BadRequest); ok {
				for _, field := range invalid.FieldViolations {
					fields = append(fields, gatewayapi.FieldError{Field: field.Field, Message: field.Description})
				}
			}
		}
		if len(fields) > 0 {
			return invalidRequest(fields...)
		}
		return apiutil.NewError(http.StatusUnprocessableEntity, "invalid_request", st.Message(), err)
	case codes.FailedPrecondition:
		return apiutil.NewError(http.StatusConflict, "configuration_unavailable", status.Convert(err).Message(), err)
	default:
		return apiutil.NewError(
			http.StatusServiceUnavailable, "configuration_unavailable",
			"The target is unavailable. Keep your draft and retry the same request to check its outcome.", err,
		)
	}
}

type configurationRecord interface {
	GetName() string
	GetResourceId() string
	GetUid() string
	GetGeneration() int64
	GetDecision() string
	GetStaged() bool
}

// configurationObject is a record that carries the whole resource.
type configurationObject interface {
	configurationRecord
	GetCreatedAt() *timestamppb.Timestamp
	GetSpecJson() []byte
	GetStatusJson() []byte
}

func recordMeta(item configurationRecord) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Name:       item.GetName(),
		UID:        types.UID(item.GetUid()),
		Generation: item.GetGeneration(),
		Annotations: map[string]string{
			configuration.ResourceID: item.GetResourceId(),
			configuration.Decision:   item.GetDecision(),
		},
	}
}

func decodeConfiguration(item configurationObject, namespace string, meta *metav1.ObjectMeta, spec, observed any) error {
	*meta = recordMeta(item)
	meta.Namespace = namespace
	meta.CreationTimestamp = metav1.NewTime(item.GetCreatedAt().AsTime())
	if err := json.Unmarshal(item.GetSpecJson(), spec); err != nil {
		return err
	}
	return json.Unmarshal(item.GetStatusJson(), observed)
}

// confirms reports whether item is live and row's decision is its latest.
func confirms(item configurationRecord, row gatewaydb.ConfigurationChange) bool {
	same := item.GetName() == row.Name && item.GetUid() == row.Uid && item.GetResourceId() == row.ResourceID
	return same && !item.GetStaged() && item.GetDecision() == row.OperationID.String()+"."+row.Digest
}

// confirmedConfigurations returns what a cluster last confirmed of one kind,
// for reading while it is disconnected.
func (s *Service) confirmedConfigurations(ctx context.Context, a resourceAccess, kind string) ([]gatewaydb.ConfigurationSummariesRow, error) {
	rows, err := s.db.queries.ConfigurationSummaries(ctx, gatewaydb.ConfigurationSummariesParams{
		OrganizationID: a.organizationID,
		InstallationID: a.installationID,
		WorkspaceID:    a.workspaceID,
		OwnerUid:       string(a.owner.UID),
		Kind:           kind,
	})
	return slices.DeleteFunc(rows, func(row gatewaydb.ConfigurationSummariesRow) bool { return row.Outcome == "deleted" }), err
}

// confirmedSummary is a dated summary of a resource that a cluster confirmed.
type confirmedSummary interface {
	gatewayapi.GuardrailSummary | gatewayapi.SandboxSummary | gatewayapi.SkillState
}

func confirmedSummaries[T confirmedSummary](rows []gatewaydb.ConfigurationSummariesRow) []T {
	summaries := make([]T, len(rows))
	for i, row := range rows {
		summaries[i] = T(gatewayapi.GuardrailSummary{
			Name:        row.Name,
			Revision:    row.Revision,
			State:       row.State,
			ConfirmedAt: row.ConfirmedAt,
		})
	}
	return summaries
}

type configurationWriter[T configurationRecord] struct {
	stage   func(context.Context, *pb.ConfigurationChange) (T, error)
	save    func(context.Context, *pb.ConfigurationChange) (T, error)
	resolve func(context.Context, *pb.ConfigurationChange) (T, error)
}

// withChange sends write through call with each attempt's change in place.
func withChange[W, T any](write *W, change **pb.ConfigurationChange, call func(context.Context, *W, ...grpc.CallOption) (T, error)) func(context.Context, *pb.ConfigurationChange) (T, error) {
	return func(ctx context.Context, current *pb.ConfigurationChange) (T, error) {
		*change = current
		return call(ctx, write)
	}
}

func submitConfiguration[T configurationRecord](ctx context.Context, s *Service, a resourceAccess, row gatewaydb.ConfigurationChange, fresh bool, calls configurationWriter[T]) (gatewaydb.ConfigurationChange, T, *apiutil.APIError) {
	var zero T
	if row.Uid == "" {
		stage, err := calls.stage(ctx, configurationChange(a, row))
		if err != nil {
			return row, zero, s.failedConfiguration(ctx, row, err)
		}
		valid := stage.GetUid() != "" && stage.GetResourceId() == row.ResourceID && stage.GetName() == row.Name
		if !valid || !stage.GetStaged() {
			return row, zero, configurationConflict()
		}
		bound, err := s.db.queries.BindConfiguration(ctx, gatewaydb.BindConfigurationParams{
			OperationID: row.OperationID,
			Uid:         stage.GetUid(),
			Generation:  stage.GetGeneration(),
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return row, zero, configurationConflict()
		}
		if err != nil {
			return row, zero, apiutil.RequestFailed(err)
		}
		row = bound
		fresh = true
	}
	call := calls.resolve
	if fresh {
		call = calls.save
	}
	item, err := call(ctx, configurationChange(a, row))
	if err != nil {
		return row, zero, s.failedConfiguration(ctx, row, err)
	}
	if !confirms(item, row) {
		return row, zero, configurationConflict()
	}
	return row, item, nil
}

func (s *Service) failedConfiguration(ctx context.Context, row gatewaydb.ConfigurationChange, err error) *apiutil.APIError {
	failure := configurationError(err)
	if status.Code(err) == codes.PermissionDenied {
		return failure
	}
	if failure.Status < 500 && row.Outcome == "pending" {
		if apiErr := s.completeConfiguration(ctx, row, "rejected", ""); apiErr != nil {
			return apiErr
		}
	}
	return failure
}

type configurationRepairArgs struct{}

// Kind identifies the periodic recovery of interrupted edits and offline deletions.
func (configurationRepairArgs) Kind() string { return "configuration_repair" }

var configurationRepairs = map[string]func(*Service, context.Context, resourceAccess, gatewaydb.ConfigurationChange) *apiutil.APIError{
	"Sandbox":             (*Service).repairSandbox,
	mcpKind:               (*Service).repairMCPConnection,
	agentConfiguration:    (*Service).repairAgent,
	skillConfiguration:    (*Service).repairSkill,
	scheduleConfiguration: (*Service).repairSchedule,
	secretConfiguration:   (*Service).repairSignedInSecret,
}

func configurationRepairAccess(row gatewaydb.ConfigurationChange) resourceAccess {
	a := resourceAccess{
		organizationID: row.OrganizationID,
		workspaceID:    row.WorkspaceID,
		installationID: row.InstallationID,
		userID:         row.ActorID,
		owner:          metav1.OwnerReference{UID: types.UID(row.OwnerUid)},
		namespace:      api.ScopeNamespace(api.ResourceScopeWorkspace, row.WorkspaceID),
	}
	if row.WorkspaceID == "" {
		a.namespace = api.ScopeNamespace(api.ResourceScopeOrganisation, row.OrganizationID)
	}
	return a
}

// A delayed stage can arrive after a repair or deletion has already rejected
// its creation. A failed binding alone is not proof: another caller may have
// bound the same stage and still be saving it.
func (s *Service) discardRejectedStage(ctx context.Context, row gatewaydb.ConfigurationChange) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
	defer cancel()
	staged := row.Uid == "" && row.Action == "create"
	if !staged || s.confirmConfiguration(ctx, row, "rejected") != nil {
		return
	}
	row.Outcome = "rejected"
	repair := configurationRepairs[row.Kind]
	failure := repair(s, ctx, configurationRepairAccess(row), row)
	if failure != nil && failure.Status >= 500 {
		slog.WarnContext(ctx, "remove refused stage", "kind", row.Kind, "operation", row.OperationID, "err", failure)
	}
}

func (s *Service) repairConfigurations(ctx context.Context, _ *river.Job[configurationRepairArgs]) error {
	var group errgroup.Group
	group.SetLimit(4)
	for kind, repair := range configurationRepairs {
		rows, err := s.db.queries.DueConfigurations(ctx, kind)
		if err != nil {
			return errors.Join(err, group.Wait())
		}
		for _, row := range rows {
			group.Go(func() error {
				call, cancel := context.WithTimeout(ctx, 4*time.Second)
				defer cancel()
				failure := repair(s, call, configurationRepairAccess(row), row)
				if failure != nil && failure.Status >= 500 {
					slog.WarnContext(
						ctx, "configuration decision pending", "kind", row.Kind, "operation", row.OperationID,
						"err", failure.Cause,
					)
				}
				return nil
			})
		}
	}
	return group.Wait()
}
