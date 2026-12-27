package gateway

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/scope"
	"github.com/accuknox/agentz/internal/skill"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

var (
	errMultipleSkillUploadFiles = errors.New("skill upload contains multiple files")
	errSkillImportFieldTooLarge = errors.New("skill import field is too large")
)

// ListSkills handles GET /api/skill.
func (s *Service) ListSkills(w http.ResponseWriter, r *http.Request, params gatewayapi.ListSkillsParams) {
	access, req, apiErr := s.skillListRequest(r.Context(), params.XAgentZWorkspaceID, params.AgentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit := pageLimit(params.Limit)
	offset, apiErr := decodeOffsetPageToken(params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	records, apiErr := s.listSkillRecords(r.Context(), access, req)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	byVersion := ptr.Deref(params.SortBy, "") == gatewayapi.ListSkillsParamsSortByImmutableSkillSortVersion
	sortSkillRecords(records, ptr.Deref(params.SortOrder, "") == gatewayapi.ListSkillsParamsSortOrderDesc, func(a, b *pb.SkillRecord) int {
		if byVersion {
			return cmp.Compare(a.Version, b.Version)
		}
		return cmp.Compare(a.Name, b.Name)
	})
	page, next := offsetPage(records, offset, limit)
	skills, err := s.skillViews(r.Context(), access, page)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListSkillsResponse{Skills: skills, NextPageToken: next})
}

func (s *Service) skillListRequest(ctx context.Context, workspaceID *string, agent *string) (resourceAccess, *pb.ListSkillRequest, *apiutil.APIError) {
	access, apiErr := s.skillAccess(ctx, ptr.Deref(workspaceID, ""), "", authorization.OperationListSkills)
	if apiErr != nil {
		return access, nil, apiErr
	}
	req := &pb.ListSkillRequest{Inherited: true}
	if agent != nil {
		if req.Agent, apiErr = validAgentName(*agent, "agent_name"); apiErr != nil {
			return access, nil, apiErr
		}
	}
	return access, req, nil
}

// sortSkillRecords breaks ties by name and then by scope.
func sortSkillRecords(records []*pb.SkillRecord, descending bool, order func(a, b *pb.SkillRecord) int) {
	slices.SortFunc(records, func(a, b *pb.SkillRecord) int {
		result := order(a, b)
		if descending {
			result = -result
		}
		return cmp.Or(result, cmp.Compare(a.Name, b.Name), cmp.Compare(a.ResourceScope, b.ResourceScope))
	})
}

// CreateSkill handles POST /api/skill.
func (s *Service) CreateSkill(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateSkillParams) {
	var req gatewayapi.CreateSkillRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	access, apiErr := s.skillAccess(r.Context(), ptr.Deref(params.XAgentZWorkspaceID, ""), req.Name, authorization.OperationCreateSkill)
	if apiErr != nil {
		s.rejectResource(w, r, access, req.Name, apiErr)
		return
	}
	fields := validateSkillName("name", req.Name)
	fields = append(fields, validateSkillDescription(req.Description)...)
	if req.Version < 1 {
		fields = append(fields, gatewayapi.FieldError{Field: "version", Message: "must be at least 1"})
	}
	if len(fields) > 0 {
		apiutil.WriteError(w, r, invalidRequest(fields...))
		return
	}
	s.writeSkill(w, r, http.StatusCreated, &skillChange{
		access: access,
		id:     ptr.Deref(params.IdempotencyKey, uuid.New()),
		name:   req.Name,
		write:  &pb.SkillWrite{Description: &req.Description, Version: req.Version},
	})
}

// UpdateSkill handles PUT /api/skill/{skillName}.
func (s *Service) UpdateSkill(w http.ResponseWriter, r *http.Request, skillName gatewayapi.SkillNamePath, params gatewayapi.UpdateSkillParams) {
	access, apiErr := s.skillAccess(r.Context(), ptr.Deref(params.XAgentZWorkspaceID, ""), skillName, authorization.OperationUpdateSkill)
	if apiErr != nil {
		s.rejectResource(w, r, access, skillName, apiErr)
		return
	}
	var req gatewayapi.UpdateSkillRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	fields := validateSkillName("skillName", skillName)
	if req.Version < 1 {
		fields = append(fields, gatewayapi.FieldError{Field: "version", Message: "must be at least 1"})
	}
	if req.Description != nil {
		fields = append(fields, validateSkillDescription(*req.Description)...)
	}
	if len(fields) > 0 {
		apiutil.WriteError(w, r, invalidRequest(fields...))
		return
	}
	id := ptr.Deref(params.IdempotencyKey, uuid.New())
	revision, apiErr := s.skillRevision(r.Context(), access, skillName, id, params.IfMatch)
	if apiErr != nil {
		s.rejectResource(w, r, access, skillName, apiErr)
		return
	}
	s.writeSkill(w, r, http.StatusOK, &skillChange{
		access:   access,
		id:       id,
		name:     skillName,
		revision: revision,
		write:    &pb.SkillWrite{Description: req.Description, Version: req.Version},
	})
}

func (s *Service) writeSkill(w http.ResponseWriter, r *http.Request, code int, change *skillChange) {
	if apiErr := s.saveSkills(r.Context(), change.access, []*skillChange{change}); apiErr != nil {
		s.rejectResource(w, r, change.access, change.name, apiErr)
		return
	}
	record, apiErr := s.skillRecord(r.Context(), change.access, change.name)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	views, err := s.skillViews(r.Context(), change.access, []*pb.SkillRecord{record})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, code, views[0])
}

