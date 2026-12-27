package runtime

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/scope"
	"github.com/accuknox/agentz/internal/skill"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	// skillVersionClaim holds the highest version number a skill has used,
	// followed by the change that is storing it until that change is saved. A
	// number is never reused, so a delayed upload cannot mix into a later one.
	skillVersionClaim = "agentz.accuknox.com/skill-version"
	skillPageBytes    = 200 << 10
)

// LocalSkills manages the skills of the cluster it runs in.
type LocalSkills struct {
	scopedTarget
	// Lists serves reads that need no precondition.
	lists client.Reader
	store *skill.Client
}

// HostedSkills acts on a scope that the local gateway has already verified.
func HostedSkills(target configuration.Target, lists client.Reader, store *skill.Client, ns string, owner metav1.OwnerReference) *LocalSkills {
	return &LocalSkills{
		scopedTarget: hostedTarget(target, ns, owner),
		lists:        lists,
		store:        store,
	}
}

type versionClaim struct {
	version int64
	change  string
}

func claimedVersion(obj *api.Skill) versionClaim {
	number, change, _ := strings.Cut(obj.Annotations[skillVersionClaim], ":")
	version, err := strconv.ParseInt(number, 10, 64)
	if err != nil {
		return versionClaim{version: obj.Spec.Version}
	}
	return versionClaim{version: max(version, obj.Spec.Version), change: change}
}

func (c versionClaim) set(obj *api.Skill) {
	value := strconv.FormatInt(c.version, 10)
	if c.change != "" {
		value += ":" + c.change
	}
	metav1.SetMetaDataAnnotation(&obj.ObjectMeta, skillVersionClaim, value)
}

func changeMarker(change *pb.ConfigurationChange) string {
	return change.OperationId + "." + change.Digest
}

func skillRecord(obj *api.Skill, scope api.ResourceScope) *pb.SkillRecord {
	return &pb.SkillRecord{
		Name:           obj.Name,
		ResourceId:     obj.Annotations[configuration.ResourceID],
		Uid:            string(obj.UID),
		Generation:     obj.Generation,
		Decision:       obj.Annotations[configuration.Decision],
		Staged:         configuration.Staged(obj),
		CreatedAt:      timestamppb.New(obj.CreationTimestamp.Time),
		ResourceScope:  string(scope),
		Description:    obj.Spec.Description,
		Version:        obj.Spec.Version,
		CreatedBy:      obj.Spec.CreatedByUserID,
		LastModifiedBy: obj.Spec.LastModifiedByUserID,
	}
}

