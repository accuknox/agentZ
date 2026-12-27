package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	baoapi "github.com/openbao/openbao/api/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	guardrailConnections = pb.GuardrailKind_GUARDRAIL_KIND_CONNECTION
	guardrailPolicies    = pb.GuardrailKind_GUARDRAIL_KIND_POLICY
)

// guardrailKinds names each kind in the configuration history.
var guardrailKinds = map[pb.GuardrailKind]string{
	guardrailConnections: "GuardrailConnection",
	guardrailPolicies:    "GuardrailPolicy",
}

func init() {
	configurationRepairs["GuardrailConnection"] = (*Service).repairGuardrail
	configurationRepairs["GuardrailPolicy"] = (*Service).repairGuardrail
}

type guardrailTarget struct {
	list      func(context.Context, *pb.ListGuardrailsRequest) (*pb.GuardrailPage, error)
	stage     func(context.Context, *pb.GuardrailWrite) (*pb.GuardrailRecord, error)
	save      func(context.Context, *pb.GuardrailWrite) (*pb.GuardrailRecord, error)
	resolve   func(context.Context, *pb.GuardrailChange) (*pb.GuardrailRecord, error)
	remove    func(context.Context, *pb.GuardrailChange) (*pb.GuardrailDeletion, error)
	effective func(context.Context, *pb.EffectiveGuardrailsRequest) (*pb.EffectiveGuardrails, error)
	browse    func(context.Context, *pb.BrowseGuardrailsRequest) (*pb.BrowseGuardrailsResponse, error)
}

func (s *Service) guardrailTarget(a resourceAccess) (guardrailTarget, error) {
	if a.installationID == "" {
		target := configuration.Target{Reader: s.kube.authorityReader(), Writer: s.kube.client}
		local := runtime.HostedGuardrails(target, s.baoKV, a.namespace, a.owner)
		return guardrailTarget{local.List, local.Stage, local.Save, local.Resolve, local.Delete, local.Effective, local.Browse}, nil
	}
	conn, err := s.clusterConn(a.installationID)
	if err != nil {
		return guardrailTarget{}, err
	}
	remote := pb.NewGuardrailsClient(conn)
	return guardrailTarget{
		list:      remoteCall(remote.List),
		stage:     remoteCall(remote.Stage),
		save:      remoteCall(remote.Save),
		resolve:   remoteCall(remote.Resolve),
		remove:    remoteCall(remote.Delete),
		effective: remoteCall(remote.Effective),
		browse:    remoteCall(remote.Browse),
	}, nil
}

// listGuardrails reads every page of one kind in a's own scope.
func (s *Service) listGuardrails(ctx context.Context, a resourceAccess, kind pb.GuardrailKind, name string) ([]*pb.GuardrailRecord, error) {
	target, err := s.guardrailTarget(a)
	if err != nil {
		return nil, err
	}
	req := &pb.ListGuardrailsRequest{Scope: a.configurationScope(), Kind: kind, Name: name}
	var records []*pb.GuardrailRecord
	for {
		page, err := target.list(ctx, req)
		if err != nil {
			return nil, err
		}
		records = append(records, page.Items...)
		if page.NextPageToken == "" {
			return records, nil
		}
		req.PageToken = page.NextPageToken
	}
}

func (s *Service) getGuardrail(ctx context.Context, a resourceAccess, kind pb.GuardrailKind, name string) (*pb.GuardrailRecord, *apiutil.APIError) {
	records, err := s.listGuardrails(ctx, a, kind, name)
	if err == nil && len(records) != 1 {
		err = status.Error(codes.NotFound, "The guardrail resource no longer exists")
	}
	if err != nil {
		return nil, configurationError(err)
	}
	return records[0], nil
}

func guardrailState(item *pb.GuardrailRecord) (revision, state string, err error) {
	var meta metav1.ObjectMeta
	var observed api.GuardrailResourceStatus
	if err := decodeConfiguration(item, "", &meta, &struct{}{}, &observed); err != nil {
		return "", "", err
	}
	return configuration.Revision(&meta), currentGuardrailState(observed, meta.Generation), nil
}

func currentGuardrailState(observed api.GuardrailResourceStatus, generation int64) string {
	if observed.State == "" || observed.ObservedGeneration != generation {
		return "Pending"
	}
	return observed.State
}

