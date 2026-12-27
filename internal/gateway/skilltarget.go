package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/skill"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const skillConfiguration = string(api.OrganizationResourceKindSkill)

type skillTarget struct {
	list     func(context.Context, *pb.ListSkillRequest) (*pb.SkillList, error)
	versions func(context.Context, *pb.SkillVersionsRequest) (*pb.SkillVersions, error)
	stage    func(context.Context, *pb.SkillWrite, []byte) (*pb.SkillRecord, error)
	save     func(context.Context, *pb.SkillWrite) (*pb.SkillRecord, error)
	resolve  func(context.Context, *pb.ConfigurationChange) (*pb.SkillRecord, error)
	remove   func(context.Context, *pb.ConfigurationChange) (*pb.SkillDeletion, error)
	export   func(context.Context, *pb.ExportSkillsRequest) (*http.Response, error)
}

func (s *Service) skillTarget(a resourceAccess) (skillTarget, error) {
	if a.installationID == "" {
		target := configuration.Target{Reader: s.kube.authorityReader(), Writer: s.kube.client}
		local := runtime.HostedSkills(target, s.kube.client, s.storage.skills, a.namespace, a.owner)
		return skillTarget{
			list:     local.List,
			versions: local.Versions,
			stage: func(ctx context.Context, req *pb.SkillWrite, archive []byte) (*pb.SkillRecord, error) {
				return local.Stage(ctx, req, bytes.NewReader(archive))
			},
			save:    local.Save,
			resolve: local.Resolve,
			remove:  local.Delete,
			export:  local.Export,
		}, nil
	}
	conn, err := s.clusterConn(a.installationID)
	if err != nil {
		return skillTarget{}, err
	}
	remote := pb.NewSkillsClient(conn)
	return skillTarget{
		list:     remoteCall(remote.List),
		versions: remoteCall(remote.Versions),
		stage: func(ctx context.Context, req *pb.SkillWrite, archive []byte) (*pb.SkillRecord, error) {
			return runtime.StageRemoteSkill(ctx, conn, req, archive)
		},
		save:    remoteCall(remote.Save),
		resolve: remoteCall(remote.Resolve),
		remove:  remoteCall(remote.Delete),
		export: func(ctx context.Context, req *pb.ExportSkillsRequest) (*http.Response, error) {
			return runtime.ExportRemoteSkills(ctx, conn, req)
		},
	}, nil
}

func (s *Service) skillAccess(ctx context.Context, workspaceID, name string, operation authorization.Operation) (resourceAccess, *apiutil.APIError) {
	return s.configurationAccess(ctx, workspaceID, name, operation, false, s.requireSkillCreator)
}

func (s *Service) requireSkillCreator(ctx context.Context, a resourceAccess, name string) *apiutil.APIError {
	record, apiErr := s.skillRecord(ctx, a, name)
	if apiErr != nil {
		return apiErr
	}
	if record.CreatedBy != a.userID {
		return resourceForbidden(errors.New("skill creator privilege is missing"))
	}
	return nil
}

// skillError hides Hosted's internal failures. A customer cluster's are its
// administrator's to fix, so callers learn that the cluster cannot answer.
func skillError(a resourceAccess, err error) *apiutil.APIError {
	if _, known := status.FromError(err); !known && a.installationID == "" {
		return apiutil.RequestFailed(err)
	}
	return configurationError(err)
}

func (s *Service) listSkillRecords(ctx context.Context, a resourceAccess, req *pb.ListSkillRequest) ([]*pb.SkillRecord, *apiutil.APIError) {
	target, err := s.skillTarget(a)
	if err != nil {
		return nil, configurationError(err)
	}
	req.Scope = a.configurationScope()
	var records []*pb.SkillRecord
	for {
		page, err := target.list(ctx, req)
		if err != nil {
			return nil, skillError(a, err)
		}
		records = append(records, page.Items...)
		if page.NextPageToken == "" {
			return records, nil
		}
		if page.NextPageToken == req.PageToken {
			return nil, configurationError(status.Error(codes.Unavailable, "Skill list did not advance"))
		}
		req.PageToken = page.NextPageToken
	}
}