// List returns skills by scope and name, so a page stays correct while skills
// change.
func (s *LocalSkills) List(ctx context.Context, req *pb.ListSkillRequest) (*pb.SkillList, error) {
	meta, err := s.scope(ctx, req.GetScope())
	if err != nil {
		return nil, err
	}
	own := requestScope(req.Scope)
	organization := api.ScopeNamespace(api.ResourceScopeOrganisation, req.Scope.Workspace.OrganizationId)
	users, err := s.users(ctx, meta.Namespace, organization)
	if err != nil {
		return nil, err
	}
	var effective []api.ResourceReference
	if req.Agent != "" {
		var known bool
		effective, known = users.agents[req.Agent]
		if !known {
			return nil, status.Errorf(codes.NotFound, "Agent %s was not found", req.Agent)
		}
	}

	var found []*api.Skill
	add := func(namespace string, keep func(name string) bool) error {
		var list api.SkillList
		if err := s.lists.List(ctx, &list, client.InNamespace(namespace)); err != nil {
			return err
		}
		for i := range list.Items {
			if configuration.Live(&list.Items[i]) && keep(list.Items[i].Name) {
				found = append(found, &list.Items[i])
			}
		}
		return nil
	}
	if err := add(meta.Namespace, func(string) bool { return true }); err != nil {
		return nil, err
	}
	if req.Inherited && own == api.ResourceScopeWorkspace {
		var workspace api.Workspace
		if err := s.lists.Get(ctx, client.ObjectKey{Name: meta.Namespace}, &workspace); err != nil {
			return nil, err
		}
		selected := workspace.Spec.SelectedOrganizationResources.Names(api.OrganizationResourceKindSkill)
		if len(selected) > 0 {
			err := add(organization, func(name string) bool { return slices.Contains(selected, name) })
			if err != nil {
				return nil, err
			}
		}
	}

	page := &pb.SkillList{}
	key := func(item *pb.SkillRecord) string { return item.Name + "/" + item.ResourceScope }
	for _, obj := range found {
		ref := api.ResourceReference{Scope: own, Name: obj.Name}
		if obj.Namespace != meta.Namespace {
			ref.Scope = api.ResourceScopeOrganisation
		}
		record := skillRecord(obj, ref.Scope)
		named := req.Name == "" || req.Name == obj.Name
		if !named || key(record) <= req.PageToken || req.Agent != "" && !slices.Contains(effective, ref) {
			continue
		}
		for name, refs := range users.agents {
			if slices.Contains(refs, ref) {
				record.Agents = append(record.Agents, name)
			}
		}
		for name, refs := range users.sandboxes {
			if slices.Contains(refs, ref) {
				record.Sandboxes = append(record.Sandboxes, name)
			}
		}
		slices.Sort(record.Agents)
		slices.Sort(record.Sandboxes)
		page.Items = append(page.Items, record)
	}
	slices.SortFunc(page.Items, func(a, b *pb.SkillRecord) int { return strings.Compare(key(a), key(b)) })
	if s.hosted == nil {
		size := 0
		for i, item := range page.Items {
			size += proto.Size(item)
			if size > skillPageBytes && i > 0 {
				page.Items = page.Items[:i]
				page.NextPageToken = key(page.Items[i-1])
				break
			}
		}
	}
	if !req.Files {
		return page, nil
	}
	// Only a complete list can locate the requested range. The transport
	// cursor orders "deploy-app/" before "deploy/", unlike the public API.
	measure := page.Items
	if req.FileLimit > 0 && req.PageToken == "" && page.NextPageToken == "" {
		slices.SortFunc(measure, func(a, b *pb.SkillRecord) int {
			return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ResourceScope, b.ResourceScope))
		})
		start := min(req.FileOffset, uint64(len(measure)))
		measure = measure[start:min(start+uint64(req.FileLimit), uint64(len(measure)))]
	}
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(8)
	for _, item := range measure {
		group.Go(func() error {
			namespace := meta.Namespace
			if item.ResourceScope != string(own) {
				namespace = organization
			}
			summary, err := s.store.VersionSummary(ctx, namespace, item.Name, item.Version)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			item.Files = &pb.SkillFiles{Count: int32(summary.FileCount), Bytes: summary.SizeBytes}
			if summary.Modified != nil {
				item.Files.Modified = timestamppb.New(*summary.Modified)
			}
			return nil
		})
	}
	return page, group.Wait()
}

// skillUsers maps each agent and sandbox of a namespace to the skills it loads.
type skillUsers struct {
	agents, sandboxes map[string][]api.ResourceReference
}

func (s *LocalSkills) users(ctx context.Context, namespace, organization string) (skillUsers, error) {
	users := skillUsers{
		agents:    map[string][]api.ResourceReference{},
		sandboxes: map[string][]api.ResourceReference{},
	}
	var agents api.AgentList
	if err := s.lists.List(ctx, &agents, client.InNamespace(namespace)); err != nil {
		return users, err
	}
	load := func(namespace string) (map[string][]api.ResourceReference, error) {
		var list api.SandboxList
		if err := s.lists.List(ctx, &list, client.InNamespace(namespace)); err != nil {
			return nil, err
		}
		skills := make(map[string][]api.ResourceReference, len(list.Items))
		for _, item := range list.Items {
			if !configuration.Staged(&item) {
				skills[item.Name] = item.Spec.Skills
			}
		}
		return skills, nil
	}
	var err error
	if users.sandboxes, err = load(namespace); err != nil {
		return users, err
	}
	inherits := func(agt api.Agent) bool { return agt.Spec.SandboxRef.Scope == api.ResourceScopeOrganisation }
	var inherited map[string][]api.ResourceReference
	if slices.ContainsFunc(agents.Items, inherits) {
		if inherited, err = load(organization); err != nil {
			return users, err
		}
	}
	for _, agt := range agents.Items {
		sandboxes := users.sandboxes
		if inherits(agt) {
			sandboxes = inherited
		}
		users.agents[agt.Name] = slices.Concat(agt.Spec.Skills, sandboxes[agt.Spec.SandboxRef.Name])
	}
	return users, nil
}

