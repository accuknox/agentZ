package gateway

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	jwtrequest "github.com/golang-jwt/jwt/v5/request"
	"github.com/riverqueue/river"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// stepFileStore is the part of the S3 API that step files use.
type stepFileStore interface {
	runtime.StepFileReader
	s3.ListObjectsV2APIClient
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	DeleteObject(context.Context, *s3.DeleteObjectInput, ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
}

// stepArtifact mints the presigned URL a step pod's artifact plugin moves
// one file with. The bytes never pass through the gateway. The caller must
// be the exact pod its gateway-audience token was issued to, that pod must
// run a step of a StepRun batch, and the step must have declared the
// file.
func (s *Service) stepArtifact(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	token, err := jwtrequest.BearerExtractor{}.ExtractToken(r)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.Unauthorized("missing or invalid bearer token", err))
		return
	}
	var req steps.ArtifactRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	review, err := s.reviewServiceAccountToken(ctx, token)
	var apiErr *apiutil.APIError
	if errors.As(err, &apiErr) {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	key, apiErr := s.stepArtifactKey(ctx, review.Status.User, req)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	url, err := s.signArtifact(ctx, key, req.Save, req.Size, nil)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	slog.InfoContext(ctx, "minted step artifact URL", "key", key, "save", req.Save, "size", req.Size)
	apiutil.WriteJSON(w, http.StatusOK, url)
}

// stepArtifactKey authorizes a plugin request against the records of the
// pod named in its token: pod UID, then the pod's Workflow, then the
// Workflow's StepRun. The returned key lies in that run's prefix.
func (s *Service) stepArtifactKey(ctx context.Context, user authenticationv1.UserInfo, req steps.ArtifactRequest) (string, *apiutil.APIError) {
	forbidden := func(reason string) *apiutil.APIError {
		return apiutil.Forbidden("this step may not transfer this file", errors.New(reason))
	}
	podName := user.Extra["authentication.kubernetes.io/pod-name"]
	podUID := user.Extra["authentication.kubernetes.io/pod-uid"]
	if len(podName) != 1 || len(podUID) != 1 {
		return "", forbidden("token is not bound to a pod")
	}
	// reviewServiceAccountToken accepted only a service account user.
	account, _ := serviceAccountUser(user.Username)
	// Only a missing record denies. Failing to read one is the gateway's fault.
	unreadable := func(err error) *apiutil.APIError {
		return apiutil.Internal("unexpected server error", err)
	}
	pod := &corev1.Pod{}
	podKey := ctrlclient.ObjectKey{Namespace: account.namespace, Name: podName[0]}
	err := s.kube.client.Get(ctx, podKey, pod)
	if err != nil && !apierrors.IsNotFound(err) {
		return "", unreadable(err)
	}
	if err != nil || pod.UID != types.UID(podUID[0]) || pod.Spec.ServiceAccountName != account.name {
		return "", forbidden("token pod is gone")
	}
	wf := &wfv1.Workflow{}
	ok, err := s.owned(ctx, pod, wfv1.WorkflowSchemaGroupVersionKind, wf)
	if err != nil {
		return "", unreadable(err)
	}
	if !ok {
		return "", forbidden("pod is not a step of a batch")
	}
	run := &agentzv1alpha1.StepRun{}
	ok, err = s.owned(ctx, wf, agentzv1alpha1.SchemeGroupVersion.WithKind("StepRun"), run)
	if err != nil {
		return "", unreadable(err)
	}
	if !ok {
		return "", forbidden("batch belongs to no StepRun")
	}
	task, ok := strings.CutPrefix(pod.Annotations[agentzv1alpha1.ArgoNodeNameAnnotation], wf.Name+".")
	if !ok || !steps.Permits(wf, task, req.Save, req.Key) {
		return "", forbidden(fmt.Sprintf("step %q did not declare %q", task, req.Key))
	}
	if req.Save && (req.Size < 0 || req.Size > steps.MaxArtifactSize) {
		return "", apiutil.NewError(http.StatusRequestEntityTooLarge, "too_large", steps.TooLarge(req.Key, req.Size), errBadRequest)
	}
	prefix, err := s.runPrefix(ctx, run)
	if err != nil {
		return "", mapKubeHTTPError("step run", err)
	}
	return prefix + req.Key, nil
}

