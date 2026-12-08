package gateway

import (
	"archive/tar"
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
	"github.com/aws/aws-sdk-go-v2/service/s3"
	jwtrequest "github.com/golang-jwt/jwt/v5/request"
	"gocloud.dev/blob"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// artifactURLTTL bounds how long a leaked presigned URL stays usable. A
// transfer only has to start within it.
const artifactURLTTL = 10 * time.Minute

// stepArtifact mints the presigned URL a step pod's artifact plugin moves
// one file with. The bytes never pass through the gateway. The caller must
// be the exact pod its gateway-audience token was issued to, that pod must
// run a step of a WorkflowRun batch, and the step must have declared the
// file.
func (s *Service) stepArtifact(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	token, err := jwtrequest.BearerExtractor{}.ExtractToken(r)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token", err))
		return
	}
	var req steps.ArtifactRequest
	if !decodeJSONBody(w, r, &req, false) {
		return
	}
	review, err := s.reviewServiceAccountToken(ctx, token)
	var apiErr *apiutil.APIError
	if errors.As(err, &apiErr) {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	key, apiErr := s.stepArtifactKey(ctx, review.Status.User, req)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	url, err := s.signArtifact(ctx, key, req.Save, req.Size)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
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
		return apiutil.NewError(http.StatusForbidden, "forbidden", "this pod may not transfer this file", errors.New(reason))
	}
	podName := user.Extra["authentication.kubernetes.io/pod-name"]
	podUID := user.Extra["authentication.kubernetes.io/pod-uid"]
	if len(podName) != 1 || len(podUID) != 1 {
		return "", forbidden("token is not bound to a pod")
	}
	account, err := serviceAccountUser(user.Username)
	if err != nil {
		return "", forbidden(err.Error())
	}
	ns := account.namespace

	// Only a missing record denies. Failing to read one is the gateway's fault.
	unreadable := func(err error) *apiutil.APIError {
		return apiutil.NewError(http.StatusInternalServerError, "internal_error", "unexpected server error", err)
	}
	pod := &corev1.Pod{}
	err = s.k8sClient.Get(ctx, ctrlclient.ObjectKey{Namespace: ns, Name: podName[0]}, pod)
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
	if !ok || wf.Labels[agentzv1alpha1.WorkflowRunUIDLabel] != string(run.UID) {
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
	err := s.k8sClient.Get(ctx, ctrlclient.ObjectKey{Namespace: obj.GetNamespace(), Name: ref.Name}, owner)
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
	if err := s.k8sClient.Get(ctx, ctrlclient.ObjectKey{Name: run.Namespace}, ns); err != nil {
		return "", err
	}
	tenant := ns.Labels[agentzv1alpha1.TenantOrganizationIDLabel]
	if tenant == "" {
		return "", fmt.Errorf("namespace %s belongs to no Tenant", ns.Name)
	}
	return tenant, nil
}

func (s *Service) signArtifact(ctx context.Context, key string, put bool, size int64) (gatewayapi.ArtifactURL, error) {
	opts := &blob.SignedURLOptions{Expiry: artifactURLTTL, Method: http.MethodGet}
	if put {
		opts.Method = http.MethodPut
		// S3 signs the length, so the upload must be exactly the size
		// checked against the cap.
		opts.BeforeSign = func(as func(any) bool) error {
			var in *s3.PutObjectInput
			if as(&in) {
				in.ContentLength = &size
			}
			return nil
		}
	}
	expires := time.Now().Add(artifactURLTTL)
	url, err := s.files.SignedURL(ctx, key, opts)
	if err != nil {
		return gatewayapi.ArtifactURL{}, fmt.Errorf("sign %s: %w", key, err)
	}
	return gatewayapi.ArtifactURL{
		Url:       url,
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
			staged, err := s.files.Exists(ctx, key)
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

// archiveSkill writes the files under version to key as a gzipped tarball
// of one directory, which Argo unpacks to the step's input path.
func (s *Service) archiveSkill(ctx context.Context, version, key string) (err error) {
	ctx, abort := context.WithCancel(ctx)
	defer abort()
	w, err := s.files.NewWriter(ctx, key, &blob.WriterOptions{ContentType: "application/gzip"})
	if err != nil {
		return err
	}
	defer func() {
		// Aborting before closing discards a partial archive.
		if err != nil {
			abort()
		}
		err = errors.Join(err, w.Close())
	}()
	zw := gzip.NewWriter(w)
	tw := tar.NewWriter(zw)
	iter := s.files.List(&blob.ListOptions{Prefix: version})
	for {
		obj, err := iter.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		header := &tar.Header{
			Name:    path.Join("skill", strings.TrimPrefix(obj.Key, version)),
			Mode:    0o644,
			Size:    obj.Size,
			ModTime: obj.ModTime,
		}
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		r, err := s.files.NewReader(ctx, obj.Key, nil)
		if err != nil {
			return err
		}
		_, err = io.Copy(tw, r)
		if err := errors.Join(err, r.Close()); err != nil {
			return err
		}
	}
	return errors.Join(tw.Close(), zw.Close())
}

// CreateArtifactDownload handles POST /api/workflow/{agentName}/{workflowName}/run/{runName}/artifacts/download.
func (s *Service) CreateArtifactDownload(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName, params gatewayapi.CreateArtifactDownloadParams) {
	ctx := r.Context()
	run, apiErr := s.agentRun(ctx, agentName, workflowName, runName, params.XAgentZSessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var ref gatewayapi.ArtifactRef
	if !decodeJSONBody(w, r, &ref, false) {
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
	run, apiErr := s.sharedRun(ctx, agentName, workflowName, runName, nil)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var ref gatewayapi.ArtifactRef
	if !decodeJSONBody(w, r, &ref, false) {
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
	stored, err := s.files.Exists(ctx, key)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	if !stored {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusNotFound, "not_found", "this file was never stored", nil))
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
	url, err := s.downloads.SignedURL(ctx, key, &blob.SignedURLOptions{
		Expiry: artifactURLTTL,
		Method: http.MethodGet,
		BeforeSign: func(as func(any) bool) error {
			var in *s3.GetObjectInput
			if as(&in) {
				in.ResponseContentDisposition = &disposition
			}
			return nil
		},
	})
	if err != nil {
		apiutil.WriteInternalError(w, r, fmt.Errorf("sign %s: %w", key, err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ArtifactURL{
		Url:       url,
		ExpiresAt: time.Now().Add(artifactURLTTL),
		Type:      file.Type,
	})
}

// locate resolves a reference to a file of run.
func (s *Service) locate(ctx context.Context, run *agentzv1alpha1.WorkflowRun, ref gatewayapi.ArtifactRef) (steps.File, *apiutil.APIError) {
	batches := &wfv1.WorkflowList{}
	if err := s.steps.List(ctx, batches, steps.OfRun(run)...); err != nil {
		return steps.File{}, apiutil.NewError(http.StatusInternalServerError, "internal_error", "unexpected server error", err)
	}
	file, err := steps.Locate(ref, batches.Items)
	if err != nil {
		return steps.File{}, apiutil.NewError(http.StatusBadRequest, "invalid_request", err.Error(), errBadRequest)
	}
	return file, nil
}

// CreateArtifactUpload handles POST /api/workflow/{agentName}/{workflowName}/run/{runName}/artifacts/upload.
func (s *Service) CreateArtifactUpload(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName, params gatewayapi.CreateArtifactUploadParams) {
	run, apiErr := s.agentRun(r.Context(), agentName, workflowName, runName, params.XAgentZSessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.ArtifactUploadRequest
	if !decodeJSONBody(w, r, &req, false) {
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
		apiutil.WriteInternalError(w, r, err)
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
			if err := s.k8sClient.List(ctx, runs, ctrlclient.InNamespace(namespace)); err != nil {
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
	iter := s.files.List(&blob.ListOptions{Prefix: prefix, Delimiter: "/"})
	for {
		obj, err := iter.Next(ctx)
		if errors.Is(err, io.EOF) {
			return dirs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("list %s: %w", prefix, err)
		}
		if obj.IsDir {
			dirs = append(dirs, obj.Key)
		}
	}
}

func (s *Service) deletePrefix(ctx context.Context, prefix string) error {
	iter := s.files.List(&blob.ListOptions{Prefix: prefix})
	for {
		obj, err := iter.Next(ctx)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("list %s: %w", prefix, err)
		}
		if err := s.files.Delete(ctx, obj.Key); err != nil {
			return fmt.Errorf("delete %s: %w", obj.Key, err)
		}
	}
}