// DeleteSkill handles DELETE /api/skill/{skillName}.
func (s *Service) DeleteSkill(w http.ResponseWriter, r *http.Request, skillName gatewayapi.SkillNamePath, params gatewayapi.DeleteSkillParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	s.deleteSkills(w, r, workspaceID, ptr.Deref(params.IdempotencyKey, uuid.New()), params.IfMatch, []string{skillName})
}

// DeleteImmutableSkills handles DELETE /api/skill.
func (s *Service) DeleteImmutableSkills(w http.ResponseWriter, r *http.Request, params gatewayapi.DeleteImmutableSkillsParams) {
	var req gatewayapi.DeleteSkillsRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if err := skill.ValidateNames(req.SkillNames); err != nil {
		apiutil.WriteError(w, r, apiutil.BadRequest("skill_names is invalid", err))
		return
	}
	names := slices.Sorted(slices.Values(req.SkillNames))
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	s.deleteSkills(w, r, workspaceID, ptr.Deref(params.IdempotencyKey, uuid.New()), nil, names)
}

// deleteSkills refuses the whole request if any skill is still in use.
func (s *Service) deleteSkills(w http.ResponseWriter, r *http.Request, workspaceID string, id uuid.UUID, revision *string, names []string) {
	ctx := r.Context()
	changes := make([]*skillChange, 0, len(names))
	for _, name := range names {
		access, apiErr := s.skillAccess(ctx, workspaceID, name, authorization.OperationDeleteSkill)
		if apiErr != nil {
			s.rejectResource(w, r, access, name, apiErr)
			return
		}
		if fields := validateSkillName("skillName", name); len(fields) > 0 {
			apiutil.WriteError(w, r, invalidRequest(fields...))
			return
		}
		change := &skillChange{
			access: access,
			id:     uuid.NewSHA1(id, []byte("delete/"+name)),
			name:   name,
		}
		change.revision, apiErr = s.skillRevision(ctx, access, name, change.id, revision)
		if apiErr != nil {
			s.rejectResource(w, r, access, name, apiErr)
			return
		}
		if apiErr := s.checkSkillDeletion(ctx, access, name); apiErr != nil {
			s.rejectResource(w, r, access, name, apiErr)
			return
		}
		changes = append(changes, change)
	}
	code := http.StatusNoContent
	for _, change := range changes {
		row, apiErr := s.reserveConfigurationDelete(ctx, change.access, skillConfiguration, change.name, change.id, change.revision)
		if apiErr == nil {
			apiErr = s.removeSkill(ctx, change.access, row, s.rejectSkillDeletion)
		}
		if apiErr != nil && apiErr.Status == http.StatusServiceUnavailable {
			code = http.StatusAccepted
			continue
		}
		if apiErr != nil {
			s.rejectResource(w, r, change.access, change.name, apiErr)
			return
		}
	}
	w.WriteHeader(code)
}