// owned reads the controller of obj into owner. It reports true only if that
// controller is of kind gvk and still has the UID that obj references.
func (s *Service) owned(ctx context.Context, obj metav1.Object, gvk schema.GroupVersionKind, owner ctrlclient.Object) (bool, error) {
	ref := metav1.GetControllerOf(obj)
	if ref == nil || ref.APIVersion != gvk.GroupVersion().String() || ref.Kind != gvk.Kind {
		return false, nil
	}
	err := s.kube.client.Get(ctx, ctrlclient.ObjectKey{Namespace: obj.GetNamespace(), Name: ref.Name}, owner)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil && owner.GetUID() == ref.UID && owner.GetDeletionTimestamp().IsZero(), err
}

func (s *Service) runPrefix(ctx context.Context, run *agentzv1alpha1.StepRun) (string, error) {
	tenant, err := s.runTenant(ctx, run)
	if err != nil {
		return "", err
	}
	return steps.RunPrefix(tenant, run.Namespace, run.UID), nil
}

// runTenant names the Tenant whose Workspace namespace holds run.
func (s *Service) runTenant(ctx context.Context, run *agentzv1alpha1.StepRun) (string, error) {
	return steps.RunTenant(ctx, s.kube.client, run)
}

func (s *Service) signArtifact(ctx context.Context, key string, put bool, size int64, digest *string) (gatewayapi.ArtifactURL, error) {
	bucket := aws.String(s.cfg.SkillStore.Bucket)
	expires := time.Now().Add(runtime.StepFileURLTTL)
	var signed *v4.PresignedHTTPRequest
	var err error
	switch {
	case put:
		// S3 signs the length, so the upload must be exactly the size
		// checked against the cap.
		in := &s3.PutObjectInput{
			Bucket:         bucket,
			Key:            &key,
			ContentLength:  &size,
			ChecksumSHA256: digest,
		}
		signed, err = s.storage.fileSigner.PresignPutObject(ctx, in, s3.WithPresignExpires(runtime.StepFileURLTTL))
	default:
		in := &s3.GetObjectInput{Bucket: bucket, Key: &key}
		signed, err = s.storage.fileSigner.PresignGetObject(ctx, in, s3.WithPresignExpires(runtime.StepFileURLTTL))
	}
	if err != nil {
		return gatewayapi.ArtifactURL{}, fmt.Errorf("sign %s: %w", key, err)
	}
	return gatewayapi.ArtifactURL{
		Url:       signed.URL,
		ExpiresAt: expires,
		Type:      gatewayapi.StepOutputTypeFile,
	}, nil
}

// stageSkills archives into the run's files each immutable skill version
// that wf's sub-agents load, so that a step pod only ever reads its own
// run's files. A version never changes, so one staged before is kept.
func (s *Service) stageSkills(ctx context.Context, prefix string, wf *wfv1.Workflow) error {
	seen := map[string]bool{}
	for _, tmpl := range wf.Spec.Templates {
		for _, art := range tmpl.Inputs.Artifacts {
			version, ok := strings.CutPrefix(art.Plugin.Key, steps.SkillsDir)
			if !ok || seen[version] {
				continue
			}
			seen[version] = true
			key := prefix + art.Plugin.Key
			staged, err := s.fileExists(ctx, key)
			if err != nil {
				return fmt.Errorf("stage %s: %w", key, err)
			}
			if staged {
				continue
			}
			if err := s.archiveSkill(ctx, version+"/", key); err != nil {
				return fmt.Errorf("stage %s: %w", key, err)
			}
		}
	}
	return nil
}