func (s *LocalSkills) find(ctx context.Context, namespace string, ref *pb.SkillRef) (*api.Skill, error) {
	owner, err := scope.SelectedNamespace(ctx, s.lists, namespace, scope.Selection{
		Scope: api.ResourceScope(ref.GetResourceScope()),
		Kind:  api.OrganizationResourceKindSkill,
		Name:  ref.GetName(),
	})
	if errors.Is(err, scope.ErrNotSelected) || errors.Is(err, scope.ErrInvalidScope) {
		return nil, status.Errorf(codes.NotFound, "Skill %s is not available here", ref.GetName())
	}
	if err != nil {
		return nil, err
	}
	obj := &api.Skill{}
	err = s.lists.Get(ctx, client.ObjectKey{Namespace: owner, Name: ref.GetName()}, obj)
	if apierrors.IsNotFound(err) || err == nil && !configuration.Live(obj) {
		return nil, status.Errorf(codes.NotFound, "Skill %s was not found", ref.GetName())
	}
	return obj, err
}

// Versions returns the versions that Save can activate.
func (s *LocalSkills) Versions(ctx context.Context, req *pb.SkillVersionsRequest) (*pb.SkillVersions, error) {
	meta, err := s.scope(ctx, req.GetScope())
	if err != nil {
		return nil, err
	}
	obj, err := s.find(ctx, meta.Namespace, req.GetSkill())
	if err != nil {
		return nil, err
	}
	versions, err := s.store.Versions(ctx, obj.Namespace, obj.Name)
	if err != nil {
		return nil, err
	}
	claim := claimedVersion(obj)
	versions = slices.DeleteFunc(versions, func(version int64) bool { return claim.change != "" && version == claim.version })
	return &pb.SkillVersions{Versions: versions}, nil
}

// Stage reserves a new skill and stores the files in archive as its next
// version. Repeating it stores the same files under the same version.
func (s *LocalSkills) Stage(ctx context.Context, req *pb.SkillWrite, archive io.Reader) (*pb.SkillRecord, error) {
	change := req.GetChange()
	meta, err := s.scope(ctx, change.GetScope())
	if err != nil {
		return nil, err
	}
	if change.OperationId == "" || change.Digest == "" {
		return nil, status.Error(codes.InvalidArgument, "Invalid reservation")
	}
	saved := &api.Skill{}
	err = s.Get(ctx, client.ObjectKey{Namespace: meta.Namespace, Name: change.Name}, saved)
	if client.IgnoreNotFound(err) != nil {
		return nil, err
	}
	bound := change.Uid == "" || string(saved.UID) == change.Uid
	if err == nil && bound && saved.Annotations[configuration.ResourceID] == change.ResourceId && saved.Annotations[configuration.Decision] == changeMarker(change) {
		// The change took effect, but its reply was lost.
		return skillRecord(saved, requestScope(change.Scope)), nil
	}
	obj := &api.Skill{ObjectMeta: meta}
	obj.Name = change.Name
	tree, err := s.content(ctx, obj, req, archive)
	if err != nil {
		return nil, err
	}
	claim := versionClaim{version: req.Version}
	if change.Uid == "" {
		if tree != nil {
			versions, err := s.store.Versions(ctx, obj.Namespace, obj.Name)
			if err != nil {
				return nil, err
			}
			claim = versionClaim{version: 1, change: changeMarker(change)}
			if len(versions) > 0 {
				claim.version = versions[len(versions)-1] + 1
			}
		}
		claim.set(obj)
		obj.Spec = api.SkillSpec{
			ResourceAudit: api.ResourceAudit{
				CreatedByUserID:      change.Scope.ActorId,
				LastModifiedByUserID: change.Scope.ActorId,
			},
			Description: req.GetDescription(),
			Version:     claim.version,
			StoragePath: s.store.StoragePath(obj.Namespace, obj.Name, claim.version),
		}
		if tree != nil {
			obj.Spec.Description = tree.Description
		}
		if err := configuration.Stage(ctx, s.Target, obj, change); err != nil {
			return nil, skillError(err)
		}
		// A repeated request recovers the version its first attempt claimed.
		claim = claimedVersion(obj)
	} else if claim, err = s.claim(ctx, obj, change); err != nil {
		return nil, skillError(err)
	}
	if tree != nil {
		if err := s.store.UploadVersion(ctx, obj.Namespace, *tree, claim.version); err != nil {
			return nil, err
		}
	}
	return skillRecord(obj, requestScope(change.Scope)), nil
}

