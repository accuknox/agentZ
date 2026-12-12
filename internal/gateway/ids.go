package gateway

import (
	"cmp"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type traceSessionPageCursor struct {
	StartedAt time.Time `json:"started_at"`
	TraceID   string    `json:"trace_id"`
}

type spanPageCursor struct {
	StartTime time.Time `json:"start_time"`
	ID        int64     `json:"id"`
}

type eventPageCursor struct {
	EventTime time.Time `json:"event_time"`
	ID        int64     `json:"id"`
}

type observabilityQuery struct {
	after  *gatewayapi.EventTimeAfterQuery
	before *gatewayapi.EventTimeBeforeQuery
	action *gatewayapi.ActionQuery
}

type observabilityFilter struct {
	after  time.Time
	before time.Time
	action string
}

type workspacePageCursor struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

type agentSharePageCursor struct {
	CreatedAt time.Time `json:"created_at"`
	ID        string    `json:"id"`
}

func requestID(r *http.Request) string {
	if r == nil {
		return ""
	}
	if id := strings.TrimSpace(r.Header.Get("X-Request-ID")); id != "" {
		return id
	}

	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return uuid.UUID(b).String()
}

func validAgentName(name string, fields ...string) (string, *apiutil.APIError) {
	reserved := name == agentzv1alpha1.AgentNameMCPConnection
	allowed := name != "" && !reserved && len(name) <= 32
	if allowed && len(validation.IsDNS1123Label(name)) == 0 {
		return name, nil
	}

	field := "agent_name"
	if len(fields) > 0 && fields[0] != "" {
		field = fields[0]
	}
	return "", invalidRequest(gatewayapi.FieldError{Field: field, Message: "must be a valid agent name"})
}

func pageLimit(raw *gatewayapi.LimitQuery) int {
	return int(ptr.Deref(raw, 50))
}

func validTraceID(raw string) ([]byte, *apiutil.APIError) {
	return validHexID(raw, "trace_id", 16)
}

func validHexID(raw string, field string, size int) ([]byte, *apiutil.APIError) {
	raw = strings.TrimSpace(raw)
	out, err := hex.DecodeString(raw)
	if err != nil || len(out) != size || raw != strings.ToLower(raw) {
		return nil, invalidRequest(gatewayapi.FieldError{Field: field, Message: "must be a lowercase hexadecimal identifier"})
	}
	return out, nil
}

func decodeOptionalTraceCursor(raw string, set bool) ([]byte, *apiutil.APIError) {
	if !set {
		return nil, nil
	}
	return validTraceID(raw)
}

func decodeObservabilityQuery(query observabilityQuery) (observabilityFilter, *apiutil.APIError) {
	filter := observabilityFilter{
		after:  time.Unix(0, 0).UTC(),
		before: time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
	}
	if query.after != nil {
		filter.after = (*query.after).UTC()
	}
	if query.before != nil {
		filter.before = (*query.before).UTC()
	}
	if filter.after.After(filter.before) {
		return observabilityFilter{}, apiutil.BadRequest("event_time_after must be before or equal to event_time_before", errBadRequest)
	}
	if query.action != nil {
		filter.action = string(*query.action)
		if filter.action != "Allowed" && filter.action != "Blocked" {
			return observabilityFilter{}, apiutil.BadRequest("action must be Allowed or Blocked", errBadRequest)
		}
	}
	return filter, nil
}

func decodeOffsetPageToken(token *gatewayapi.PageTokenQuery) (int, *apiutil.APIError) {
	if token == nil || strings.TrimSpace(*token) == "" {
		return 0, nil
	}

	raw := strings.TrimSpace(*token)
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0, invalidPageToken(err)
	}

	offset, err := strconv.Atoi(string(decoded))
	if err != nil || offset < 0 {
		return 0, invalidPageToken(errBadRequest)
	}
	return offset, nil
}

type aggregatedEventPageCursor struct {
	LastSeen time.Time `json:"last_seen"`
}

type pageCursor interface {
	valid() bool
}

func (c traceSessionPageCursor) valid() bool    { return !c.StartedAt.IsZero() && c.TraceID != "" }
func (c spanPageCursor) valid() bool            { return !c.StartTime.IsZero() && c.ID >= 1 }
func (c eventPageCursor) valid() bool           { return !c.EventTime.IsZero() && c.ID >= 1 }
func (c workspacePageCursor) valid() bool       { return c.Name != "" && c.ID != "" }
func (c agentSharePageCursor) valid() bool      { return !c.CreatedAt.IsZero() && c.ID != "" }
func (c aggregatedEventPageCursor) valid() bool { return !c.LastSeen.IsZero() }

func decodeCursorPageToken[T pageCursor](token *gatewayapi.PageTokenQuery) (T, bool, *apiutil.APIError) {
	var cursor T
	if token == nil || strings.TrimSpace(*token) == "" {
		return cursor, false, nil
	}

	raw := strings.TrimSpace(*token)
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return cursor, false, invalidPageToken(err)
	}
	if err := json.Unmarshal(decoded, &cursor); err != nil || !cursor.valid() {
		var zero T
		return zero, false, invalidPageToken(cmp.Or(err, errBadRequest))
	}
	return cursor, true, nil
}

func invalidPageToken(err error) *apiutil.APIError {
	return apiutil.BadRequest("page_token is invalid", err)
}

func offsetPage[T any](items []T, offset, limit int) ([]T, string) {
	start := min(offset, len(items))
	end := min(start+limit, len(items))
	if end < len(items) {
		return items[start:end], encodeOffsetToken(end)
	}
	return items[start:end], ""
}

func encodeOffsetToken(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(offset)))
}

func encodeCursorPageToken(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}