// GetSkillReferences handles GET /api/skill/{skillName}/references.
func (s *Service) GetSkillReferences(w http.ResponseWriter, r *http.Request, skillName gatewayapi.SkillNamePath, params gatewayapi.GetSkillReferencesParams) {
	access, apiErr := s.skillAccess(r.Context(), ptr.Deref(params.XAgentZWorkspaceID, ""), "", authorization.OperationListSkills)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if fields := validateSkillName("skillName", skillName); len(fields) > 0 {
		apiutil.WriteError(w, r, invalidRequest(fields...))
		return
	}
	records, apiErr := s.listSkillRecords(r.Context(), access, &pb.ListSkillRequest{Name: skillName, Inherited: true})
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	for _, record := range records {
		if record.ResourceScope == string(params.Scope) {
			apiutil.WriteJSON(w, http.StatusOK, skillReferences(record))
			return
		}
	}
	apiutil.WriteError(w, r, apiutil.NotFound("skill not found", errBadRequest))
}

func skillReferences(record *pb.SkillRecord) gatewayapi.SkillReferences {
	return gatewayapi.SkillReferences{
		Agents:    append([]gatewayapi.AgentName{}, record.Agents...),
		Sandboxes: append([]gatewayapi.SandboxName{}, record.Sandboxes...),
	}
}

func validateSkillName(field string, name string) []gatewayapi.FieldError {
	if err := skill.ValidateName(name); err != nil {
		return []gatewayapi.FieldError{{Field: field, Message: err.Error()}}
	}
	return []gatewayapi.FieldError{}
}

func validateSkillDescription(description string) []gatewayapi.FieldError {
	fields := []gatewayapi.FieldError{}
	if strings.TrimSpace(description) == "" {
		fields = append(fields, gatewayapi.FieldError{Field: "description", Message: "required"})
	}
	if len(description) > 1024 {
		fields = append(fields, gatewayapi.FieldError{
			Field:   "description",
			Message: "must be at most 1024 characters",
		})
	}
	return fields
}

func (s *Service) validateSkillRefs(ctx context.Context, namespace string, refs []gatewayapi.ResourceReference) ([]gatewayapi.FieldError, error) {
	fields := []gatewayapi.FieldError{}
	seen := map[gatewayapi.ResourceReference]int{}
	for i, ref := range refs {
		name := ref.Name
		field := fmt.Sprintf("skills[%d].name", i)
		if name == "" {
			fields = append(fields, gatewayapi.FieldError{Field: field, Message: "required"})
			continue
		}
		if first, ok := seen[ref]; ok {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("skills[%d]", i),
				Message: fmt.Sprintf("duplicate value %q first seen at index %d", name, first),
			})
			continue
		}
		seen[ref] = i
		itemFields := validateSkillName(field, name)
		fields = append(fields, itemFields...)
		if len(itemFields) > 0 {
			continue
		}
		ns, err := scope.SelectedNamespace(ctx, s.kube.client, namespace, scope.Selection{
			Scope: agentzv1alpha1.ResourceScope(ref.Scope),
			Kind:  agentzv1alpha1.OrganizationResourceKindSkill,
			Name:  name,
		})
		if err != nil {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("skills[%d].scope", i),
				Message: "scope is not available from the selected Sandbox scope",
			})
			continue
		}
		skill := &agentzv1alpha1.Skill{}
		key := types.NamespacedName{Name: name, Namespace: ns}
		if err := s.kube.client.Get(ctx, key, skill); err != nil {
			if apierrors.IsNotFound(err) {
				fields = append(fields, gatewayapi.FieldError{Field: field, Message: "skill not found"})
				continue
			}
			return nil, fmt.Errorf("get skill %q: %w", name, err)
		}
		if configuration.Staged(skill) {
			fields = append(fields, gatewayapi.FieldError{Field: field, Message: "skill not found"})
			continue
		}
		if !skill.DeletionTimestamp.IsZero() {
			fields = append(fields, gatewayapi.FieldError{
				Field:   field,
				Message: fmt.Sprintf("skill %q is being deleted", name),
			})
		}
	}
	return fields, nil
}

const maxSkillUploadBytes = 10 << 20

