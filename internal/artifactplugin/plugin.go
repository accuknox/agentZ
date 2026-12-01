// Package artifactplugin is the AgentZ Argo artifact plugin. It moves a step
// pod's files directly between the pod and the bucket through URLs the
// gateway presigns for that pod, and never holds a bucket credential.
package artifactplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/argoproj/argo-workflows/v4/pkg/apiclient/artifact"
	"google.golang.org/grpc"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/steps"
)

const attempts = 5

// Plugin serves Argo's artifact plugin API: Load and Save only.
type Plugin struct {
	artifact.UnimplementedArtifactServiceServer
	// Gateway is the gateway's base URL.
	Gateway string
	// TokenPath holds the pod's gateway-audience token. It is reread on
	// every attempt because the kubelet rotates it.
	TokenPath string
	Client    *http.Client
	// Backoff is the wait before the second attempt; it doubles after each.
	Backoff time.Duration
}

// Serve answers Argo on socket until ctx ends.
func Serve(ctx context.Context, socket string, p *Plugin) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", socket)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", socket, err)
	}
	server := grpc.NewServer()
	artifact.RegisterArtifactServiceServer(server, p)
	go func() {
		<-ctx.Done()
		server.GracefulStop()
	}()
	return server.Serve(listener)
}

// Load downloads an input to path.
func (p *Plugin) Load(ctx context.Context, req *artifact.LoadArtifactRequest) (*artifact.LoadArtifactResponse, error) {
	key := req.GetInputArtifact().GetPlugin().GetKey()
	err := p.retry(ctx, func() error {
		target, err := p.presign(ctx, steps.ArtifactRequest{Key: key})
		if err != nil {
			return err
		}
		return download(ctx, p.Client, target, key, req.GetPath())
	})
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", key, err)
	}
	return &artifact.LoadArtifactResponse{Success: true}, nil
}

// Save uploads the file at path; Argo has already archived a directory.
func (p *Plugin) Save(ctx context.Context, req *artifact.SaveArtifactRequest) (*artifact.SaveArtifactResponse, error) {
	key := req.GetOutputArtifact().GetPlugin().GetKey()
	info, err := os.Stat(req.GetPath())
	if err != nil {
		return nil, fmt.Errorf("save %s: %w", key, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("save %s: %s is a directory; declare the output with type directory", key, req.GetPath())
	}
	err = p.retry(ctx, func() error {
		target, err := p.presign(ctx, steps.ArtifactRequest{Key: key, Save: true, Size: info.Size()})
		if err != nil {
			return err
		}
		return upload(ctx, p.Client, target, key, req.GetPath(), info.Size())
	})
	if err != nil {
		return nil, fmt.Errorf("save %s: %w", key, err)
	}
	return &artifact.SaveArtifactResponse{Success: true}, nil
}

// final marks an error retrying cannot fix: the gateway refused the file.
type final struct{ error }

func (p *Plugin) retry(ctx context.Context, transfer func() error) error {
	wait := p.Backoff
	for attempt := 1; ; attempt++ {
		err := transfer()
		if err == nil || errors.As(err, new(final)) || attempt == attempts {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(wait):
		}
		wait *= 2
	}
}

// presign asks the gateway for a URL valid for this one transfer.
func (p *Plugin) presign(ctx context.Context, req steps.ArtifactRequest) (*url.URL, error) {
	token, err := os.ReadFile(p.TokenPath)
	if err != nil {
		return nil, fmt.Errorf("read gateway token: %w", err)
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(p.Gateway, "/")+steps.ArtifactRoute, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	res, err := p.Client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("ask the gateway: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		err := fmt.Errorf("gateway answered %s: %s", res.Status, detail)
		if res.StatusCode < 500 && res.StatusCode != http.StatusTooManyRequests {
			return nil, final{err}
		}
		return nil, err
	}
	var grant gatewayapi.ArtifactURL
	if err := json.NewDecoder(res.Body).Decode(&grant); err != nil {
		return nil, fmt.Errorf("decode gateway answer: %w", err)
	}
	return url.Parse(grant.Url)
}

func download(ctx context.Context, client *http.Client, target *url.URL, key, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download from %s: %w", target.Host, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("download from %s: %s", target.Host, res.Status)
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	n, err := io.Copy(file, res.Body)
	if err = errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("download from %s: %w", target.Host, err)
	}
	if res.ContentLength >= 0 && n != res.ContentLength {
		return fmt.Errorf("download from %s: got %d of %d bytes", target.Host, n, res.ContentLength)
	}
	slog.InfoContext(ctx, "loaded step file", "key", key, "bytes", n, "bucket", target.Host)
	return nil
}

func upload(ctx context.Context, client *http.Client, target *url.URL, key, path string, size int64) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target.String(), file)
	if err != nil {
		return err
	}
	// The bucket stores exactly the size the gateway checked and signed. Go
	// would send an empty file chunked, as of unknown length.
	req.ContentLength = size
	if size == 0 {
		req.Body = http.NoBody
	}
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("upload to %s: %w", target.Host, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return fmt.Errorf("upload to %s: %s %s", target.Host, res.Status, detail)
	}
	slog.InfoContext(ctx, "saved step file", "key", key, "bytes", size, "bucket", target.Host)
	return nil
}
