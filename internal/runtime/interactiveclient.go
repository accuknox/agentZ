package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

// ResultHeaders restores the response headers allowed for this operation.
func ResultHeaders(r *pb.InteractiveResult, operation string) http.Header {
	h := http.Header{}
	set := func(k, v string) {
		if v != "" {
			h.Set(k, v)
		}
	}
	set("Content-Type", r.ContentType)
	set("Content-Disposition", r.Disposition)
	set("Cache-Control", r.CacheControl)
	set("Content-Range", r.ContentRange)
	set("X-Next-Cursor", r.NextCursor)
	switch operation {
	case "fs.read", "experimental.blob.get", "experimental.media.get", "experimental.artifacts.view":
		set("ETag", r.Etag)
		set("Last-Modified", r.LastModified)
		set("Content-Security-Policy", r.ContentSecurityPolicy)
		if r.AcceptsRanges {
			h.Set("Accept-Ranges", "bytes")
		}
		if r.Nosniff {
			h.Set("X-Content-Type-Options", "nosniff")
		}
	}
	if r.Status == http.StatusSwitchingProtocols {
		h.Set("Connection", "Upgrade")
		h.Set("Upgrade", "websocket")
		h.Set("Sec-WebSocket-Accept", r.SocketAccept)
		return h
	}
	if r.Length >= 0 && r.Status != http.StatusNoContent {
		h.Set("Content-Length", strconv.FormatInt(r.Length, 10))
	}
	return h
}

type interactiveStream struct {
	stream pb.Interactive_ConnectClient
	cancel context.CancelFunc
	data   []byte
}

// OpenInteractive starts a single authenticated exchange. Only a successful
// WebSocket upgrade may be used for duplex traffic. Close ends both halves.
func OpenInteractive(req *http.Request, open *pb.InteractiveOpen, client pb.InteractiveClient) (*http.Response, error) {
	start := client.Connect
	if interactiveBulk(open) {
		start = client.Transfer
	}
	return OpenExchange(req, open, start)
}

// OpenExchange streams a single operation and never resends it after a lost response.
func OpenExchange(req *http.Request, open *pb.InteractiveOpen, start func(context.Context, ...grpc.CallOption) (pb.Interactive_ConnectClient, error)) (*http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	stream, err := start(ctx)
	if err != nil {
		cancel()
		return nil, err
	}
	body := &interactiveStream{stream: stream, cancel: cancel}
	err = stream.Send(&pb.InteractiveInput{Open: open})
	if err == nil && open.Upgrade == nil {
		sends := open.GetDelegated().GetLength() > 0 || open.GetNative().GetHasBody()
		if sends || open.GetBrowser() != nil && req.Method != http.MethodGet {
			_, err = io.Copy(body, req.Body)
		}
		if err == nil {
			err = stream.CloseSend()
		}
	}
	if err != nil && !errors.Is(err, io.EOF) {
		cancel()
		return nil, err
	}
	first, err := stream.Recv()
	if err != nil {
		cancel()
		return nil, err
	}
	result := first.Result
	upgraded := open.Upgrade != nil && result.GetStatus() == http.StatusSwitchingProtocols
	malformed := result == nil || len(first.Data) != 0
	if malformed || result.Status < 200 && !upgraded || result.Status > 599 {
		cancel()
		return nil, status.Error(codes.Internal, "Invalid interactive response")
	}
	code := int(result.Status)
	headers := ResultHeaders(result, open.GetNative().GetOperation())
	if open.GetDelegated() != nil {
		for name, value := range result.DelegatedHeaders {
			if slices.Contains(DelegatedResponseHeaders, name) {
				headers.Set(name, value)
			}
		}
	}
	return &http.Response{
		StatusCode:    code,
		Status:        fmt.Sprintf("%d %s", code, http.StatusText(code)),
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        headers,
		ContentLength: result.Length,
		Body:          body,
		Request:       req,
	}, nil
}

// Read copies the data frames of the response.
func (b *interactiveStream) Read(p []byte) (int, error) {
	if len(b.data) == 0 {
		msg, err := b.stream.Recv()
		if err != nil {
			return 0, err
		}
		if msg.Result != nil || len(msg.Data) == 0 || len(msg.Data) > interactiveChunk {
			return 0, errors.New("invalid interactive data")
		}
		b.data = msg.Data
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	return n, nil
}

// Write sends p in frames of at most interactiveChunk bytes.
func (b *interactiveStream) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		size := min(len(p), interactiveChunk)
		if err := b.stream.Send(&pb.InteractiveInput{Data: p[:size]}); err != nil {
			return n, err
		}
		p = p[size:]
		n += size
	}
	return n, nil
}

// Close ends both halves of the exchange.
func (b *interactiveStream) Close() error { b.cancel(); return nil }