func (s *Service) fileExists(ctx context.Context, key string) (bool, error) {
	_, err := s.storage.files.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(s.cfg.SkillStore.Bucket), Key: &key})
	if errors.As(err, new(*s3types.NotFound)) {
		return false, nil
	}
	return err == nil, err
}

// archiveSkill writes the files under version to key as a gzipped tarball
// of one directory, which Argo unpacks to the step's input path. A skill
// version is small, so the archive is built in memory and never stored
// partially.
func (s *Service) archiveSkill(ctx context.Context, version, key string) error {
	bucket := aws.String(s.cfg.SkillStore.Bucket)
	var archive bytes.Buffer
	zw := gzip.NewWriter(&archive)
	tw := tar.NewWriter(zw)
	empty := true
	pages := s3.NewListObjectsV2Paginator(s.storage.files, &s3.ListObjectsV2Input{Bucket: bucket, Prefix: &version})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return err
		}
		empty = empty && len(page.Contents) == 0
		for _, obj := range page.Contents {
			header := &tar.Header{
				Name:    path.Join("skill", strings.TrimPrefix(aws.ToString(obj.Key), version)),
				Mode:    0o644,
				Size:    aws.ToInt64(obj.Size),
				ModTime: aws.ToTime(obj.LastModified),
			}
			if err := tw.WriteHeader(header); err != nil {
				return err
			}
			file, err := s.storage.files.GetObject(ctx, &s3.GetObjectInput{Bucket: bucket, Key: obj.Key})
			if err != nil {
				return err
			}
			_, err = io.Copy(tw, file.Body)
			if err := errors.Join(err, file.Body.Close()); err != nil {
				return err
			}
		}
	}
	if empty {
		return errors.New("the skill version is no longer stored")
	}
	if err := errors.Join(tw.Close(), zw.Close()); err != nil {
		return err
	}
	_, err := s.storage.files.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      bucket,
		Key:         &key,
		Body:        bytes.NewReader(archive.Bytes()),
		ContentType: aws.String("application/gzip"),
	})
	return err
}

// CreateArtifactDownload handles POST /api/agent/{agentName}/steps/{scope}/{scopeId}/artifacts/download.
func (s *Service) CreateArtifactDownload(w http.ResponseWriter, r *http.Request, agent string, scope gatewayapi.StepScope, id string, params gatewayapi.CreateArtifactDownloadParams) {
	auth, _ := requestAuthState(r.Context())
	if auth.actorType != requestActorSystem {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("only the Agent can request an internal file URL")))
		return
	}
	target, ref, apiErr := s.stepFileRef(r, agent, scope, id, params.XAgentZSessionID, params.XAgentZInputID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	file, apiErr := s.locate(r.Context(), target.run, ref)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	prefix, err := s.runPrefix(r.Context(), target.run)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("step run", err))
		return
	}
	url, err := s.signArtifact(r.Context(), prefix+file.Key, false, 0, nil)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	url.Type = file.Type
	apiutil.WriteJSON(w, http.StatusOK, url)
}

// CreateRunFileDownload handles POST /api/agent/{agentName}/steps/{scope}/{scopeId}/files/download.
func (s *Service) CreateRunFileDownload(w http.ResponseWriter, r *http.Request, agent string, scope gatewayapi.StepScope, id string) {
	if auth, _ := requestAuthState(r.Context()); auth.installationID != "" {
		s.createRemoteDownload(w, r, agent, scope, id)
		return
	}
	target, ref, apiErr := s.stepFileRef(r, agent, scope, id, nil, nil)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	prefix, err := s.runPrefix(r.Context(), target.run)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("step run", err))
		return
	}
	files := runtime.StepFiles{
		Batches:        s.kube.cache,
		Files:          s.storage.files,
		Signer:         s.storage.fileSigner,
		Bucket:         s.cfg.SkillStore.Bucket,
		PublicEndpoint: s.cfg.FilesPublicEndpoint,
	}
	file, err := files.Locate(r.Context(), prefix, target.run, ref)
	if err != nil {
		apiutil.WriteError(w, r, stepFileError(err))
		return
	}
	url, expires, err := files.Sign(r.Context(), file)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ArtifactURL{Url: url, ExpiresAt: expires, Type: file.Type})
}

