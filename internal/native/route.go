// Package native describes the operations of the packaged OpenCode release.
package native

import (
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/accuknox/agentz/internal/authorization"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

const prefix = "/api/opencode/{agentName}"

// Route is a reviewed native operation. Body names the only content type it
// accepts. Secret marks an operation on OpenCode's own credential store.
type Route struct {
	ID, Method, Path, Body string
	Operation              authorization.Operation
	Query                  []string
	Websocket, Secret      bool
}

// Match is a native path resolved to its operation and path parameters.
type Match struct {
	ID, Method, Path string
	Operation        authorization.Operation
	Params           map[string]string
}

var (
	router = chi.NewRouter()
	byID   = map[string]Route{}
	byPath = map[string]Route{}
	// tickets are the operations that may request a ticket preflight.
	tickets = []string{"pty.connect.token", "experimental.persistentPty.connectToken", "experimental.mcp.client.token"}
)

func init() {
	for _, route := range Routes {
		route.Path = strings.TrimPrefix(route.Path, prefix)
		router.MethodFunc(route.Method, route.Path, func(http.ResponseWriter, *http.Request) {})
		byPath[route.Method+" "+route.Path] = route
		byID[route.ID] = route
	}
}

// Lookup returns the route for an operation ID, or the zero value for an unknown ID.
func Lookup(id string) Route { return byID[id] }

// Resolve matches a native path. A nil match with true means the method is wrong.
func Resolve(method, path string) (*Match, bool) {
	ctx := chi.NewRouteContext()
	if !router.Match(ctx, method, path) {
		for _, other := range []string{"GET", "POST", "PUT", "DELETE", "PATCH"} {
			if method != other && router.Match(chi.NewRouteContext(), other, path) {
				return nil, true
			}
		}
		return nil, false
	}
	route := byPath[method+" "+ctx.RoutePattern()]
	params := make(map[string]string, len(ctx.URLParams.Keys))
	for i, k := range ctx.URLParams.Keys {
		params[k] = ctx.URLParams.Values[i]
	}
	return &Match{route.ID, route.Method, route.Path, route.Operation, params}, false
}

// Path parameters must round-trip to the same operation. For example a
// session ID of "active" would otherwise turn a read into a different read.
func (r Route) path(params map[string]string) (string, error) {
	parts := strings.Split(r.Path, "/")
	for i, part := range parts {
		if part != "*" && !strings.HasPrefix(part, "{") {
			continue
		}
		value := params[strings.Trim(part, "{}")]
		if strings.ContainsAny(value, "\\%\x00") || part != "*" && strings.Contains(value, "/") {
			return "", ErrArgument
		}
		for s := range strings.SplitSeq(value, "/") {
			if s == "." || s == ".." || s == "" && part != "*" {
				return "", ErrArgument
			}
		}
		parts[i] = value
	}
	path := strings.Join(parts, "/")
	match, _ := Resolve(r.Method, path)
	if match == nil || match.ID != r.ID || !maps.Equal(match.Params, params) {
		return "", ErrArgument
	}
	return path, nil
}

// ErrArgument rejects an operation or argument outside the reviewed route.
var ErrArgument = errors.New("invalid native operation or arguments")

// RPC lists only the subordinate methods registered by the packaged plugins.
// Their input and output schemas are checked by the plugin's RPC dispatcher.
var RPC = map[string][]string{
	"opencode.goal":        {"get"},
	"experimental.browser": {"attach", "state", "command", "result", "tunnel.ticket", "tunnel.grant", "tunnel.open", "tunnel.read", "tunnel.write", "tunnel.close"},
}

// ManagedCredentials explains where to manage the credentials that native
// secret operations would otherwise expose.
const ManagedCredentials = "Use Secrets, Inference Providers or MCP Connections to manage encrypted credentials for this cluster."

// Restriction is checked before transmitting any input and again on receipt.
func (r Route) Restriction() string {
	switch {
	case r.Secret && r.ID != "credential.list":
		return ManagedCredentials
	case r.ID == "debug.heapDump":
		return "Heap snapshots can contain credentials. Ask your cluster administrator for local diagnostics."
	case r.ID == "experimental.machine.add" || r.ID == "experimental.machine.link":
		return "Native machine pairing is unavailable on this cluster. Use the agent’s Connect tab."
	}
	return ""
}

// Bulk identifies transfers that use the link's separate bulk connection.
func (r Route) Bulk() bool {
	switch r.ID {
	case "experimental.artifacts.view", "experimental.media.get", "experimental.blob.get", "experimental.fs.write", "experimental.session.import", "experimental.session.export", "fs.read":
		return true
	}
	return false
}

// Streaming reports whether this call needs a stream, including nested RPC methods.
func (r Route) Streaming(params map[string]string) bool {
	return r.Bulk() || r.Websocket || r.ID == "event.subscribe" || r.ID == "experimental.session.log" || r.ID == "rpc.call" && params["method"] == "attach"
}

// Terminal identifies both temporary and persistent terminal connections.
func (r Route) Terminal() bool {
	return r.ID == "pty.connect" || r.ID == "experimental.persistentPty.connect"
}

// Call extracts only the arguments declared by this operation. Authentication,
// forwarded headers and arbitrary client query fields never enter the link.
func (m *Match) Call(req *http.Request) *pb.NativeCall {
	r := Lookup(m.ID)
	call := &pb.NativeCall{
		Operation:  m.ID,
		Parameters: m.Params,
		HasBody:    r.Body != "" && req.Body != nil && req.Body != http.NoBody,
	}
	query := req.URL.Query()
	for _, name := range r.Query {
		for _, v := range query[name] {
			call.Query = append(call.Query, &pb.QueryArgument{Name: name, Value: v})
		}
	}
	switch m.ID {
	case "fs.read":
		call.IfModifiedSince = req.Header.Get("If-Modified-Since")
		fallthrough
	case "experimental.blob.get":
		call.Conditions = &pb.ReadConditions{
			Range:       req.Header.Get("Range"),
			IfRange:     req.Header.Get("If-Range"),
			IfNoneMatch: req.Header.Get("If-None-Match"),
		}
	case "experimental.media.get":
		call.Conditions = &pb.ReadConditions{IfNoneMatch: req.Header.Get("If-None-Match")}
	case "experimental.browser.tunnel":
		call.Tunnel = &pb.BrowserTunnel{
			Session:    req.Header.Get("X-Opencode-Browser-Session"),
			Connection: req.Header.Get("X-Opencode-Browser-Connection"),
			Ticket:     req.Header.Get("X-Opencode-Browser-Ticket"),
			Protocol:   req.Header.Get("X-Opencode-Browser-Protocol"),
		}
	}
	call.TicketPreflight = slices.Contains(tickets, m.ID) && req.Header.Get("X-Opencode-Ticket") == "1"
	if !strings.HasPrefix(m.ID, "pty.") && !strings.HasPrefix(m.ID, "experimental.persistentPty.") {
		call.Origin = req.Header.Get("Origin")
	}
	return call
}

// Request reconstructs the HTTP request from the arguments allowed by the route.
func (r Route) Request(call *pb.NativeCall, remote bool) (*http.Request, error) {
	if r.ID == "" || r.ID != call.GetOperation() || call.HasBody && r.Body == "" {
		return nil, ErrArgument
	}
	methods := RPC[call.Parameters["rpcID"]]
	if r.ID == "rpc.call" && !slices.Contains(methods, call.Parameters["method"]) {
		return nil, ErrArgument
	}
	path, err := r.path(call.Parameters)
	if err != nil {
		return nil, err
	}
	query := url.Values{}
	for _, arg := range call.Query {
		if arg == nil || !slices.Contains(r.Query, arg.Name) {
			return nil, ErrArgument
		}
		query.Add(arg.Name, arg.Value)
	}
	if remote && slices.Contains(r.Query, "location[directory]") {
		query.Set("location[directory]", "/home/agentz")
	}
	if len(query["ticket"]) > 1 || len(query["sessionID"]) > 1 {
		return nil, ErrArgument
	}
	req := &http.Request{
		Method: r.Method,
		URL:    &url.URL{Path: path, RawQuery: query.Encode()},
		Header: http.Header{},
	}
	if call.IfModifiedSince != "" {
		if r.ID != "fs.read" {
			return nil, ErrArgument
		}
		req.Header.Set("If-Modified-Since", call.IfModifiedSince)
	}
	if c := call.Conditions; c != nil {
		ranges := r.ID == "fs.read" || r.ID == "experimental.blob.get"
		etag := r.ID == "experimental.media.get" && c.Range == "" && c.IfRange == ""
		if c.IfMatch != "" || !ranges && !etag {
			return nil, ErrArgument
		}
		if c.Range != "" {
			req.Header.Set("Range", c.Range)
		}
		if c.IfRange != "" {
			req.Header.Set("If-Range", c.IfRange)
		}
		if c.IfNoneMatch != "" {
			req.Header.Set("If-None-Match", c.IfNoneMatch)
		}
	}
	if call.Origin != "" {
		req.Header.Set("Origin", call.Origin)
	}
	if call.HasBody {
		req.Header.Set("Content-Type", r.Body)
	}
	if call.TicketPreflight {
		if !slices.Contains(tickets, r.ID) {
			return nil, ErrArgument
		}
		req.Header.Set("X-Opencode-Ticket", "1")
	}
	if t := call.Tunnel; t != nil {
		if r.ID != "experimental.browser.tunnel" {
			return nil, ErrArgument
		}
		req.Header.Set("X-Opencode-Browser-Session", t.Session)
		req.Header.Set("X-Opencode-Browser-Connection", t.Connection)
		req.Header.Set("X-Opencode-Browser-Ticket", t.Ticket)
		req.Header.Set("X-Opencode-Browser-Protocol", t.Protocol)
	}
	if r.ID == "event.subscribe" {
		req.Header.Set("Accept", "text/event-stream")
	}
	return req, nil
}