// PreviewMutableSkillImport handles POST /api/agent/skill/import/preview.
func (s *Service) PreviewMutableSkillImport(w http.ResponseWriter, r *http.Request, _ gatewayapi.PreviewMutableSkillImportParams) {
	bundle, apiErr := readSkillUpload(w, r)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	names, apiErr := readSkillImportAgentNames(r, true)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	agents, apiErr := s.resolveSkillImportAgents(r.Context(), names)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	conflicts := make(map[string][]gatewayapi.AgentName, len(bundle.Skills))
	for i, agent := range agents {
		mutable, err := s.mutableSkillNames(r.Context(), agent, names[i])
		if err != nil {
			apiutil.WriteError(w, r, agentFileError(err))
			return
		}
		for _, tree := range bundle.Skills {
			if mutable[tree.Name] {
				conflicts[tree.Name] = append(conflicts[tree.Name], names[i])
			}
		}
	}

	items := make([]gatewayapi.MutableSkillImportPreviewItem, 0, len(bundle.Skills))
	for _, tree := range bundle.Skills {
		items = append(items, gatewayapi.MutableSkillImportPreviewItem{
			Name:           tree.Name,
			ConflictAgents: append([]gatewayapi.AgentName{}, conflicts[tree.Name]...),
		})
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.MutableSkillImportPreviewResponse{Skills: items})
}

// ImportMutableSkills handles POST /api/agent/skill/import.
func (s *Service) ImportMutableSkills(w http.ResponseWriter, r *http.Request, _ gatewayapi.ImportMutableSkillsParams) {
	bundle, apiErr := readSkillUpload(w, r)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	names, apiErr := readSkillImportAgentNames(r, true)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	bundle, decisions, apiErr := readSkillImportDecisions(r, bundle)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	agents, apiErr := s.resolveSkillImportAgents(r.Context(), names)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	var archive bytes.Buffer
	if err := bundle.WriteZIP(&archive); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("create canonical skill archive: %w", err)))
		return
	}
	actions := skillDecisionActions(decisions)
	plans := make([][]byte, len(agents))
	for i, agent := range agents {
		existing, err := s.mutableSkillNames(r.Context(), agent, names[i])
		if err != nil {
			apiutil.WriteError(w, r, agentFileError(err))
			return
		}
		plan := make([]skill.Decision, 0, len(bundle.Skills))
		for _, tree := range bundle.Skills {
			action := skill.DecisionCreate
			if actions[tree.Name] == skill.DecisionOverwrite && existing[tree.Name] {
				action = skill.DecisionOverwrite
			}
			plan = append(plan, skill.Decision{Action: action, Name: tree.Name})
		}
		if plans[i], err = json.Marshal(plan); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("encode skill decisions: %w", err)))
			return
		}
	}

	results := make([]gatewayapi.SkillImportAgentResult, len(agents))
	var group errgroup.Group
	// A customer cluster carries few transfers at once.
	if len(agents) > 0 && agents[0].installationID != "" {
		group.SetLimit(1)
	}
	for i, agent := range agents {
		group.Go(func() error {
			err := s.importMutableSkillArchive(r.Context(), agent, names[i], archive.Bytes(), plans[i])
			results[i] = skillImportResult(names[i], err)
			return nil
		})
	}
	_ = group.Wait()

	imported := make([]gatewayapi.SkillName, 0, len(bundle.Skills))
	for _, tree := range bundle.Skills {
		imported = append(imported, tree.Name)
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.SkillImportResponse{Skills: imported, Agents: results})
}

// PreviewImmutableSkillImport handles POST /api/skill/import/preview.
func (s *Service) PreviewImmutableSkillImport(w http.ResponseWriter, r *http.Request, params gatewayapi.PreviewImmutableSkillImportParams) {
	access, apiErr := s.skillAccess(r.Context(), ptr.Deref(params.XAgentZWorkspaceID, ""), "", authorization.OperationListSkills)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	bundle, apiErr := readSkillUpload(w, r)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	records, apiErr := s.listSkillRecords(r.Context(), access, &pb.ListSkillRequest{})
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	items := make([]gatewayapi.ImmutableSkillImportPreviewItem, 0, len(bundle.Skills))
	for _, tree := range bundle.Skills {
		items = append(items, gatewayapi.ImmutableSkillImportPreviewItem{
			Name:     tree.Name,
			Conflict: slices.ContainsFunc(records, func(item *pb.SkillRecord) bool { return item.Name == tree.Name }),
		})
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ImmutableSkillImportPreviewResponse{Skills: items})
}

