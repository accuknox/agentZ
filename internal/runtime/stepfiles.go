package runtime

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
	"sigs.k8s.io/controller-runtime/pkg/client"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/steps"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// StepFileURLTTL bounds how long a leaked presigned URL stays usable. A
// transfer only has to start within it.
const StepFileURLTTL = 10 * time.Minute

// StepFileReader is the part of the S3 API that reading step files uses.
type StepFileReader interface {
	s3.HeadObjectAPIClient
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
}

// StepFiles reads the files that steps stored in this cluster's bucket.
type StepFiles struct {
	// Batches lists the batches of a run.
	Batches client.Reader
	Files   StepFileReader
	Signer  *s3.PresignClient
	Bucket  string
	// PublicEndpoint is where browsers reach the bucket, when that differs
	// from the endpoint of Signer.
	PublicEndpoint string
}

// StoredStepFile is one object in the bucket.
type StoredStepFile struct {
	Key, Name, ETag string
	Type            gatewayapi.StepOutputType
}

// Locate finds the stored file that ref names in run. Its key comes from the
// batches the run compiled.
func (s StepFiles) Locate(ctx context.Context, prefix string, run *api.StepRun, ref gatewayapi.ArtifactRef) (StoredStepFile, error) {
	batches, err := steps.Batches(ctx, s.Batches, run)
	if err != nil {
		return StoredStepFile{}, err
	}
	file, err := steps.Locate(ref, batches)
	if err != nil {
		return StoredStepFile{}, status.Error(codes.InvalidArgument, err.Error())
	}
	key := prefix + file.Key
	head, err := s.Files.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &s.Bucket, Key: &key})
	if err != nil {
		return StoredStepFile{}, bucketError(err)
	}
	name := path.Base(file.Key)
	switch {
	case ref.Log != nil && *ref.Log:
		_, task, _ := strings.Cut(*ref.StepId, ".")
		name = task + ".log"
	case file.Type == gatewayapi.StepOutputTypeDirectory:
		name += ".tar.gz"
	}
	return StoredStepFile{
		Key:  key,
		Name: name,
		ETag: aws.ToString(head.ETag),
		Type: file.Type,
	}, nil
}

// Sign returns a URL that downloads file from the bucket itself.
func (s StepFiles) Sign(ctx context.Context, file StoredStepFile) (string, time.Time, error) {
	expires := time.Now().Add(StepFileURLTTL)
	public := s3.WithPresignClientFromClientOptions(func(options *s3.Options) {
		if s.PublicEndpoint != "" {
			options.BaseEndpoint = &s.PublicEndpoint
		}
	})
	signed, err := s.Signer.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket:                     &s.Bucket,
		Key:                        &file.Key,
		ResponseContentDisposition: new(attachment(file.Name)),
	}, public, s3.WithPresignExpires(StepFileURLTTL))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sign %s: %w", file.Key, err)
	}
	return signed.URL, expires, nil
}

func attachment(name string) string {
	return mime.FormatMediaType("attachment", map[string]string{"filename": name})
}

func bucketError(err error) error {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return status.Errorf(codes.Unavailable, "read step file: %v", err)
	}
	switch apiErr.ErrorCode() {
	case "NotFound", "NoSuchKey":
		return status.Error(codes.NotFound, "this file was never stored")
	case "PreconditionFailed":
		return status.Error(codes.Aborted, "this file was replaced. Download it again")
	case "InvalidRange":
		return status.Error(codes.OutOfRange, "the requested range is outside the file")
	}
	return status.Errorf(codes.Unavailable, "read step file: %v", err)
}

// stepFiles serves step files to the control plane.
type stepFiles struct {
	pb.UnimplementedStepFilesServer
	store  StepFiles
	reader client.Reader
}

// ResolveWorkflow binds the files of a workflow run to its current incarnation.
func (s *stepFiles) ResolveWorkflow(ctx context.Context, req *pb.WorkflowFileSource) (*pb.WorkflowFileBinding, error) {
	_, binding, err := workflowStepParent(ctx, s.reader, req.GetAgent(), req.GetName())
	return binding, err
}