func (s *Service) stepFileRef(r *http.Request, agent string, scope gatewayapi.StepScope, id string, session *string, input *gatewayapi.StepInputHeader) (stepTarget, gatewayapi.ArtifactRef, *apiutil.APIError) {
	var ref gatewayapi.ArtifactRef
	target, apiErr := s.readSteps(r.Context(), agent, scope, id, session, input)
	if apiErr != nil {
		return target, ref, apiErr
	}
	if target.run == nil {
		return target, ref, apiutil.NotFound("no files for this run", nil)
	}
	return target, ref, apiutil.DecodeJSONBody(r, &ref, false)
}

// locate resolves a reference to a file of run.
func (s *Service) locate(ctx context.Context, run *agentzv1alpha1.StepRun, ref gatewayapi.ArtifactRef) (steps.File, *apiutil.APIError) {
	batches, err := steps.Batches(ctx, s.kube.cache, run)
	if err != nil {
		return steps.File{}, apiutil.Internal("unexpected server error", err)
	}
	file, err := steps.Locate(ref, batches)
	if err != nil {
		return steps.File{}, apiutil.BadRequest(err.Error(), errBadRequest)
	}
	return file, nil
}

// CreateArtifactUpload handles POST /api/agent/{agentName}/steps/{scope}/{scopeId}/artifacts/upload.
func (s *Service) CreateArtifactUpload(w http.ResponseWriter, r *http.Request, agent string, scope gatewayapi.StepScope, id string, params gatewayapi.CreateArtifactUploadParams) {
	var req gatewayapi.ArtifactUploadRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	digest, err := hex.DecodeString(req.Name)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.BadRequest("invalid upload digest", err))
		return
	}
	target, release, apiErr := s.writeSteps(r.Context(), agent, scope, id, params.XAgentZSessionID, params.XAgentZInputID, true)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	defer release()
	run := target.run
	if target.workflow == nil && !run.Status.Active {
		before := ctrlclient.MergeFromWithOptions(run.DeepCopy(), ctrlclient.MergeFromWithOptimisticLock{})
		run.Status.IdleSince = new(metav1.Now())
		if err := s.kube.client.Status().Patch(r.Context(), run, before); err != nil {
			apiutil.WriteError(w, r, mapKubeHTTPError("retain uploaded steps", err))
			return
		}
	}
	prefix, err := s.runPrefix(r.Context(), run)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("step run", err))
		return
	}
	file, _ := steps.Locate(gatewayapi.ArtifactRef{Upload: &req.Name}, nil)
	checksum := base64.StdEncoding.EncodeToString(digest)
	url, err := s.signArtifact(r.Context(), prefix+file.Key, true, req.Size, &checksum)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, url)
}

type stepFileArgs struct{}

// Kind identifies the periodic sweep of files left by deleted StepRuns.
func (stepFileArgs) Kind() string { return "step_file_cleanup" }

type stepFileSweep struct {
	After  string `json:"after"`
	Failed int    `json:"failed"`

	service  *Service
	deadline time.Time
	// shared means other clusters may store files in this bucket too.
	shared bool
}

// Leave room within the 30s job timeout for one descent through the
// tenant, workspace and run listings, a live lookup and a prefix delete.
const stepFileRequestTimeout = 3 * time.Second