// skillRecord reads one skill that the scope itself owns.
func (s *Service) skillRecord(ctx context.Context, a resourceAccess, name string) (*pb.SkillRecord, *apiutil.APIError) {
	records, apiErr := s.listSkillRecords(ctx, a, &pb.ListSkillRequest{Name: name})
	if apiErr != nil {
		return nil, apiErr
	}
	if len(records) != 1 {
		return nil, apiutil.NotFound("skill not found", errBadRequest)
	}
	return records[0], nil
}

func skillRecordRevision(record *pb.SkillRecord) string {
	return configuration.Revision(new(recordMeta(record)))
}

func (s *Service) skillViews(ctx context.Context, a resourceAccess, records []*pb.SkillRecord) ([]gatewayapi.Skill, error) {
	users := make([]string, 0, len(records)*2)
	for _, record := range records {
		users = append(users, record.CreatedBy, record.LastModifiedBy)
	}
	actors, err := s.resourceActors(ctx, users...)
	if err != nil {
		return nil, err
	}
	own := resourceScope(a.workspaceID)
	canCreate := a.allows(authorization.OperationCreateSkill)
	canModify := a.allows(authorization.OperationUpdateSkill)
	canDelete := a.allows(authorization.OperationDeleteSkill)
	views := make([]gatewayapi.Skill, len(records))
	for i, record := range records {
		refs := skillReferences(record)
		inherited := record.ResourceScope != string(own)
		creator := canCreate && record.CreatedBy == a.userID
		views[i] = gatewayapi.Skill{
			Revision:       skillRecordRevision(record),
			Name:           record.Name,
			Scope:          gatewayapi.ResourceScope(record.ResourceScope),
			CreatedBy:      actors[record.CreatedBy],
			LastModifiedBy: actors[record.LastModifiedBy],
			CanModify:      !inherited && (canModify || creator),
			CanDelete:      !inherited && (canDelete || creator),
			Description:    record.Description,
			Version:        record.Version,
			Agents:         refs.Agents,
			Sandboxes:      refs.Sandboxes,
			CreatedAt:      record.CreatedAt.AsTime(),
		}
	}
	return views, nil
}

// skillStates lists what the scope's cluster last confirmed.
func (s *Service) skillStates(w http.ResponseWriter, r *http.Request, a resourceAccess, offset, limit int) {
	rows, err := s.confirmedConfigurations(r.Context(), a, skillConfiguration)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	states := make([]gatewayapi.SkillState, len(rows))
	for i, row := range rows {
		states[i] = gatewayapi.SkillState{
			Name:        row.Name,
			Revision:    row.Revision,
			State:       row.State,
			ConfirmedAt: row.ConfirmedAt,
		}
	}
	page, next := offsetPage(states, offset, limit)
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListImmutableSkillSummariesResponse{
		Skills:        []gatewayapi.ImmutableSkillSummary{},
		Summaries:     &page,
		NextPageToken: next,
	})
}

// skillRevision returns the revision a change applies to. A repeated request
// keeps the one its first attempt used.
func (s *Service) skillRevision(ctx context.Context, a resourceAccess, name string, id uuid.UUID, match *string) (string, *apiutil.APIError) {
	if match != nil {
		return *match, nil
	}
	attempted, err := s.attemptedRevision(ctx, id)
	if err != nil {
		return "", apiutil.RequestFailed(err)
	}
	if attempted != "" {
		return attempted, nil
	}
	record, apiErr := s.skillRecord(ctx, a, name)
	if apiErr != nil {
		return "", apiErr
	}
	return skillRecordRevision(record), nil
}

// skillChange is one skill of a request. Its operation ID and content never
// change, so every step of it can be repeated.
type skillChange struct {
	access   resourceAccess
	id       uuid.UUID
	name     string
	revision string
	write    *pb.SkillWrite
	archive  []byte
	row      gatewaydb.ConfigurationChange
}