// observeGuardrails records what the cluster reported, for reading while it is
// disconnected.
func (s *Service) observeGuardrails(ctx context.Context, a resourceAccess, kind pb.GuardrailKind, records []*pb.GuardrailRecord) error {
	if a.installationID == "" || len(records) == 0 {
		return nil
	}
	observed := gatewaydb.ObserveConfigurationsParams{
		OrganizationID: a.organizationID,
		InstallationID: a.installationID,
		WorkspaceID:    a.workspaceID,
		Kind:           guardrailKinds[kind],
	}
	for _, record := range records {
		revision, state, err := guardrailState(record)
		if err != nil {
			return err
		}
		observed.Revisions = append(observed.Revisions, revision)
		observed.States = append(observed.States, state)
	}
	return s.db.queries.ObserveConfigurations(ctx, observed)
}

type guardrailWrite struct {
	kind     pb.GuardrailKind
	name     string
	id       uuid.UUID
	revision string
	spec     any
	// credentials are stored in the control plane's own cluster.
	credentials map[string]any
}

// saveGuardrail creates a resource when it has no revision, and otherwise edits
// exactly that revision.
func (s *Service) saveGuardrail(ctx context.Context, a resourceAccess, w guardrailWrite) (*pb.GuardrailRecord, *apiutil.APIError) {
	target, err := s.guardrailTarget(a)
	if err != nil {
		return nil, configurationError(err)
	}
	if a.installationID != "" {
		_, err := target.list(ctx, &pb.ListGuardrailsRequest{
			Scope: a.configurationScope(),
			Kind:  w.kind,
			Name:  w.name,
		})
		if err != nil {
			return nil, configurationError(err)
		}
	}
	spec, err := json.Marshal(w.spec)
	if err != nil {
		return nil, apiutil.RequestFailed(err)
	}
	write := &pb.GuardrailWrite{Kind: w.kind, SpecJson: spec}
	if w.credentials != nil {
		write.HostedCredentialRevision = w.id.String()
	}
	action := "edit"
	if w.revision == "" {
		action = "create"
	}
	row, fresh, apiErr := s.reserveConfiguration(ctx, a, guardrailKinds[w.kind], w.name, action, w.id, w.revision, write)
	if apiErr != nil {
		return nil, apiErr
	}
	path := api.GuardrailCredentialPrefix(a.namespace, w.name) + "/" + w.id.String()
	if w.credentials != nil && row.Outcome == "pending" {
		if apiErr := s.storeHostedGuardrailCredential(ctx, path, w.credentials); apiErr != nil {
			return nil, apiErr
		}
	}
	row, item, apiErr := submitConfiguration(ctx, s, a, row, fresh, configurationWriter[*pb.GuardrailRecord]{
		stage: withChange(write, &write.Change, target.stage),
		save:  withChange(write, &write.Change, target.save),
		resolve: func(ctx context.Context, change *pb.ConfigurationChange) (*pb.GuardrailRecord, error) {
			return target.resolve(ctx, &pb.GuardrailChange{Kind: w.kind, Change: change})
		},
	})
	if apiErr != nil {
		if w.kind == guardrailConnections && a.installationID != "" && row.Uid == "" && apiErr.Status < 500 {
			s.discardRejectedStage(ctx, row)
		}
		// A concurrent retry can lose the binding while the first request still needs the credential.
		if w.credentials != nil && apiErr.Status < 500 && s.confirmConfiguration(ctx, row, "rejected") == nil {
			if err := custody.Remover(s.baoKV, false)(context.WithoutCancel(ctx), path); err != nil {
				apiErr.Cause = errors.Join(apiErr.Cause, err)
			}
		}
		return nil, apiErr
	}
	return item, s.completeGuardrail(ctx, a, row, item)
}

// storeHostedGuardrailCredential keeps the first value written for a revision,
// so repeating a request cannot change it.
func (s *Service) storeHostedGuardrailCredential(ctx context.Context, path string, data map[string]any) *apiutil.APIError {
	if s.baoKV == nil {
		return apiutil.RequestFailed(errors.New("credential store is unavailable"))
	}
	_, writeErr := s.baoKV.Put(ctx, path, data, baoapi.WithCheckAndSet(0))
	if writeErr == nil {
		return nil
	}
	stored, err := s.baoKV.Get(ctx, path)
	if err != nil {
		return apiutil.RequestFailed(errors.Join(writeErr, err))
	}
	if !reflect.DeepEqual(stored.Data, data) {
		return configurationConflict()
	}
	return nil
}