// content validates what req stores before anything is reserved for it.
func (s *LocalSkills) content(ctx context.Context, obj *api.Skill, req *pb.SkillWrite, archive io.Reader) (*skill.Tree, error) {
	if req.Version > 0 {
		_, err := s.description(ctx, obj, req.Version)
		return nil, err
	}
	hash := sha256.New()
	bundle, err := skill.ParseCanonicalZIP(io.TeeReader(archive, hash))
	if issue, ok := errors.AsType[*skill.ImportIssue](err); ok {
		return nil, status.Error(codes.InvalidArgument, issue.Error())
	}
	if err != nil {
		return nil, err
	}
	if hex.EncodeToString(hash.Sum(nil)) != req.ArchiveDigest {
		return nil, status.Error(codes.DataLoss, "The skill arrived incomplete")
	}
	if len(bundle.Skills) != 1 || bundle.Skills[0].Name != obj.Name {
		return nil, status.Error(codes.InvalidArgument, "The archive must hold the named skill")
	}
	return &bundle.Skills[0], nil
}

// claim takes the next version number of a live skill for change.
func (s *LocalSkills) claim(ctx context.Context, obj *api.Skill, change *pb.ConfigurationChange) (versionClaim, error) {
	if err := s.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
		return versionClaim{}, err
	}
	current := obj.Annotations
	bound := string(obj.UID) == change.Uid && current[configuration.ResourceID] == change.ResourceId && configuration.Live(obj)
	claim := claimedVersion(obj)
	marker := changeMarker(change)
	if bound && claim.change == marker {
		return claim, nil
	}
	if !bound || obj.Generation != change.Generation || current[configuration.Decision] != change.Predecessor {
		return versionClaim{}, status.Error(codes.Aborted, "The skill changed. Review the latest version before saving again.")
	}
	versions, err := s.store.Versions(ctx, obj.Namespace, obj.Name)
	if err != nil {
		return versionClaim{}, err
	}
	abandoned := claim
	claim.change = marker
	if len(versions) > 0 {
		claim.version = max(claim.version, versions[len(versions)-1])
	}
	claim.version++
	claim.set(obj)
	if err := s.Update(ctx, obj); err != nil {
		return versionClaim{}, err
	}
	if abandoned.change != "" {
		s.discard(ctx, obj, abandoned.version)
	}
	return claim, nil
}

func (s *LocalSkills) discard(ctx context.Context, obj *api.Skill, version int64) {
	if err := s.store.DeleteVersion(ctx, obj.Namespace, obj.Name, version); err != nil {
		slog.WarnContext(
			ctx, "delete abandoned skill version", "namespace", obj.Namespace, "skill", obj.Name, "version", version,
			"err", err,
		)
	}
}

func (s *LocalSkills) description(ctx context.Context, obj *api.Skill, version int64) (string, error) {
	description, err := s.store.VersionDescription(ctx, obj.Namespace, obj.Name, version)
	if errors.Is(err, fs.ErrNotExist) {
		return "", status.Errorf(codes.NotFound, "Version %d of skill %s is not stored", version, obj.Name)
	}
	return description, err
}

// Save activates a staged skill, the files stored by Stage, or an older version.
func (s *LocalSkills) Save(ctx context.Context, req *pb.SkillWrite) (*pb.SkillRecord, error) {
	return s.decide(ctx, req.GetChange(), func(obj *api.Skill) error {
		claim := claimedVersion(obj)
		version := req.Version
		if version == 0 {
			if claim.change != changeMarker(req.Change) {
				return status.Error(codes.Aborted, "The skill's files are not stored. Import them again.")
			}
			version = claim.version
			claim.change = ""
			claim.set(obj)
		} else if claim.change != "" && claim.version == version {
			return status.Errorf(codes.NotFound, "Version %d of skill %s is not stored", version, obj.Name)
		}
		description, err := s.description(ctx, obj, version)
		if err != nil {
			return err
		}
		if req.Description != nil {
			description = *req.Description
		}
		obj.Spec.Description = description
		obj.Spec.Version = version
		obj.Spec.StoragePath = s.store.StoragePath(obj.Namespace, obj.Name, version)
		obj.Spec.LastModifiedByUserID = req.Change.Scope.ActorId
		return nil
	})
}