// planSkillImport checks every decision before anything is reserved.
func (s *Service) planSkillImport(ctx context.Context, a resourceAccess, id uuid.UUID, bundle skill.Bundle, actions map[string]skill.DecisionAction) ([]*skillChange, *apiutil.APIError) {
	records, apiErr := s.listSkillRecords(ctx, a, &pb.ListSkillRequest{})
	if apiErr != nil {
		return nil, apiErr
	}
	existing := make(map[string]*pb.SkillRecord, len(records))
	for _, record := range records {
		existing[record.Name] = record
	}
	canModify := a.allows(authorization.OperationUpdateSkill)
	changes := make([]*skillChange, 0, len(bundle.Skills))
	for _, tree := range bundle.Skills {
		var archive bytes.Buffer
		if err := (skill.Bundle{Skills: []skill.Tree{tree}}).WriteZIP(&archive); err != nil {
			return nil, apiutil.RequestFailed(err)
		}
		digest := sha256.Sum256(archive.Bytes())
		change := &skillChange{
			access:  a,
			id:      uuid.NewSHA1(id, []byte("import/"+tree.Name)),
			name:    tree.Name,
			write:   &pb.SkillWrite{ArchiveDigest: hex.EncodeToString(digest[:])},
			archive: archive.Bytes(),
		}
		overwrite := actions[tree.Name] == skill.DecisionOverwrite
		record := existing[tree.Name]
		if overwrite {
			change.access.operation = authorization.OperationUpdateSkill
		}
		changes = append(changes, change)
		_, err := s.db.queries.ConfigurationAttempt(ctx, change.id)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, apiutil.RequestFailed(err)
		}
		repeated := err == nil
		switch {
		case !repeated && overwrite && record == nil:
			return nil, apiutil.NewError(http.StatusConflict, "decision_conflict", "overwrite destination does not exist", errBadRequest)
		case !repeated && !overwrite && record != nil:
			return nil, apiutil.NewError(http.StatusConflict, "decision_conflict", "create destination already exists", errBadRequest)
		case overwrite && !canModify && (record == nil || record.CreatedBy != a.userID):
			denied := change.access
			denied.authorized = false
			return nil, s.recordRejection(ctx, denied, tree.Name, resourceForbidden(errors.New("skill creator privilege is missing")))
		}
		if overwrite {
			if change.revision, apiErr = s.skillRevision(ctx, a, tree.Name, change.id, nil); apiErr != nil {
				return nil, apiErr
			}
		}
	}
	return changes, nil
}

// saveSkills reserves every change, stores what they need and only then
// activates them. A failure the target confirmed releases the rest. After any
// other failure the same request can be repeated.
func (s *Service) saveSkills(ctx context.Context, a resourceAccess, changes []*skillChange) *apiutil.APIError {
	target, err := s.skillTarget(a)
	if err != nil {
		return configurationError(err)
	}
	if a.installationID != "" {
		if apiErr := s.configurationReady(ctx, a); apiErr != nil {
			return apiErr
		}
	}
	fail := func(apiErr *apiutil.APIError) *apiutil.APIError {
		if apiErr.Status < http.StatusInternalServerError {
			s.releaseSkills(context.WithoutCancel(ctx), changes)
		}
		return apiErr
	}
	for _, change := range changes {
		action := "edit"
		if change.revision == "" {
			action = "create"
		}
		row, _, apiErr := s.reserveConfiguration(
			ctx, change.access, skillConfiguration, change.name, action, change.id, change.revision, change.write,
		)
		if apiErr != nil {
			return fail(apiErr)
		}
		change.row = row
	}
	for _, change := range changes {
		if change.row.Outcome != "pending" || change.row.Action == "edit" && change.archive == nil {
			continue
		}
		if apiErr := s.stageSkill(ctx, target, change); apiErr != nil {
			return fail(apiErr)
		}
	}
	for _, change := range changes {
		if change.row.Outcome != "pending" {
			continue
		}
		change.write.Change = configurationChange(change.access, change.row)
		record, err := target.save(ctx, change.write)
		if err != nil {
			return fail(s.failedConfiguration(ctx, change.row, err))
		}
		if apiErr := s.savedSkill(ctx, change.access, change.row, record); apiErr != nil {
			return apiErr
		}
		change.row.Outcome = "saved"
	}
	return nil
}