func (s *Service) completeGuardrail(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange, item *pb.GuardrailRecord) *apiutil.APIError {
	revision, state, err := guardrailState(item)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	return s.settleConfiguration(ctx, a, row, "saved", revision, state)
}

// removeGuardrail withdraws credentials only after the cluster has accepted the
// deletion, so refusing one leaves a working provider untouched.
func (s *Service) removeGuardrail(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	if row.Outcome == "deleted" {
		return nil
	}
	target, err := s.guardrailTarget(a)
	if err != nil {
		return configurationError(err)
	}
	kind := guardrailConnections
	if row.Kind == guardrailKinds[guardrailPolicies] {
		kind = guardrailPolicies
	}
	deletion, err := target.remove(ctx, &pb.GuardrailChange{Kind: kind, Change: configurationChange(a, row)})
	if err != nil {
		return s.failedConfiguration(ctx, row, err)
	}
	if a.installationID != "" && kind == guardrailConnections {
		if resource, err := uuid.Parse(row.ResourceID); err == nil {
			scope, err := a.credentialScope(custody.KindGuardrailConnection)
			if err != nil {
				return apiutil.RequestFailed(err)
			}
			err = s.withdrawCredentials(ctx, scope, row.Name, row.Uid, resource)
			if err != nil {
				return apiutil.RequestFailed(err)
			}
		}
	}
	if !deletion.Complete {
		return configurationError(status.Error(codes.Unavailable, "Removing the resource and its credentials"))
	}
	return s.settleConfiguration(ctx, a, row, "deleted", "", "")
}

func (s *Service) repairGuardrail(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	kind := guardrailConnections
	a.eventTarget = gatewaydb.EventTrailTargetGuardrailConnection
	operations := map[string]authorization.Operation{
		"create": authorization.OperationCreateGuardrailConnection,
		"edit":   authorization.OperationUpdateGuardrailConnection,
		"delete": authorization.OperationDeleteGuardrailConnection,
	}
	if row.Kind == guardrailKinds[guardrailPolicies] {
		kind = guardrailPolicies
		a.eventTarget = gatewaydb.EventTrailTargetGuardrailPolicy
		operations = map[string]authorization.Operation{
			"create": authorization.OperationCreateGuardrailPolicy,
			"edit":   authorization.OperationUpdateGuardrailPolicy,
			"delete": authorization.OperationDeleteGuardrailPolicy,
		}
	}
	a.operation = operations[row.Action]
	if row.Action == "delete" {
		return s.removeGuardrail(ctx, a, row)
	}
	// Binding and abandonment contend on the same pending, unbound row. Only a
	// connection on a customer cluster has no controller to collect its stage.
	collected := a.installationID == "" || kind == guardrailPolicies
	if row.Uid == "" && collected {
		return s.completeConfiguration(ctx, row, "rejected", "")
	}
	target, err := s.guardrailTarget(a)
	if err != nil {
		return configurationError(err)
	}
	item, err := target.resolve(ctx, &pb.GuardrailChange{Kind: kind, Change: configurationChange(a, row)})
	if err != nil {
		return s.failedConfiguration(ctx, row, err)
	}
	return s.completeGuardrail(ctx, a, row, item)
}

func (s *Service) guardrailCredentialAuthorized(ctx context.Context, op gatewaydb.CredentialOperation) (bool, error) {
	if op.WorkspaceID.Valid {
		workspace, err := s.credentialWorkspace(ctx, op)
		if err != nil {
			return false, err
		}
		if workspace.DeletedAt.Valid || workspace.InstallationID.Bytes != op.InstallationID {
			return false, nil
		}
	}
	cfg, err := runtime.ParseGuardrailConfiguration(op.Configuration)
	if err != nil {
		return false, err
	}
	effective, err := authorization.New(s.db.queries).Resolve(ctx, authorization.Subject{
		UserID:         op.ActorID,
		OrganizationID: op.OrganizationID,
	})
	if err != nil {
		return false, err
	}
	operation := authorization.OperationUpdateGuardrailConnection
	if cfg.New {
		operation = authorization.OperationCreateGuardrailConnection
	}
	scope := authorization.Scope{
		OrganizationID: op.OrganizationID,
		WorkspaceID:    op.WorkspaceID.String,
	}
	return effective.Allows(scope, operation), nil
}