// Locate finds a stored file of a run's steps.
func (s *stepFiles) Locate(ctx context.Context, req *pb.LocateStepFileRequest) (*pb.StepFile, error) {
	run, file, err := s.locate(ctx, req, "")
	if err != nil {
		return nil, err
	}
	located := &pb.StepFile{
		Source: req,
		RunUid: string(run.UID),
		Etag:   file.ETag,
		Type:   string(file.Type),
	}
	if s.store.PublicEndpoint == "" {
		return located, nil
	}
	url, expires, err := s.store.Sign(ctx, file)
	if err != nil {
		slog.ErrorContext(ctx, "sign step file", slog.Any("err", err))
		return nil, status.Error(codes.Internal, "the file could not be signed")
	}
	located.Url, located.UrlExpiresAt = url, timestamppb.New(expires)
	return located, nil
}

// Read sends the file that Locate found, and refuses one that replaced it.
func (s *stepFiles) Read(req *pb.ReadStepFileRequest, stream grpc.ServerStreamingServer[pb.Content]) error {
	ctx := stream.Context()
	if req.GetFile().GetRunUid() == "" || req.File.Etag == "" {
		return status.Error(codes.NotFound, "The steps that stored this file were deleted")
	}
	_, file, err := s.locate(ctx, req.File.Source, req.File.RunUid)
	if err != nil {
		return err
	}
	in := &s3.GetObjectInput{
		Bucket:  &s.store.Bucket,
		Key:     &file.Key,
		IfMatch: &req.File.Etag,
	}
	if req.Range != "" {
		in.Range = &req.Range
	}
	object, err := s.store.Files.GetObject(ctx, in)
	if err != nil {
		return bucketError(err)
	}
	defer object.Body.Close()
	resp := &http.Response{
		StatusCode:    http.StatusOK,
		Body:          object.Body,
		ContentLength: -1,
		Header: http.Header{
			"Accept-Ranges":       {"bytes"},
			"Content-Type":        {cmp.Or(aws.ToString(object.ContentType), "application/octet-stream")},
			"Content-Disposition": {attachment(file.Name)},
			"Etag":                {req.File.Etag},
		},
	}
	if object.ContentLength != nil {
		resp.ContentLength = *object.ContentLength
	}
	if object.LastModified != nil {
		resp.Header.Set("Last-Modified", object.LastModified.UTC().Format(http.TimeFormat))
	}
	if object.ContentRange != nil {
		resp.StatusCode = http.StatusPartialContent
		resp.Header.Set("Content-Range", *object.ContentRange)
	}
	return sendContent(resp, stream.Send)
}

func (s *stepFiles) locate(ctx context.Context, req *pb.LocateStepFileRequest, uid string) (*api.StepRun, StoredStepFile, error) {
	var ref gatewayapi.ArtifactRef
	if err := json.Unmarshal(req.GetRefJson(), &ref); err != nil {
		return nil, StoredStepFile{}, status.Error(codes.InvalidArgument, "invalid file reference")
	}
	run, err := s.stepRun(ctx, req)
	if err != nil {
		return nil, StoredStepFile{}, err
	}
	if run == nil || uid != "" && string(run.UID) != uid {
		return nil, StoredStepFile{}, status.Error(codes.NotFound, "no files for this run")
	}
	tenant, err := steps.RunTenant(ctx, s.reader, run)
	if err != nil {
		return nil, StoredStepFile{}, err
	}
	file, err := s.store.Locate(ctx, steps.RunPrefix(tenant, run.Namespace, run.UID), run, ref)
	return run, file, err
}

func (s *stepFiles) stepRun(ctx context.Context, req *pb.LocateStepFileRequest) (*api.StepRun, error) {
	source := req.GetWorkflow()
	if source == nil {
		return conversationStepRun(ctx, s.reader, req.GetConversation())
	}
	parent, binding, err := workflowStepParent(ctx, s.reader, source.Agent, source.Name)
	if err != nil {
		return nil, err
	}
	if !proto.Equal(source.Binding, binding) {
		return nil, status.Error(codes.NotFound, "The workflow run changed")
	}
	return steps.ForWorkflow(ctx, s.reader, parent)
}

// ReadStepFile opens file on the cluster at the other end of conn.
func ReadStepFile(ctx context.Context, conn grpc.ClientConnInterface, req *pb.ReadStepFileRequest) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	stream, err := pb.NewStepFilesClient(conn).Read(ctx, req)
	if err != nil {
		cancel(err)
		return nil, err
	}
	return receiveContent(ctx, cancel, stream.Recv)
}