func (s *Service) stageSkill(ctx context.Context, target skillTarget, change *skillChange) *apiutil.APIError {
	reservation := configurationChange(change.access, change.row)
	if change.row.Action == "create" {
		// Stage recovers the skill it created before a reply was lost.
		reservation.Uid, reservation.Generation = "", 0
	}
	change.write.Change = reservation
	record, err := target.stage(ctx, change.write, change.archive)
	if err != nil {
		return s.failedConfiguration(ctx, change.row, err)
	}
	bound := change.row.Uid == "" || record.Uid == change.row.Uid
	if record.Name != change.name || record.Uid == "" || record.ResourceId != change.row.ResourceID || !bound {
		return configurationConflict()
	}
	if change.row.Uid != "" {
		return nil
	}
	row, err := s.db.queries.BindConfiguration(ctx, gatewaydb.BindConfigurationParams{
		OperationID: change.row.OperationID,
		Uid:         record.Uid,
		Generation:  record.Generation,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return configurationConflict()
	}
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	change.row = row
	return nil
}

// releaseSkills closes the changes of a refused request. The repair job
// finishes any that cannot be closed now.
func (s *Service) releaseSkills(ctx context.Context, changes []*skillChange) {
	for _, change := range changes {
		// Closing changes the skill's revision. An edit that stored nothing has
		// nothing to close.
		stored := change.row.Action == "create" || change.archive != nil
		if stored && change.row.Outcome == "pending" {
			_ = s.repairSkill(ctx, change.access, change.row)
		}
	}
}

func (s *Service) savedSkill(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange, record *pb.SkillRecord) *apiutil.APIError {
	if !confirms(record, row) {
		return configurationConflict()
	}
	return s.settleConfiguration(ctx, a, row, "saved", skillRecordRevision(record), "ready")
}

func (s *Service) repairSkill(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	a.eventTarget = gatewaydb.EventTrailTargetSkill
	switch row.Action {
	case "delete":
		a.operation = authorization.OperationDeleteSkill
		return s.removeSkill(ctx, a, row, s.refuseSkillDeletion)
	case "create":
		a.operation = authorization.OperationCreateSkill
		// Binding and abandonment contend on the same pending, unbound row. The
		// target collects a stage that nothing bound.
		if row.Uid == "" {
			return s.completeConfiguration(ctx, row, "rejected", "")
		}
	default:
		a.operation = authorization.OperationUpdateSkill
	}
	target, err := s.skillTarget(a)
	if err != nil {
		return configurationError(err)
	}
	record, err := target.resolve(ctx, configurationChange(a, row))
	if err != nil {
		return s.failedConfiguration(ctx, row, err)
	}
	return s.savedSkill(ctx, a, row, record)
}

func (s *Service) checkSkillDeletion(ctx context.Context, a resourceAccess, name string) *apiutil.APIError {
	conflict, err := s.selectedOrganizationResourceConflict(ctx, a, api.OrganizationResourceKindSkill, name)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	if conflict != nil {
		return conflict
	}
	records, apiErr := s.listSkillRecords(ctx, a, &pb.ListSkillRequest{Name: name})
	if apiErr != nil && a.installationID != "" && apiErr.Status == http.StatusServiceUnavailable {
		// A deletion is accepted offline. The cluster checks again on delivery.
		return nil
	}
	if apiErr != nil || len(records) == 0 {
		return apiErr
	}
	var consumers []string
	for _, agent := range records[0].Agents {
		consumers = append(consumers, "Agent "+agent)
	}
	for _, sandbox := range records[0].Sandboxes {
		consumers = append(consumers, "Sandbox "+sandbox)
	}
	if len(consumers) == 0 {
		return nil
	}
	return skillInUse(runtime.SkillInUse(name, consumers))
}

func skillInUse(err error) *apiutil.APIError {
	return apiutil.NewError(http.StatusConflict, "skill_in_use", status.Convert(err).Message(), err)
}

// refuseSkillDeletion closes an accepted deletion that its target refused. No
// request is left to report the refusal, so its event commits with the decision.
func (s *Service) refuseSkillDeletion(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	event, err := resourceEvent(a, a.eventTarget, row.Name, row.ResourceID, a.auditAction(), gatewaydb.EventTrailResultFailed)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	event.ID = "event-trail-" + row.OperationID.String()
	err = pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		_, err := q.CompleteConfiguration(ctx, gatewaydb.CompleteConfigurationParams{
			OperationID: row.OperationID,
			Uid:         row.Uid,
			Outcome:     "rejected",
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		_, err = q.GatewayCreateEventTrailEvent(ctx, event)
		return err
	})
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	return nil
}

// rejectSkillDeletion closes a refused deletion whose request reports it.
func (s *Service) rejectSkillDeletion(ctx context.Context, _ resourceAccess, row gatewaydb.ConfigurationChange) *apiutil.APIError {
	return s.completeConfiguration(ctx, row, "rejected", "")
}

func (s *Service) removeSkill(ctx context.Context, a resourceAccess, row gatewaydb.ConfigurationChange, refuse func(context.Context, resourceAccess, gatewaydb.ConfigurationChange) *apiutil.APIError) *apiutil.APIError {
	if row.Outcome == "deleted" {
		return nil
	}
	target, err := s.skillTarget(a)
	if err != nil {
		return configurationError(err)
	}
	deletion, err := target.remove(ctx, configurationChange(a, row))
	if err != nil {
		failure := configurationError(err)
		if failure.Status >= http.StatusInternalServerError || failure.Status == http.StatusForbidden {
			return failure
		}
		if apiErr := refuse(ctx, a, row); apiErr != nil {
			return apiErr
		}
		if status.Code(err) == codes.FailedPrecondition {
			return skillInUse(err)
		}
		return failure
	}
	if !deletion.Complete {
		return configurationError(status.Error(codes.Unavailable, "Removing the skill's stored versions"))
	}
	return s.settleConfiguration(ctx, a, row, "deleted", "", "")
}

// attachSkills adds refs to an agent. It does nothing when a repeated request
// finds them attached.
func (s *Service) attachSkills(ctx context.Context, a resourceAccess, name string, id uuid.UUID, refs []gatewayapi.ResourceReference) error {
	before, apiErr := s.readAgent(ctx, a, name)
	if apiErr != nil {
		return apiErr
	}
	current := resourceReferencesFromCRD(before.Spec.Skills)
	merged := slices.Concat(current, refs)
	slices.SortFunc(merged, func(a, b gatewayapi.ResourceReference) int {
		return strings.Compare(string(a.Scope)+"/"+a.Name, string(b.Scope)+"/"+b.Name)
	})
	merged = slices.Compact(merged)
	if len(merged) == len(current) {
		return nil
	}
	data, err := json.Marshal(gatewayapi.UpdateAgentRequest{Skills: &merged})
	if err != nil {
		return err
	}
	write := &pb.AgentWrite{SettingsJson: data}
	a.operation = authorization.OperationUpdateAgent
	change, fresh, apiErr := s.reserveConfiguration(ctx, a, agentConfiguration, name, "edit", id, configuration.Revision(before), write)
	if apiErr != nil {
		return apiErr
	}
	_, agt, apiErr := s.submitAgent(ctx, a, change, fresh, write, before)
	if apiErr != nil {
		return apiErr
	}
	if a.installationID == "" {
		s.kube.resolver.agents.publish(agt, false)
	}
	return nil
}