// reserveGuardrailConnection stages the connection that op's credential creates.
// Nothing can use it before the credential takes effect.
func (s *Service) reserveGuardrailConnection(ctx context.Context, op gatewaydb.CredentialOperation) (string, error) {
	cfg, err := runtime.ParseGuardrailConfiguration(op.Configuration)
	if err != nil {
		return "", err
	}
	workspace := &pb.WorkspaceRef{
		OrganizationId: op.OrganizationID,
		InstallationId: op.InstallationID.String(),
	}
	if op.WorkspaceID.Valid {
		row, err := s.credentialWorkspace(ctx, op)
		if err != nil {
			return "", err
		}
		workspace = workerWorkspaceRef(row)
	}
	spec, err := json.Marshal(api.GuardrailConnectionSpec{
		DisplayName: cfg.DisplayName,
		Description: cfg.Description,
		Provider:    cfg.Provider,
		Endpoint:    cfg.Endpoint,
		Region:      cfg.Region,
	})
	if err != nil {
		return "", err
	}
	staged, err := pb.NewGuardrailsClient(s.clusters.Conn(op.InstallationID)).Stage(ctx, &pb.GuardrailWrite{
		Kind:     guardrailConnections,
		SpecJson: spec,
		Change: &pb.ConfigurationChange{
			Scope: &pb.ConfigurationScope{
				InstallationId: op.InstallationID.String(),
				Workspace:      workspace,
				ActorId:        op.ActorID,
			},
			Name:        cfg.Name,
			ResourceId:  op.ResourceID.String(),
			OperationId: op.ID.String(),
			Digest:      guardrailCredentialDigest(op),
		},
	})
	switch status.Code(err) {
	case codes.OK:
		return staged.GetUid(), nil
	case codes.AlreadyExists:
		return "", nil
	case codes.InvalidArgument:
		// The cluster refused the settings and created nothing.
		return "", errors.Join(configurationError(err), errCredentialOwnerGone)
	default:
		return "", err
	}
}

func guardrailCredentialDigest(op gatewaydb.CredentialOperation) string {
	sum := sha256.Sum256(op.Configuration)
	return hex.EncodeToString(sum[:])
}

// settleGuardrailCredential adds the configuration that took effect with the
// credential to the history that is readable while the cluster is disconnected.
func (s *Service) settleGuardrailCredential(ctx context.Context, tx pgx.Tx, op gatewaydb.CredentialOperation, active bool) error {
	if !active {
		return nil
	}
	cfg, err := runtime.ParseGuardrailConfiguration(op.Configuration)
	if err != nil {
		return err
	}
	digest := guardrailCredentialDigest(op)
	action, decision := "edit", cfg.Decision
	if cfg.New {
		action, decision = "create", op.ID.String()+"."+digest
	}
	// Activation is a single spec write, which the API server counts once.
	meta := metav1.ObjectMeta{
		UID:        types.UID(op.ResourceUid),
		Generation: cfg.Generation + 1,
		Annotations: map[string]string{
			configuration.ResourceID: op.ResourceID.String(),
			configuration.Decision:   decision,
		},
	}
	q := gatewaydb.New(tx)
	err = q.GatewayRecordGuardrailActivation(ctx, gatewaydb.GatewayRecordGuardrailActivationParams{
		OperationID: op.ID,
		Action:      action,
		Digest:      digest,
		Generation:  cfg.Generation,
		Predecessor: cfg.Decision,
		Revision:    configuration.Revision(&meta),
	})
	if err != nil {
		return fmt.Errorf("record guardrail configuration: %w", err)
	}
	access := resourceAccess{
		userID:         op.ActorID,
		organizationID: op.OrganizationID,
		workspaceID:    op.WorkspaceID.String,
	}
	action = "modify"
	if cfg.New {
		action = "create"
	}
	event, err := resourceEvent(
		access, gatewaydb.EventTrailTargetGuardrailConnection, cfg.Name, op.ResourceID.String(), action,
		gatewaydb.EventTrailResultSucceeded,
	)
	if err != nil {
		return err
	}
	if _, err := q.GatewayCreateEventTrailEvent(ctx, event); err != nil {
		return fmt.Errorf("record guardrail event: %w", err)
	}
	return nil
}