// ImportImmutableSkills handles POST /api/skill/import. Repeating a request with
// its Idempotency-Key finishes the skills that are not saved yet.
func (s *Service) ImportImmutableSkills(w http.ResponseWriter, r *http.Request, params gatewayapi.ImportImmutableSkillsParams) {
	ctx := r.Context()
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.skillAccess(ctx, workspaceID, "", authorization.OperationCreateSkill)
	if apiErr != nil {
		s.rejectResource(w, r, access, "import", apiErr)
		return
	}
	reject := func(apiErr *apiutil.APIError) { s.rejectResource(w, r, access, "import", apiErr) }
	bundle, apiErr := readSkillUpload(w, r)
	if apiErr != nil {
		reject(apiErr)
		return
	}
	bundle, decisions, apiErr := readSkillImportDecisions(r, bundle)
	if apiErr != nil {
		reject(apiErr)
		return
	}
	agentNames, apiErr := readSkillImportAgentNames(r, false)
	if apiErr != nil {
		reject(apiErr)
		return
	}
	if len(agentNames) > 0 && workspaceID == "" {
		reject(apiutil.BadRequest("Organisation skill imports cannot target Agents", errBadRequest))
		return
	}
	agents, apiErr := s.resolveSkillImportAgents(ctx, agentNames)
	if apiErr != nil {
		reject(apiErr)
		return
	}
	id := ptr.Deref(params.IdempotencyKey, uuid.New())
	changes, apiErr := s.planSkillImport(ctx, access, id, bundle, skillDecisionActions(decisions))
	if apiErr == nil {
		apiErr = s.saveSkills(ctx, access, changes)
	}
	if apiErr != nil {
		reject(apiErr)
		return
	}
	if apiErr := s.recordResourceSuccess(ctx, access, "import"); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	names := make([]gatewayapi.SkillName, 0, len(bundle.Skills))
	refs := make([]gatewayapi.ResourceReference, 0, len(bundle.Skills))
	for _, tree := range bundle.Skills {
		names = append(names, tree.Name)
		refs = append(refs, gatewayapi.ResourceReference{
			Scope: gatewayapi.ResourceScopeWorkspace,
			Name:  tree.Name,
		})
	}
	results := make([]gatewayapi.SkillImportAgentResult, len(agents))
	for i, agent := range agents {
		err := s.attachSkills(ctx, agent, agentNames[i], uuid.NewSHA1(id, []byte("attach/"+agentNames[i])), refs)
		results[i] = skillImportResult(agentNames[i], err)
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.SkillImportResponse{Skills: names, Agents: results})
}

// skillDecisionActions maps each import destination to its decided action.
func skillDecisionActions(decisions []skill.Decision) map[string]skill.DecisionAction {
	actions := make(map[string]skill.DecisionAction, len(decisions))
	for _, decision := range decisions {
		destination := decision.Name
		if decision.Action == skill.DecisionRename {
			destination = decision.Rename
		}
		actions[destination] = decision.Action
	}
	return actions
}