func (s *Service) sweepStepFiles(ctx context.Context, job *river.Job[stepFileArgs]) error {
	var sweep stepFileSweep
	if output := job.Output(); len(output) != 0 {
		if err := json.Unmarshal(output, &sweep); err != nil {
			return err
		}
		if sweep.After != "" && !validStepDir(sweep.After) {
			return fmt.Errorf("invalid step file checkpoint %q", sweep.After)
		}
	}
	done, err := sweep.advance(ctx, s)
	if err != nil {
		return err
	}
	if !done {
		if err := river.RecordOutput(ctx, sweep); err != nil {
			return err
		}
		return river.JobSnooze(time.Second)
	}
	if sweep.Failed == 0 {
		return ctx.Err()
	}
	// A retry must revisit failures before the final checkpoint.
	if sweep.After != "" {
		if err := river.RecordOutput(ctx, nil); err != nil {
			return err
		}
	}
	return fmt.Errorf("failed to sweep %d step file prefixes", sweep.Failed)
}

// runStepFileSweep sweeps every minute where no job queue is available. An
// interrupted sweep starts over, since deleting twice is harmless.
//
// Files of a Workspace that is not in this cluster are kept, because they may
// belong to another cluster that uses the same bucket.
func (s *Service) runStepFileSweep(ctx context.Context) {
	sweep := stepFileSweep{shared: true}
	for {
		done, err := sweep.advance(ctx, s)
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "sweep step files", slog.Any("err", err))
		}
		wait := time.Second
		if done || err != nil {
			sweep, wait = stepFileSweep{shared: true}, time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// advance sweeps for a bounded time and reports whether it reached the end. A
// checkpoint names the last directory visited, never an object to delete.
// Finish its siblings first, then resume at the next workspace and tenant.
func (w *stepFileSweep) advance(ctx context.Context, s *Service) (bool, error) {
	w.service, w.deadline = s, time.Now().Add(10*time.Second)
	for {
		parent := steps.RunsDir
		if w.After != "" {
			parent, _ = path.Split(strings.TrimSuffix(w.After, "/"))
		}
		next, err := w.walk(ctx, parent, w.After)
		if err != nil {
			return false, err
		}
		if next == "" && parent != steps.RunsDir && time.Now().After(w.deadline) {
			next = parent
		}
		if next != "" {
			w.After = next
			return false, nil
		}
		if parent == steps.RunsDir {
			return true, nil
		}
		w.After = parent
	}
}

func validStepDir(dir string) bool {
	name, ok := strings.CutSuffix(dir, "/")
	if !ok || !strings.HasPrefix(name, steps.RunsDir) || !fs.ValidPath(name) {
		return false
	}
	parts := strings.Split(name, "/")
	return len(parts) <= 4 && (len(parts) < 3 || len(validation.IsDNS1123Label(parts[2])) == 0)
}

// Let River retry without draining the SDK retry quota shared with foreground requests.
func stepFileCleanupOptions(o *s3.Options) { o.RetryMaxAttempts = 1 }

func (w *stepFileSweep) failed(ctx context.Context, prefix string, err error) {
	if w.Failed == 0 {
		slog.ErrorContext(ctx, "sweep step files", "prefix", prefix, "err", err)
	}
	w.Failed++
}

func (w *stepFileSweep) walk(ctx context.Context, parent, after string) (string, error) {
	input := &s3.ListObjectsV2Input{
		Bucket:    aws.String(w.service.cfg.SkillStore.Bucket),
		Prefix:    &parent,
		Delimiter: aws.String("/"),
	}
	if after != "" {
		input.StartAfter = &after
	}
	pages := s3.NewListObjectsV2Paginator(w.service.storage.files, input)
	workspace := strings.Count(parent, "/") == 3
	for pages.HasMorePages() {
		dirs, listErr := w.subdirs(ctx, parent, pages, workspace)
		if listErr != nil {
			if parent == steps.RunsDir || ctx.Err() != nil {
				return "", fmt.Errorf("list %s: %w", parent, listErr)
			}
			w.failed(ctx, parent, listErr)
		}
		// Read files before the live list. A run created after that list
		// cannot have files in this group of already discovered UIDs.
		var live map[string]bool
		if workspace && len(dirs) > 0 {
			namespace := path.Base(parent)
			runs := &agentzv1alpha1.StepRunList{}
			listCtx, cancel := context.WithTimeout(ctx, stepFileRequestTimeout)
			var err error
			if w.shared {
				err = w.service.kube.client.Get(listCtx, ctrlclient.ObjectKey{Name: namespace}, &corev1.Namespace{})
			}
			if apierrors.IsNotFound(err) {
				cancel()
				return "", nil
			}
			if err == nil {
				err = w.service.kube.client.List(listCtx, runs, ctrlclient.InNamespace(namespace))
			}
			cancel()
			if err != nil {
				w.failed(ctx, parent, err)
				return "", ctx.Err()
			}
			live = make(map[string]bool, len(runs.Items))
			for i := range runs.Items {
				live[parent+string(runs.Items[i].UID)+"/"] = true
			}
		}
		for i, dir := range dirs {
			switch {
			case !workspace:
				next, err := w.walk(ctx, dir, "")
				if err != nil || next != "" {
					return next, err
				}
			case !live[dir]:
				if err := w.service.deletePrefix(ctx, dir); err != nil {
					w.failed(ctx, dir, err)
				}
			case i+1 < len(dirs):
				// Skip live runs together so a slow listing still advances a full page.
				continue
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if time.Now().After(w.deadline) {
				return dir, nil
			}
		}
		if listErr != nil {
			break
		}
	}
	return "", nil
}

func (w *stepFileSweep) subdirs(ctx context.Context, parent string, pages *s3.ListObjectsV2Paginator, workspace bool) ([]string, error) {
	var dirs []string
	// Group run pages to amortize the live list without materializing an entire bucket.
	for pages.HasMorePages() && len(dirs) < 10_000 {
		pageCtx, cancel := context.WithTimeout(ctx, stepFileRequestTimeout)
		page, err := pages.NextPage(pageCtx, stepFileCleanupOptions)
		cancel()
		if err != nil {
			return dirs, err
		}
		for _, entry := range page.CommonPrefixes {
			dir := aws.ToString(entry.Prefix)
			base, _ := path.Split(strings.TrimSuffix(dir, "/"))
			if base == parent && validStepDir(dir) {
				dirs = append(dirs, dir)
			}
		}
		if time.Now().After(w.deadline) {
			if len(dirs) == 0 && pages.HasMorePages() {
				return nil, errors.New("no step directories found before deadline")
			}
			break
		}
		if !workspace {
			break
		}
	}
	return dirs, nil
}

func (s *Service) deletePrefix(ctx context.Context, prefix string) error {
	bucket := aws.String(s.cfg.SkillStore.Bucket)
	pages := s3.NewListObjectsV2Paginator(s.storage.files, &s3.ListObjectsV2Input{Bucket: bucket, Prefix: &prefix})
	listCtx, cancel := context.WithTimeout(ctx, stepFileRequestTimeout)
	page, err := pages.NextPage(listCtx, stepFileCleanupOptions)
	cancel()

	// A slow first LIST must leave time for at least one DELETE on every retry.
	ctx, cancel = context.WithTimeout(ctx, stepFileRequestTimeout)
	defer cancel()
	for {
		if err != nil {
			return fmt.Errorf("list %s: %w", prefix, err)
		}
		for _, obj := range page.Contents {
			if !strings.HasPrefix(aws.ToString(obj.Key), prefix) {
				return fmt.Errorf("unexpected key outside %s", prefix)
			}
			input := &s3.DeleteObjectInput{Bucket: bucket, Key: obj.Key}
			if _, err := s.storage.files.DeleteObject(ctx, input, stepFileCleanupOptions); err != nil {
				return fmt.Errorf("delete %s: %w", aws.ToString(obj.Key), err)
			}
		}
		if !pages.HasMorePages() {
			return nil
		}
		page, err = pages.NextPage(ctx, stepFileCleanupOptions)
	}
}
