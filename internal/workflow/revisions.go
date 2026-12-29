package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/google/uuid"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gwreq"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	// MaxDefinitionBytes bounds a reassembled publication independently of the link frame size.
	MaxDefinitionBytes = 8 << 20
	// RevisionHeader selects a pinned revision on a tenant-authorized manager request.
	RevisionHeader = "X-AgentZ-Workflow-Revision"
	// RevisionFinalizer retains the workflow until its worker objects have been reclaimed.
	RevisionFinalizer = "agentz.accuknox.com/workflow-revisions"
)

// Revision identifies an immutable graph within one incarnation of a workflow.
type Revision struct {
	Namespace, Agent, Workflow, UID, ID string
}

// CurrentRevision identifies the graph selected by a live Workflow.
func CurrentRevision(w *api.Workflow) Revision {
	return Revision{
		Namespace: w.Namespace,
		Agent:     w.Spec.AgentName,
		Workflow:  w.Spec.WorkflowName,
		UID:       string(w.UID),
		ID:        w.Spec.Revision,
	}
}

// RunRevision returns the publication pinned at admission.
func RunRevision(run *api.WorkflowRun) Revision {
	return Revision{
		Namespace: run.Namespace,
		Agent:     run.Spec.AgentName,
		Workflow:  run.Spec.WorkflowName,
		UID:       run.Spec.WorkflowUID,
		ID:        run.Spec.Revision,
	}
}

// ReadRevision loads an exact revision, including after a newer one is published.
type ReadRevision func(context.Context, Revision) (*gatewayapi.Workflow, error)

// GatewayReader lets the hosted manager read PostgreSQL revisions without database credentials.
func GatewayReader(c *gatewayapi.ClientWithResponses, tokenPath string) ReadRevision {
	return func(ctx context.Context, key Revision) (*gatewayapi.Workflow, error) {
		tenant := gwreq.RequestEditor(tokenPath, key.Namespace)
		revision := func(_ context.Context, req *http.Request) error {
			req.Header.Set(RevisionHeader, key.ID)
			return nil
		}
		resp, err := c.GetWorkflowWithResponse(ctx, key.Agent, key.Workflow, tenant, revision)
		if err != nil {
			return nil, err
		}
		if resp.JSON200 == nil {
			return nil, fmt.Errorf("read workflow revision %s: HTTP %d", key.ID, resp.StatusCode())
		}
		return resp.JSON200, nil
	}
}

// Objects stores worker revisions in the existing private bucket.
type Objects struct {
	Files  *s3.Client
	Bucket string
}

func (s Objects) prefix(ns, uid string) (string, error) {
	if s.Files == nil || s.Bucket == "" {
		return "", errors.New("workflow object storage unavailable")
	}
	if ns == "" || uid == "" || strings.ContainsAny(ns+uid, "/\\.\x00") {
		return "", errors.New("invalid workflow identity")
	}
	return "workflow-revisions/" + ns + "/" + uid + "/", nil
}

func (s Objects) key(r Revision) (string, error) {
	p, err := s.prefix(r.Namespace, r.UID)
	if err != nil {
		return "", err
	}
	if err := uuid.Validate(r.ID); err != nil {
		return "", err
	}
	return p + r.ID, nil
}

// Put accepts a retried upload only when the original bytes match.
func (s Objects) Put(ctx context.Context, r Revision, raw []byte) error {
	k, err := s.key(r)
	if err != nil {
		return err
	}
	_, err = s.Files.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      &s.Bucket,
		Key:         &k,
		Body:        bytes.NewReader(raw),
		IfNoneMatch: aws.String("*"),
	})
	var conflict smithy.APIError
	if !errors.As(err, &conflict) || conflict.ErrorCode() != "PreconditionFailed" {
		return err
	}
	previous, err := s.read(ctx, k)
	if err != nil {
		return err
	}
	if !bytes.Equal(previous, raw) {
		return errors.New("conflicting workflow revision")
	}
	return nil
}

func (s Objects) read(ctx context.Context, k string) ([]byte, error) {
	obj, err := s.Files.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.Bucket, Key: &k})
	if err != nil {
		return nil, err
	}
	defer obj.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(obj.Body, MaxDefinitionBytes+1))
	if len(raw) > MaxDefinitionBytes {
		return nil, errors.New("workflow exceeds revision size limit")
	}
	return raw, err
}

// Get verifies the graph belongs to the requested agent and workflow.
func (s Objects) Get(ctx context.Context, r Revision) (*gatewayapi.Workflow, error) {
	k, err := s.key(r)
	if err != nil {
		return nil, err
	}
	raw, err := s.read(ctx, k)
	if err != nil {
		return nil, err
	}
	var graph gatewayapi.Workflow
	if err := json.Unmarshal(raw, &graph); err != nil {
		return nil, err
	}
	if graph.AgentName != r.Agent || graph.WorkflowName != r.Workflow {
		return nil, errors.New("misplaced workflow revision")
	}
	return &graph, nil
}

// Delete removes a bounded page of revisions belonging to the deleted UID.
func (s Objects) Delete(ctx context.Context, w *api.Workflow) (bool, error) {
	p, err := s.prefix(w.Namespace, string(w.UID))
	if err != nil {
		return false, err
	}
	page, err := s.Files.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: &s.Bucket, Prefix: &p, MaxKeys: aws.Int32(64)})
	if err != nil {
		return false, err
	}
	for _, obj := range page.Contents {
		if !strings.HasPrefix(aws.ToString(obj.Key), p) {
			return false, errors.New("invalid workflow revision prefix")
		}
		_, err = s.Files.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.Bucket, Key: obj.Key})
		if err != nil {
			return false, err
		}
	}
	return !aws.ToBool(page.IsTruncated), nil
}
