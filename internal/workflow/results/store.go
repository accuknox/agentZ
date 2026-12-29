// Package results keeps terminal chat-bound runs until the control plane commits a disposition.
package results

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	// Saved is set only after storage accepts the immutable result.
	Saved = "ResultSaved"
	// MaxBytes leaves room for framing within one link message.
	MaxBytes = 192 << 10
)

// Completion excludes the definition, inputs, step logs and credentials.
type Completion struct {
	Installation api.InstallationIdentity `json:"installation"`
	WorkspaceID  string                   `json:"workspaceID"`
	Run          api.WorkflowRun          `json:"run"`
}

// Validate checks the captured scope without resolving a possibly replaced Kubernetes object.
func (c *Completion) Validate(identity api.InstallationIdentity) error {
	run := &c.Run
	d := run.Spec.Delivery
	incomplete := identity.InstallationID == "" || identity.OrganizationID == "" || identity != c.Installation ||
		c.WorkspaceID == "" || run.Namespace != api.ScopeNamespace(api.ResourceScopeWorkspace, c.WorkspaceID) ||
		run.UID == "" || run.Name == "" || run.Spec.AgentName == "" || run.Spec.WorkflowName == "" ||
		!run.Status.Phase.Terminal() || run.Status.CompletedAt == nil || d == nil || d.AgentUID == "" ||
		d.ActorID == "" || d.WorkspaceUID == "" || d.SessionID == "" || d.Generation < 0 || d.SessionCreatedAt <= 0
	if incomplete {
		return errors.New("incomplete workflow result or mismatched scope")
	}
	if ref := run.Spec.ScheduleRef; ref != nil {
		owner := metav1.GetControllerOf(run)
		scheduled := owner != nil && owner.Kind == "WorkflowSchedule"
		if !scheduled || owner.Name != ref.Name || owner.UID == "" {
			return errors.New("workflow result has no original schedule")
		}
	}
	return nil
}

// Store uses the worker's existing bucket. Only unacknowledged objects live under the prefix.
type Store struct {
	Reader client.Reader
	Files  *s3.Client
	Bucket string
}

// Identity is read from the local immutable enrollment binding even when the connector is offline.
func (s *Store) Identity(ctx context.Context) (api.InstallationIdentity, error) {
	var inst api.Installation
	if err := s.Reader.Get(ctx, client.ObjectKey{Name: api.InstallationName}, &inst); err != nil {
		return api.InstallationIdentity{}, err
	}
	identity := inst.Spec.Identity
	if identity == nil || identity.InstallationID == "" || identity.OrganizationID == "" {
		return api.InstallationIdentity{}, errors.New("unbound workflow result store")
	}
	return *identity, nil
}

func prefix(id api.InstallationIdentity) string {
	return "workflow-results/" + id.InstallationID + "/pending/"
}

func key(id api.InstallationIdentity, workspaceUID, runUID string) (string, error) {
	for _, part := range []string{id.InstallationID, workspaceUID, runUID} {
		if part == "" || strings.ContainsAny(part, "/\\.\x00") {
			return "", errors.New("invalid workflow result identity")
		}
	}
	return prefix(id) + workspaceUID + "/" + runUID, nil
}