// Resolve reports a save whose reply was lost, or closes it and removes what it
// stored.
func (s *LocalSkills) Resolve(ctx context.Context, change *pb.ConfigurationChange) (*pb.SkillRecord, error) {
	record, err := s.decide(ctx, change, nil)
	if status.Code(err) == codes.Aborted {
		if cleanup := s.abandon(ctx, change); cleanup != nil {
			return nil, cleanup
		}
	}
	return record, err
}

func (s *LocalSkills) abandon(ctx context.Context, change *pb.ConfigurationChange) error {
	meta, err := s.scope(ctx, change.GetScope())
	if err != nil {
		return err
	}
	obj := &api.Skill{}
	err = s.Get(ctx, client.ObjectKey{Namespace: meta.Namespace, Name: change.Name}, obj)
	if err != nil {
		return client.IgnoreNotFound(err)
	}
	closed := obj.Annotations[configuration.Decision] == "-"+changeMarker(change)
	if string(obj.UID) != change.Uid || !closed || !obj.DeletionTimestamp.IsZero() {
		return nil
	}
	if configuration.Staged(obj) {
		// The finalizer removes the files.
		return configuration.Delete(ctx, s.Target, obj)
	}
	claim := claimedVersion(obj)
	if claim.change != changeMarker(change) {
		return nil
	}
	if err := s.store.DeleteVersion(ctx, obj.Namespace, obj.Name, claim.version); err != nil {
		return err
	}
	claim.change = ""
	claim.set(obj)
	return s.Update(ctx, obj)
}

func (s *LocalSkills) decide(ctx context.Context, change *pb.ConfigurationChange, apply func(*api.Skill) error) (*pb.SkillRecord, error) {
	meta, err := s.scope(ctx, change.GetScope())
	if err != nil {
		return nil, err
	}
	obj := &api.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: change.Name, Namespace: meta.Namespace},
	}
	var edit func() error
	if apply != nil {
		edit = func() error { return apply(obj) }
	}
	if err := configuration.Decide(ctx, s.Target, obj, change, edit); err != nil {
		return nil, skillError(err)
	}
	return skillRecord(obj, requestScope(change.Scope)), nil
}

// Delete confirms that this skill and every version it stored are gone.
func (s *LocalSkills) Delete(ctx context.Context, change *pb.ConfigurationChange) (*pb.SkillDeletion, error) {
	meta, err := s.scope(ctx, change.GetScope())
	if err != nil {
		return nil, err
	}
	obj := &api.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: change.Name, Namespace: meta.Namespace},
	}
	unused := func() error {
		if configuration.Staged(obj) {
			return errConfigurationChanged
		}
		consumers, err := skill.ReferencingConsumers(ctx, s.lists, client.ObjectKeyFromObject(obj))
		if err != nil {
			return err
		}
		if len(consumers) > 0 {
			return SkillInUse(change.Name, consumers)
		}
		return nil
	}
	complete, err := s.removeResource(ctx, obj, change, unused, skillError)
	if err != nil {
		return nil, err
	}
	return &pb.SkillDeletion{Complete: complete}, nil
}

// SkillInUse refuses to delete a skill that consumers still load.
func SkillInUse(name string, consumers []string) error {
	return status.Errorf(
		codes.FailedPrecondition, "skill %q is in use by %s. Remove these references before deleting", name,
		strings.Join(consumers, ", "),
	)
}

func skillError(err error) error {
	switch {
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return status.Error(codes.InvalidArgument, "The skill was not admitted. Check its name and description.")
	case apierrors.IsNotFound(err):
		return status.Error(codes.NotFound, "Skill not found")
	case apierrors.IsConflict(err):
		return status.Error(codes.Aborted, "The skill changed during the request")
	}
	return err
}