func readSkillUpload(w http.ResponseWriter, r *http.Request) (skill.Bundle, *apiutil.APIError) {
	r.Body = http.MaxBytesReader(w, r.Body, maxSkillUploadBytes+(1<<20))
	reader, err := r.MultipartReader()
	if err != nil {
		return skill.Bundle{}, apiutil.BadRequest("skill upload must be multipart", err)
	}
	values := make(map[string][]string)
	var bundle skill.Bundle
	var hasFile bool
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			status := http.StatusBadRequest
			code := "invalid_request"
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				status = http.StatusRequestEntityTooLarge
				code = "upload_too_large"
			}
			return skill.Bundle{}, apiutil.NewError(status, code, "skill upload is invalid", err)
		}
		switch {
		case part.FormName() == "file" && hasFile:
			err = errMultipleSkillUploadFiles
		case part.FormName() == "file":
			bundle, err = skill.Parse(part.FileName(), part)
			hasFile = true
		default:
			var value []byte
			value, err = io.ReadAll(io.LimitReader(part, (64<<10)+1))
			if err == nil && len(value) > 64<<10 {
				err = errSkillImportFieldTooLarge
			}
			if err == nil {
				name := part.FormName()
				values[name] = append(values[name], string(value))
			}
		}
		err = errors.Join(err, part.Close())
		if err == nil {
			continue
		}
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			message := "The skill could not be imported."
			return skill.Bundle{}, apiutil.NewError(http.StatusRequestEntityTooLarge, "upload_too_large", message, err)
		}
		invalidForm := errors.Is(err, errMultipleSkillUploadFiles) ||
			errors.Is(err, errSkillImportFieldTooLarge)
		if invalidForm {
			return skill.Bundle{}, apiutil.BadRequest("skill upload is invalid", err)
		}

		issue, ok := errors.AsType[*skill.ImportIssue](err)
		if !ok {
			return skill.Bundle{}, apiutil.RequestFailed(err)
		}

		status := http.StatusBadRequest
		code := "invalid_archive"
		fields := []gatewayapi.FieldError{{Field: "file:" + issue.Path, Message: issue.Message}}
		switch issue.Kind {
		case skill.ImportIssueUnsupportedFileType:
			code = "unsupported_file_type"
		case skill.ImportIssueInvalidTree:
			code = "invalid_skill_tree"
		case skill.ImportIssueLimitExceeded:
			status = http.StatusRequestEntityTooLarge
			code = "upload_too_large"
		case skill.ImportIssueMalformedFrontmatter,
			skill.ImportIssueInvalidName,
			skill.ImportIssueInvalidDescription,
			skill.ImportIssueInvalidUTF8:
			code = "malformed_skill_metadata"
		}
		return skill.Bundle{}, apiutil.NewError(status, code, "The skill could not be imported.", err, fields...)
	}
	if !hasFile {
		return skill.Bundle{}, apiutil.BadRequest("skill file is required", errBadRequest)
	}
	r.MultipartForm = &multipart.Form{Value: values}
	return bundle, nil
}