// Save is safe to repeat after losing either the object write or the Kubernetes status reply.
func (s *Store) Save(ctx context.Context, run *api.WorkflowRun) error {
	id, err := s.Identity(ctx)
	if err != nil {
		return err
	}
	var ws api.Workspace
	if err := s.Reader.Get(ctx, client.ObjectKey{Name: run.Namespace}, &ws); err != nil {
		return err
	}
	changed := ws.Spec.OrganizationID != id.OrganizationID || ws.Spec.Type != api.WorkspaceTypeGeneral ||
		run.Spec.Delivery == nil || string(ws.UID) != run.Spec.Delivery.WorkspaceUID
	if changed {
		return errors.New("workflow result workspace identity changed")
	}
	snapshot := api.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{
			Name:              run.Name,
			Namespace:         run.Namespace,
			UID:               run.UID,
			CreationTimestamp: run.CreationTimestamp,
			OwnerReferences:   run.OwnerReferences,
		},
		Spec: api.WorkflowRunSpec{
			AgentName:      run.Spec.AgentName,
			WorkflowName:   run.Spec.WorkflowName,
			Revision:       run.Spec.Revision,
			ScheduleRef:    run.Spec.ScheduleRef,
			TimeoutSeconds: run.Spec.TimeoutSeconds,
			Delivery:       run.Spec.Delivery,
			Baseline:       run.Spec.Baseline,
		},
		Status: api.WorkflowRunStatus{
			Phase:       run.Status.Phase,
			Message:     run.Status.Message,
			SessionID:   run.Status.SessionID,
			StartedAt:   run.Status.StartedAt,
			CompletedAt: run.Status.CompletedAt,
			Quiet:       run.Status.Quiet,
			Observation: run.Status.Observation,
			CanceledBy:  run.Status.CanceledBy,
		},
	}
	if occurrence := run.Annotations[api.WorkflowRunAnnotationScheduledFor]; occurrence != "" {
		snapshot.Annotations = map[string]string{api.WorkflowRunAnnotationScheduledFor: occurrence}
	}
	// A later skipped tick can extend the streak while a save is retried.
	if skipped := run.Annotations[api.WorkflowRunAnnotationSkipped]; skipped != "" {
		snapshot.Status.Message = skipped
	}
	for _, cond := range run.Status.Conditions {
		if cond.Type == api.WorkflowRunConditionReady {
			snapshot.Status.Conditions = []metav1.Condition{{Type: cond.Type, Status: cond.Status, Reason: cond.Reason}}
		}
	}
	for _, node := range run.Status.Nodes {
		node.Message = ""
		snapshot.Status.Nodes = append(snapshot.Status.Nodes, node)
	}
	c := Completion{Installation: id, WorkspaceID: ws.Spec.WorkspaceID, Run: snapshot}
	if err := c.Validate(id); err != nil {
		return err
	}
	k, err := key(id, string(ws.UID), string(run.UID))
	if err != nil {
		return err
	}
	body, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if len(body) > MaxBytes {
		return errors.New("workflow result exceeds storage limit")
	}
	_, err = s.Files.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      &s.Bucket,
		Key:         &k,
		Body:        bytes.NewReader(body),
		IfNoneMatch: aws.String("*"),
	})
	var conflict smithy.APIError
	if !errors.As(err, &conflict) || conflict.ErrorCode() != "PreconditionFailed" {
		return err
	}
	existing, _, err := s.Read(ctx, id, k)
	if err != nil {
		return err
	}
	if !bytes.Equal(body, existing) {
		return errors.New("conflicting stored workflow result")
	}
	return nil
}

// List returns one bounded page. The cursor is only a fairness hint and may be lost.
func (s *Store) List(ctx context.Context, id api.InstallationIdentity, after string, limit int32) (*s3.ListObjectsV2Output, error) {
	req := &s3.ListObjectsV2Input{
		Bucket:  &s.Bucket,
		Prefix:  aws.String(prefix(id)),
		MaxKeys: &limit,
	}
	if after != "" {
		req.StartAfter = &after
	}
	return s.Files.ListObjectsV2(ctx, req)
}

// Read verifies that the contents belong under the listed key.
func (s *Store) Read(ctx context.Context, id api.InstallationIdentity, k string) ([]byte, string, error) {
	if !strings.HasPrefix(k, prefix(id)) {
		return nil, "", errors.New("invalid workflow result prefix")
	}
	obj, err := s.Files.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.Bucket, Key: &k})
	if err != nil {
		return nil, "", err
	}
	defer obj.Body.Close()
	data, err := io.ReadAll(io.LimitReader(obj.Body, MaxBytes+1))
	if err != nil {
		return nil, "", err
	}
	var result Completion
	valid := len(data) <= MaxBytes && json.Unmarshal(data, &result) == nil && result.Validate(id) == nil
	if !valid || aws.ToString(obj.ETag) == "" {
		return nil, "", errors.New("invalid stored workflow result")
	}
	want, err := key(id, result.Run.Spec.Delivery.WorkspaceUID, string(result.Run.UID))
	if err != nil || want != k {
		return nil, "", errors.New("misplaced workflow result")
	}
	return data, *obj.ETag, nil
}

// Acknowledge retires exactly the object whose disposition was committed.
func (s *Store) Acknowledge(ctx context.Context, id api.InstallationIdentity, workspaceUID, runUID, etag string) error {
	k, err := key(id, workspaceUID, runUID)
	if err != nil {
		return err
	}
	if etag == "" || etag == "*" {
		return errors.New("invalid workflow result ETag")
	}
	_, err = s.Files.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.Bucket, Key: &k, IfMatch: &etag})
	// Some stores return 412 for a repeated conditional delete. Only absence
	// confirms the first delete. A different object must stay pending.
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode() == "PreconditionFailed" {
		_, headErr := s.Files.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.Bucket, Key: &k})
		if errors.As(headErr, &apiErr) && apiErr.ErrorCode() == "NotFound" {
			return nil
		}
	}
	return err
}