// Export returns a ZIP of the active version of each skill.
func (s *LocalSkills) Export(ctx context.Context, req *pb.ExportSkillsRequest) (*http.Response, error) {
	meta, err := s.scope(ctx, req.GetScope())
	if err != nil {
		return nil, err
	}
	reader := &LocalSkills{
		scopedTarget: s.scopedTarget,
		lists:        scope.Snapshot(s.lists),
		store:        s.store,
	}
	selections := make([]skill.VersionSelection, 0, len(req.Skills))
	for _, ref := range req.Skills {
		obj, err := reader.find(ctx, meta.Namespace, ref)
		if err != nil {
			return nil, err
		}
		if _, err := s.description(ctx, obj, obj.Spec.Version); err != nil {
			return nil, err
		}
		selections = append(selections, skill.VersionSelection{
			Namespace: obj.Namespace,
			Name:      obj.Name,
			Version:   obj.Spec.Version,
		})
	}
	body, writer := io.Pipe()
	go func() { _ = writer.CloseWithError(s.store.WriteVersionsZIP(ctx, writer, selections)) }()
	return &http.Response{
		StatusCode:    http.StatusOK,
		ContentLength: -1,
		Body:          body,
		Header: http.Header{
			"Content-Type":        {"application/zip"},
			"Content-Disposition": {attachment("skills.zip")},
		},
	}, nil
}

// skillServer serves this cluster's skills to the control plane.
type skillServer struct {
	pb.UnimplementedSkillsServer
	local *LocalSkills
}

func (s *skillServer) List(ctx context.Context, req *pb.ListSkillRequest) (*pb.SkillList, error) {
	return s.local.List(ctx, req)
}

func (s *skillServer) Versions(ctx context.Context, req *pb.SkillVersionsRequest) (*pb.SkillVersions, error) {
	return s.local.Versions(ctx, req)
}

func (s *skillServer) Save(ctx context.Context, req *pb.SkillWrite) (*pb.SkillRecord, error) {
	return s.local.Save(ctx, req)
}

func (s *skillServer) Resolve(ctx context.Context, change *pb.ConfigurationChange) (*pb.SkillRecord, error) {
	return s.local.Resolve(ctx, change)
}

func (s *skillServer) Delete(ctx context.Context, change *pb.ConfigurationChange) (*pb.SkillDeletion, error) {
	return s.local.Delete(ctx, change)
}

// Stage reads one write and then its archive.
func (s *skillServer) Stage(stream grpc.ClientStreamingServer[pb.SkillInput, pb.SkillRecord]) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	if first.GetWrite() == nil {
		return status.Error(codes.InvalidArgument, "the first message must hold the write")
	}
	record, err := s.local.Stage(stream.Context(), first.GetWrite(), &chunkReader{
		next: func() ([]byte, error) {
			input, err := stream.Recv()
			return input.GetData(), err
		},
	})
	if err != nil {
		return err
	}
	return stream.SendAndClose(record)
}

// Export streams the archive that LocalSkills builds.
func (s *skillServer) Export(req *pb.ExportSkillsRequest, stream grpc.ServerStreamingServer[pb.Content]) error {
	resp, err := s.local.Export(stream.Context(), req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return sendContent(resp, stream.Send)
}

// StageRemoteSkill sends req and its archive to the cluster at the other end of
// conn.
func StageRemoteSkill(ctx context.Context, conn grpc.ClientConnInterface, req *pb.SkillWrite, archive []byte) (*pb.SkillRecord, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := pb.NewSkillsClient(conn).Stage(ctx)
	if err != nil {
		return nil, err
	}
	err = stream.Send(&pb.SkillInput{Kind: &pb.SkillInput_Write{Write: req}})
	if err == nil {
		err = sendChunks(bytes.NewReader(archive), func(data []byte) error {
			return stream.Send(&pb.SkillInput{Kind: &pb.SkillInput_Data{Data: data}})
		})
	}
	// The peer's own status explains why it stopped reading.
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return stream.CloseAndRecv()
}

// ExportRemoteSkills opens an archive on the cluster at the other end of conn.
func ExportRemoteSkills(ctx context.Context, conn grpc.ClientConnInterface, req *pb.ExportSkillsRequest) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	stream, err := pb.NewSkillsClient(conn).Export(ctx, req)
	if err != nil {
		cancel(err)
		return nil, err
	}
	return receiveContent(ctx, cancel, stream.Recv)
}