func readSkillImportAgentNames(r *http.Request, required bool) ([]gatewayapi.AgentName, *apiutil.APIError) {
	values := r.MultipartForm.Value["agents"]
	if (required && len(values) == 0) || len(values) > 200 {
		return nil, apiutil.BadRequest("skill import Agents are invalid", errBadRequest)
	}
	names := make([]gatewayapi.AgentName, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		name, apiErr := validAgentName(value, "agents")
		if apiErr != nil {
			return nil, apiErr
		}
		if _, ok := seen[name]; ok {
			return nil, apiutil.BadRequest("skill import Agents must be unique", errBadRequest)
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

func readSkillImportDecisions(r *http.Request, bundle skill.Bundle) (skill.Bundle, []skill.Decision, *apiutil.APIError) {
	values := r.MultipartForm.Value["decisions"]
	if len(values) != 1 {
		return skill.Bundle{}, nil, apiutil.BadRequest("skill import decisions are invalid", errBadRequest)
	}
	var decisions []skill.Decision
	if err := json.Unmarshal([]byte(values[0]), &decisions); err != nil {
		return skill.Bundle{}, nil, apiutil.BadRequest("skill import decisions are invalid", err)
	}
	decided, err := bundle.Decide(decisions)
	if err != nil {
		return skill.Bundle{}, nil, apiutil.NewError(http.StatusBadRequest, "decision_conflict", "skill import decisions conflict", err)
	}
	return decided, decisions, nil
}

// resolveSkillImportAgents authorizes each agent before anything is imported.
func (s *Service) resolveSkillImportAgents(ctx context.Context, names []gatewayapi.AgentName) ([]resourceAccess, *apiutil.APIError) {
	agents := make([]resourceAccess, 0, len(names))
	for _, name := range names {
		access, apiErr := s.resolveAgentAccess(ctx, name, authorization.OperationUseSharedAgent)
		if apiErr != nil {
			return nil, apiErr
		}
		if access.installationID != "" {
			_, apiErr = s.agentRef(ctx, access, name)
		} else if _, err := s.kube.resolver.resolveAgent(ctx, access.namespace, name); err != nil {
			apiErr = mapKubeHTTPError("get Agent", err)
		}
		if apiErr != nil {
			return nil, apiErr
		}
		agents = append(agents, access)
	}
	return agents, nil
}

func (s *Service) mutableSkillNames(ctx context.Context, agent resourceAccess, name string) (map[string]bool, error) {
	names := map[string]bool{}
	page := &pb.SkillPage{Limit: "200"}
	for {
		resp, err := s.doAgentFile(ctx, agent, name, &pb.AgentFileRequest{
			Operation: pb.AgentFileOperation_AGENT_FILE_OPERATION_LIST_SKILLS,
			Page:      page,
		}, nil)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			return nil, errors.Join(fmt.Errorf("list mutable skills returned %s", resp.Status), resp.Body.Close())
		}
		var list gatewayapi.ListMutableSkillsResponse
		decodeErr := json.NewDecoder(resp.Body).Decode(&list)
		if err := errors.Join(decodeErr, resp.Body.Close()); err != nil {
			return nil, fmt.Errorf("decode mutable skill list: %w", err)
		}
		for _, item := range list.Skills {
			names[item.Name] = true
		}
		if list.NextPageToken == "" {
			return names, nil
		}
		page.PageToken = list.NextPageToken
	}
}

// skillImportResult reports one Agent's skill import outcome.
func skillImportResult(agent string, err error) gatewayapi.SkillImportAgentResult {
	result := gatewayapi.SkillImportAgentResult{
		Agent:  agent,
		Status: gatewayapi.SkillImportAgentResultStatusSucceeded,
	}
	if err != nil {
		message := err.Error()
		result.Status = gatewayapi.SkillImportAgentResultStatusFailed
		result.Error = &message
	}
	return result
}

func (s *Service) importMutableSkillArchive(ctx context.Context, agent resourceAccess, name string, archive, decisions []byte) error {
	select {
	case s.storage.skillImports <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.storage.skillImports }()
	resp, err := s.doAgentFile(ctx, agent, name, &pb.AgentFileRequest{
		Operation:      pb.AgentFileOperation_AGENT_FILE_OPERATION_IMPORT_SKILLS,
		ContentLength:  new(int64(len(archive))),
		SkillDecisions: string(decisions),
	}, bytes.NewReader(archive))
	if err != nil {
		return err
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err := errors.Join(readErr, resp.Body.Close()); err != nil {
		return err
	}
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("mutable skill import returned %s: %s", resp.Status, body)
	}
	return nil
}

// ListImmutableSkillVersions handles GET /api/skill/{skillName}/version.
func (s *Service) ListImmutableSkillVersions(w http.ResponseWriter, r *http.Request, skillName gatewayapi.SkillNamePath, params gatewayapi.ListImmutableSkillVersionsParams) {
	access, apiErr := s.skillAccess(r.Context(), ptr.Deref(params.XAgentZWorkspaceID, ""), "", authorization.OperationListSkills)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if fields := validateSkillName("skillName", skillName); len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.BadRequest("skill name is invalid", errBadRequest, fields...))
		return
	}
	target, err := s.skillTarget(access)
	if err != nil {
		apiutil.WriteError(w, r, configurationError(err))
		return
	}
	list, err := target.versions(r.Context(), &pb.SkillVersionsRequest{
		Scope: access.configurationScope(),
		Skill: &pb.SkillRef{ResourceScope: string(params.Scope), Name: skillName},
	})
	if err != nil {
		apiutil.WriteError(w, r, skillError(access, err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, append([]int64{}, list.Versions...))
}

// ListImmutableSkillSummaries handles GET /api/skill/summary.
func (s *Service) ListImmutableSkillSummaries(w http.ResponseWriter, r *http.Request, params gatewayapi.ListImmutableSkillSummariesParams) {
	access, req, apiErr := s.skillListRequest(r.Context(), params.XAgentZWorkspaceID, params.AgentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit := pageLimit(params.Limit)
	offset, apiErr := decodeOffsetPageToken(params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	sortBy := ptr.Deref(params.SortBy, "")
	descending := ptr.Deref(params.SortOrder, "") == gatewayapi.ListImmutableSkillSummariesParamsSortOrderDesc
	req.Files = true
	if !descending && (sortBy == "" || sortBy == gatewayapi.ListImmutableSkillSummariesParamsSortBySkillSummarySortName) {
		req.FileOffset, req.FileLimit = uint64(offset), uint32(limit)
	}
	records, apiErr := s.listSkillRecords(r.Context(), access, req)
	offline := apiErr != nil && access.installationID != "" && apiErr.Status == http.StatusServiceUnavailable
	if offline && ptr.Deref(params.AllowSummary, false) {
		s.skillStates(w, r, access, offset, limit)
		return
	}
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	sortSkillRecords(records, descending, func(a, b *pb.SkillRecord) int {
		switch sortBy {
		case gatewayapi.ListImmutableSkillSummariesParamsSortBySkillSummarySortVersion:
			return cmp.Compare(a.Version, b.Version)
		case gatewayapi.ListImmutableSkillSummariesParamsSortBySkillSummarySortFileCount:
			return cmp.Compare(a.Files.GetCount(), b.Files.GetCount())
		case gatewayapi.ListImmutableSkillSummariesParamsSortBySkillSummarySortSizeBytes:
			return cmp.Compare(a.Files.GetBytes(), b.Files.GetBytes())
		case gatewayapi.ListImmutableSkillSummariesParamsSortBySkillSummarySortModifiedAt:
			// A skill without files has no date and sorts first.
			return a.Files.GetModified().AsTime().Compare(b.Files.GetModified().AsTime())
		}
		return cmp.Compare(a.Name, b.Name)
	})
	page, next := offsetPage(records, offset, limit)
	views, err := s.skillViews(r.Context(), access, page)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	items := make([]gatewayapi.ImmutableSkillSummary, len(views))
	for i, view := range views {
		items[i] = gatewayapi.ImmutableSkillSummary{
			Revision:       view.Revision,
			Name:           view.Name,
			Scope:          view.Scope,
			CreatedBy:      view.CreatedBy,
			LastModifiedBy: view.LastModifiedBy,
			CanModify:      view.CanModify,
			CanDelete:      view.CanDelete,
			Description:    view.Description,
			Version:        view.Version,
			Agents:         view.Agents,
			Sandboxes:      view.Sandboxes,
			FileCount:      int(page[i].Files.GetCount()),
			SizeBytes:      page[i].Files.GetBytes(),
		}
		if modified := page[i].Files.GetModified(); modified != nil {
			items[i].ModifiedAt = new(modified.AsTime())
		}
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListImmutableSkillSummariesResponse{
		Skills:        items,
		NextPageToken: next,
	})
}

// ExportImmutableSkills handles POST /api/skill/export.
func (s *Service) ExportImmutableSkills(w http.ResponseWriter, r *http.Request, params gatewayapi.ExportImmutableSkillsParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.skillAccess(r.Context(), workspaceID, "", authorization.OperationListSkills)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.ExportImmutableSkillsRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	export := &pb.ExportSkillsRequest{Scope: access.configurationScope()}
	names := make(map[string]struct{}, len(req.Skills))
	for _, ref := range req.Skills {
		if fields := validateSkillName("skills.name", ref.Name); len(fields) > 0 {
			apiutil.WriteError(w, r, invalidRequest(fields...))
			return
		}
		if _, exists := names[ref.Name]; exists {
			apiutil.WriteError(w, r, apiutil.BadRequest("an export cannot contain duplicate skill names across scopes", errBadRequest))
			return
		}
		names[ref.Name] = struct{}{}
		export.Skills = append(export.Skills, &pb.SkillRef{ResourceScope: string(ref.Scope), Name: ref.Name})
	}
	target, err := s.skillTarget(access)
	if err != nil {
		apiutil.WriteError(w, r, configurationError(err))
		return
	}
	ctx, cancel := s.whileAuthorized(r.Context(), func(ctx context.Context) *apiutil.APIError {
		_, apiErr := s.skillAccess(ctx, workspaceID, "", authorization.OperationListSkills)
		return apiErr
	})
	defer cancel()
	resp, err := target.export(ctx, export)
	if err != nil {
		apiutil.WriteError(w, r, skillError(access, err))
		return
	}
	writeContent(ctx, w, resp)
}
