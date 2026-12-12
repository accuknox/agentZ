package gateway

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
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
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// artifactURLTTL bounds how long a leaked presigned URL stays usable. A
// transfer only has to start within it.
const artifactURLTTL = 10 * time.Minute

// stepFileStore is the part of the S3 API that step files use.
type stepFileStore interface {
	s3.HeadObjectAPIClient
	s3.ListObjectsV2APIClient
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	DeleteObject(context.Context, *s3.DeleteObjectInput, ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
}

// stepArtifact mints the presigned URL a step pod's artifact plugin moves
// one file with. The bytes never pass through the gateway. The caller must
// be the exact pod its gateway-audience token was issued to, that pod must
// run a step of a WorkflowRun batch, and the step must have declared the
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
	url, err := s.signArtifact(ctx, key, req.Save, req.Size)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	slog.InfoContext(ctx, "minted step artifact URL", "key", key, "save", req.Save, "size", req.Size)
	apiutil.WriteJSON(w, http.StatusOK, url)
}

// stepArtifactKey authorizes a plugin request against the records of the
// pod named in its token: pod UID, then the pod's Workflow, then the
// Workflow's WorkflowRun. The returned key lies in that run's prefix.
func (s *Service) stepArtifactKey(ctx context.Context, user authenticationv1.UserInfo, req steps.ArtifactRequest) (string, *apiutil.APIError) {
	forbidden := func(reason string) *apiutil.APIError {
		return apiutil.Forbidden("this pod may not transfer this file", errors.New(reason))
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
	err := s.kube.client.Get(ctx, ctrlclient.ObjectKey{Namespace: account.namespace, Name: podName[0]}, pod)
	if err != nil && !apierrors.IsNotFound(err) {
		return "", unreadable(err)
	}
	if err != nil || pod.UID != types.UID(podUID[0]) {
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
	run := &agentzv1alpha1.WorkflowRun{}
	ok, err = s.owned(ctx, wf, agentzv1alpha1.SchemeGroupVersion.WithKind("WorkflowRun"), run)
	if err != nil {
		return "", unreadable(err)
	}
	if !ok {
		return "", forbidden("batch belongs to no WorkflowRun")
	}
	task, ok := strings.CutPrefix(pod.Annotations[agentzv1alpha1.ArgoNodeNameAnnotation], wf.Name+".")
	if !ok || !steps.Permits(wf, task, req.Save, req.Key) {
		return "", forbidden(fmt.Sprintf("step %q did not declare %q", task, req.Key))
	}
	if req.Save && (req.Size < 0 || req.Size > steps.MaxArtifactSize) {
		reason := fmt.Sprintf("a step file holds at most 5 GiB; %s is %d bytes", req.Key, req.Size)
		return "", apiutil.NewError(http.StatusRequestEntityTooLarge, "too_large", reason, errBadRequest)
	}
	prefix, err := s.runPrefix(ctx, run)
	if err != nil {
		return "", mapKubeHTTPError("workflow run", err)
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
	return err == nil && owner.GetUID() == ref.UID, err
}

func (s *Service) runPrefix(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (string, error) {
	tenant, err := s.runTenant(ctx, run)
	if err != nil {
		return "", err
	}
	return steps.RunPrefix(tenant, run.Namespace, run.UID), nil
}

// runTenant names the Tenant whose Workspace namespace holds run.
func (s *Service) runTenant(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (string, error) {
	ns := &corev1.Namespace{}
	if err := s.kube.client.Get(ctx, ctrlclient.ObjectKey{Name: run.Namespace}, ns); err != nil {
		return "", err
	}
	tenant := ns.Labels[agentzv1alpha1.TenantOrganizationIDLabel]
	if tenant == "" {
		return "", fmt.Errorf("namespace %s belongs to no Tenant", ns.Name)
	}
	return tenant, nil
}

func (s *Service) signArtifact(ctx context.Context, key string, put bool, size int64) (gatewayapi.ArtifactURL, error) {
	bucket := aws.String(s.cfg.SkillStore.Bucket)
	expires := time.Now().Add(artifactURLTTL)
	var signed *v4.PresignedHTTPRequest
	var err error
	if put {
		// S3 signs the length, so the upload must be exactly the size
		// checked against the cap.
		in := &s3.PutObjectInput{Bucket: bucket, Key: &key, ContentLength: &size}
		signed, err = s.storage.fileSigner.PresignPutObject(ctx, in, s3.WithPresignExpires(artifactURLTTL))
	} else {
		in := &s3.GetObjectInput{Bucket: bucket, Key: &key}
		signed, err = s.storage.fileSigner.PresignGetObject(ctx, in, s3.WithPresignExpires(artifactURLTTL))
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
	pages := s3.NewListObjectsV2Paginator(s.storage.files, &s3.ListObjectsV2Input{Bucket: bucket, Prefix: &version})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return err
		}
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

// CreateArtifactDownload handles POST /api/workflow/{agentName}/{workflowName}/run/{runName}/artifacts/download.
func (s *Service) CreateArtifactDownload(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName) {
	ctx := r.Context()
	run, apiErr := s.agentRun(ctx, agentName, workflowName, runName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var ref gatewayapi.ArtifactRef
	if apiErr := apiutil.DecodeJSONBody(r, &ref, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	file, apiErr := s.locate(ctx, run, ref)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.writeArtifactURL(w, r, run, file, false, 0)
}

// CreateRunFileDownload handles POST /api/workflow/{agentName}/{workflowName}/run/{runName}/files/download.
// People download a file straight from the bucket, as an attachment, through
// the bucket's public endpoint.
func (s *Service) CreateRunFileDownload(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName) {
	ctx := r.Context()
	run, apiErr := s.sharedRun(ctx, agentName, workflowName, runName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var ref gatewayapi.ArtifactRef
	if apiErr := apiutil.DecodeJSONBody(r, &ref, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	file, apiErr := s.locate(ctx, run, ref)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	prefix, err := s.runPrefix(ctx, run)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("workflow run", err))
		return
	}
	key := prefix + file.Key
	stored, err := s.fileExists(ctx, key)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if !stored {
		apiutil.WriteError(w, r, apiutil.NotFound("this file was never stored", nil))
		return
	}
	name := path.Base(file.Key)
	switch {
	case ref.Log != nil && *ref.Log:
		_, task, _ := strings.Cut(*ref.StepId, ".")
		name = task + ".log"
	case file.Type == gatewayapi.StepOutputTypeDirectory:
		name += ".tar.gz"
	}
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": name})
	public := s3.WithPresignClientFromClientOptions(func(options *s3.Options) {
		if s.cfg.FilesPublicEndpoint != "" {
			options.BaseEndpoint = aws.String(s.cfg.FilesPublicEndpoint)
		}
	})
	signed, err := s.storage.fileSigner.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket:                     aws.String(s.cfg.SkillStore.Bucket),
		Key:                        &key,
		ResponseContentDisposition: &disposition,
	}, public, s3.WithPresignExpires(artifactURLTTL))
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("sign %s: %w", key, err)))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ArtifactURL{
		Url:       signed.URL,
		ExpiresAt: time.Now().Add(artifactURLTTL),
		Type:      file.Type,
	})
}

// locate resolves a reference to a file of run.
func (s *Service) locate(ctx context.Context, run *agentzv1alpha1.WorkflowRun, ref gatewayapi.ArtifactRef) (steps.File, *apiutil.APIError) {
	batches := &wfv1.WorkflowList{}
	if err := s.kube.cache.List(ctx, batches, steps.OfRun(run)...); err != nil {
		return steps.File{}, apiutil.Internal("unexpected server error", err)
	}
	file, err := steps.Locate(ref, batches.Items)
	if err != nil {
		return steps.File{}, apiutil.BadRequest(err.Error(), errBadRequest)
	}
	return file, nil
}

// CreateArtifactUpload handles POST /api/workflow/{agentName}/{workflowName}/run/{runName}/artifacts/upload.
func (s *Service) CreateArtifactUpload(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName, params gatewayapi.CreateArtifactUploadParams) {
	run, apiErr := s.orchestratorRun(r.Context(), agentName, workflowName, runName, params.XAgentZSessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.ArtifactUploadRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	file, _ := steps.Locate(gatewayapi.ArtifactRef{Upload: &req.Name}, nil)
	s.writeArtifactURL(w, r, run, file, true, req.Size)
}

func (s *Service) writeArtifactURL(w http.ResponseWriter, r *http.Request, run *agentzv1alpha1.WorkflowRun, file steps.File, put bool, size int64) {
	prefix, err := s.runPrefix(r.Context(), run)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("workflow run", err))
		return
	}
	url, err := s.signArtifact(r.Context(), prefix+file.Key, put, size)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	url.Type = file.Type
	apiutil.WriteJSON(w, http.StatusOK, url)
}

// runStepFileCleanup deletes the files of WorkflowRuns that no longer
// exist. Sweeping rather than reacting to deletions also removes the files
// of runs deleted while no gateway ran, deleted with their namespace, or
// written by a pod that outlived its run.
func (s *Service) runStepFileCleanup(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if err := s.sweepStepFiles(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "sweep step files", slog.Any("err", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) sweepStepFiles(ctx context.Context) error {
	tenants, err := s.subdirs(ctx, steps.RunsDir)
	if err != nil {
		return err
	}
	for _, tenant := range tenants {
		workspaces, err := s.subdirs(ctx, tenant)
		if err != nil {
			return err
		}
		for _, workspace := range workspaces {
			// A run's files appear only after the run exists, so listing
			// them first keeps a run created mid-sweep off the list.
			prefixes, err := s.subdirs(ctx, workspace)
			if err != nil {
				return err
			}
			runs := &agentzv1alpha1.WorkflowRunList{}
			namespace := strings.TrimSuffix(strings.TrimPrefix(workspace, tenant), "/")
			if err := s.kube.client.List(ctx, runs, ctrlclient.InNamespace(namespace)); err != nil {
				return fmt.Errorf("list WorkflowRuns in %s: %w", namespace, err)
			}
			live := make(map[string]struct{}, len(runs.Items))
			for i := range runs.Items {
				live[workspace+string(runs.Items[i].UID)+"/"] = struct{}{}
			}
			for _, prefix := range prefixes {
				if _, exists := live[prefix]; exists {
					continue
				}
				if err := s.deletePrefix(ctx, prefix); err != nil {
					return err
				}
				slog.InfoContext(ctx, "deleted files of a deleted WorkflowRun", "prefix", prefix)
			}
		}
	}
	return nil
}

func (s *Service) subdirs(ctx context.Context, prefix string) ([]string, error) {
	var dirs []string
	pages := s3.NewListObjectsV2Paginator(s.storage.files, &s3.ListObjectsV2Input{
		Bucket:    aws.String(s.cfg.SkillStore.Bucket),
		Prefix:    &prefix,
		Delimiter: aws.String("/"),
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", prefix, err)
		}
		for _, dir := range page.CommonPrefixes {
			dirs = append(dirs, aws.ToString(dir.Prefix))
		}
	}
	return dirs, nil
}

func (s *Service) deletePrefix(ctx context.Context, prefix string) error {
	bucket := aws.String(s.cfg.SkillStore.Bucket)
	pages := s3.NewListObjectsV2Paginator(s.storage.files, &s3.ListObjectsV2Input{Bucket: bucket, Prefix: &prefix})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list %s: %w", prefix, err)
		}
		for _, obj := range page.Contents {
			if _, err := s.storage.files.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: bucket, Key: obj.Key}); err != nil {
				return fmt.Errorf("delete %s: %w", aws.ToString(obj.Key), err)
			}
		}
	}
	return nil
}
