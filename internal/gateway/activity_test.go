package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/native"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

var activityLeaseName = readinessAgentName + agentzv1alpha1.AgentActivityLeaseSuffix

type activityCall struct {
	method string
	path   string
	wake   bool
}

type activityCase struct {
	agent         *agentzv1alpha1.Agent
	actor         requestActorType
	workspaceType agentzv1alpha1.WorkspaceType
	activity      gatewaydb.GatewayAgentActivityRow
	active        string
	// browser answers the activity request of an Agent with a browser.
	browser  string
	status   int
	inFlight bool
	dialed   bool
}

// queuedPromptCase is an Agent that cannot take a prompt yet. Stopping means
// the Agent controller marked it asleep while it still shows ready.
type queuedPromptCase struct {
	agent     *agentzv1alpha1.Agent
	workspace gatewaydb.WorkspaceType
	stopping  bool
}

// activityQueries reports the Agent's stored activity.
type activityQueries struct {
	*readinessQueries
	activity gatewaydb.GatewayAgentActivityRow
}

func (q *activityQueries) GatewayAgentActivity(context.Context, gatewaydb.GatewayAgentActivityParams) (gatewaydb.GatewayAgentActivityRow, error) {
	return q.activity, nil
}

func activityLease(t *testing.T, svc *Service) *coordinationv1.Lease {
	t.Helper()
	lease, err := svc.kube.clientset.CoordinationV1().Leases(testWorkspaceNS).Get(t.Context(), activityLeaseName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return lease
}

func updateLease(t *testing.T, svc *Service, update func(*coordinationv1.Lease)) {
	t.Helper()
	lease := activityLease(t, svc)
	update(lease)
	_, err := svc.kube.clientset.CoordinationV1().Leases(testWorkspaceNS).Update(t.Context(), lease, metav1.UpdateOptions{})
	if err != nil {
		t.Fatal(err)
	}
}

func renew(t *testing.T, svc *Service, at time.Time) {
	t.Helper()
	updateLease(t, svc, func(lease *coordinationv1.Lease) {
		lease.Spec.RenewTime = &metav1.MicroTime{Time: at}
	})
}

// markAsleep sets or clears the Agent controller's mark that it is stopping
// the Agent.
func markAsleep(t *testing.T, svc *Service, asleep bool) {
	t.Helper()
	updateLease(t, svc, func(lease *coordinationv1.Lease) {
		delete(lease.Annotations, agentzv1alpha1.AgentAsleepAnnotation)
		if asleep {
			metav1.SetMetaDataAnnotation(&lease.ObjectMeta, agentzv1alpha1.AgentAsleepAnnotation, "true")
		}
	})
}

func renewedAt(t *testing.T, svc *Service) time.Time {
	t.Helper()
	return activityLease(t, svc).Spec.RenewTime.Time
}

func woken(t *testing.T, svc *Service) bool {
	t.Helper()
	return time.Since(renewedAt(t, svc)) < time.Minute
}

func leaseUpdates(svc *Service) int {
	updates := 0
	for _, action := range svc.kube.clientset.(*k8sfake.Clientset).Actions() {
		if action.Matches("update", "leases") {
			updates++
		}
	}
	return updates
}

func failNextLeaseUpdate(svc *Service) {
	failed := false
	svc.kube.clientset.(*k8sfake.Clientset).PrependReactor("update", "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
		if failed {
			return false, nil, nil
		}
		failed = true
		return true, nil, errors.New("API server unavailable")
	})
}

func wakeEndpoint(t *testing.T, svc *Service) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(readinessUserContext(t.Context()), http.MethodPost, "/", nil)
	res := httptest.NewRecorder()
	svc.WakeAgent(res, req, readinessAgentName)
	return res
}

// TestUserCallsWakeAgent renews a sleeping Agent's Lease from user mutations
// while they still get 409, and leaves it alone for reads and streams.
func TestUserCallsWakeAgent(t *testing.T) {
	opencode := opencodePrefix + "/" + readinessAgentName + "/api"
	calls := map[string]activityCall{
		"OpenCode mutation": {method: http.MethodPost, path: opencode + "/pty", wake: true},
		"terminal connect":  {method: http.MethodGet, path: opencode + "/pty/pty_1/connect", wake: true},
		"OpenCode read":     {method: http.MethodGet, path: opencode + "/config"},
		"filesystem write":  {method: http.MethodPut, path: "/fs/file", wake: true},
		"filesystem read":   {method: http.MethodGet, path: "/fs/file"},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			upstream := newReadinessUpstream(t)
			svc, _, _ := readinessService(t, upstream, hibernatingAgent(agentzv1alpha1.ReasonAsleep))
			res := callAgent(svc, call.method, call.path)
			if res.Code != http.StatusConflict {
				t.Fatalf("status = %d, want %d: %s", res.Code, http.StatusConflict, res.Body)
			}
			if woken(t, svc) != call.wake {
				t.Fatalf("renewed the Lease = %t, want %t", !call.wake, call.wake)
			}
			if upstream.hits.Load() != 0 {
				t.Fatal("gateway dialed a sleeping Agent")
			}
		})
	}
}

// TestWakeAgentEndpoint wakes an Agent for whoever may use it.
func TestWakeAgentEndpoint(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		svc, queries, _ := readinessService(t, newReadinessUpstream(t), hibernatingAgent(agentzv1alpha1.ReasonAsleep))
		status := http.StatusNoContent
		if !allowed {
			queries.permissions = nil
			status = http.StatusForbidden
		}
		if res := wakeEndpoint(t, svc); res.Code != status {
			t.Fatalf("status = %d, want %d: %s", res.Code, status, res.Body)
		}
		if woken(t, svc) != allowed {
			t.Fatalf("renewed the Lease = %t, want %t", !allowed, allowed)
		}
	}
}

// TestWakeAgentRenewalFailure reports an unavailable Agent and allows an immediate retry.
func TestWakeAgentRenewalFailure(t *testing.T) {
	svc, _, _ := readinessService(t, newReadinessUpstream(t), hibernatingAgent(agentzv1alpha1.ReasonAsleep))
	failNextLeaseUpdate(svc)
	res := wakeEndpoint(t, svc)
	unreachable := strings.Contains(res.Body.String(), apiutil.AgentUnreachableCode)
	if res.Code != http.StatusBadGateway || !unreachable {
		t.Fatalf("failed wake: %d %s", res.Code, res.Body)
	}
	if res := wakeEndpoint(t, svc); res.Code != http.StatusNoContent || !woken(t, svc) {
		t.Fatalf("retry: %d %s", res.Code, res.Body)
	}
}

// TestTryAgainAfterFailedWake records a request to retry the failed wake the
// API server reports, even before the informer has seen it, and records it
// once however often it is repeated.
func TestTryAgainAfterFailedWake(t *testing.T) {
	svc, _, _ := readinessService(t, newReadinessUpstream(t), hibernatingAgent(agentzv1alpha1.ReasonWaking))
	wake := func() {
		t.Helper()
		if res := wakeEndpoint(t, svc); res.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want %d: %s", res.Code, http.StatusNoContent, res.Body)
		}
	}
	retry := func() string {
		t.Helper()
		return activityLease(t, svc).Annotations[agentzv1alpha1.AgentWakeRetryAnnotation]
	}

	wake()
	if retry() != "" {
		t.Fatal("a wake request on a waking Agent asked to retry")
	}

	agt := &agentzv1alpha1.Agent{}
	key := types.NamespacedName{Namespace: testWorkspaceNS, Name: readinessAgentName}
	if err := svc.kube.client.Get(t.Context(), key, agt); err != nil {
		t.Fatal(err)
	}
	agt.Status.SetCondition(metav1.Condition{
		Type:   agentzv1alpha1.ConditionTypeDegraded.String(),
		Status: metav1.ConditionTrue,
		Reason: agentzv1alpha1.ReasonWakeFailed,
	})
	if err := svc.kube.client.Update(t.Context(), agt); err != nil {
		t.Fatal(err)
	}
	renew(t, svc, time.Now().Add(-time.Hour))
	before := leaseUpdates(svc)
	wake()
	wake()
	if got, want := retry(), agt.Status.FailedWake(); got != want {
		t.Fatalf("retry = %q, want %q", got, want)
	}
	if !woken(t, svc) {
		t.Fatal("trying again did not renew the Lease")
	}
	if updates := leaseUpdates(svc) - before; updates != 1 {
		t.Fatalf("Lease updates = %d, want 1 for a repeated Try again", updates)
	}
}

// TestWakeRenewsOnceAMinuteAndOnlyForward bounds Lease writes for busy users.
func TestWakeRenewsOnceAMinuteAndOnlyForward(t *testing.T) {
	svc, _, _ := readinessService(t, newReadinessUpstream(t), hibernatingAgent(agentzv1alpha1.ReasonAsleep))
	wakeAgent := func() {
		t.Helper()
		if err := svc.wakeAgent(t.Context(), testWorkspaceNS, readinessAgentName); err != nil {
			t.Fatal(err)
		}
	}

	wakeAgent()
	wakeAgent()
	if leaseUpdates(svc) != 1 {
		t.Fatalf("Lease updates = %d, want 1 within a minute", leaseUpdates(svc))
	}

	svc.agents.activity = agentexec.Activity{}
	wakeAgent()
	if leaseUpdates(svc) != 2 {
		t.Fatalf("Lease updates = %d, want 2 after restart", leaseUpdates(svc))
	}

	ahead := time.Now().Add(time.Hour)
	renew(t, svc, ahead)
	svc.agents.activity = agentexec.Activity{}
	wakeAgent()
	if !renewedAt(t, svc).Equal(ahead) {
		t.Fatal("moved the Lease backward")
	}
}

// TestStoppingAgentGetsNoWork refuses work the gateway admits after the Agent
// controller decided to stop the Agent, though the gateway still sees it
// ready. A failed renewal is not remembered, so the next call renews.
func TestStoppingAgentGetsNoWork(t *testing.T) {
	upstream := newReadinessUpstream(t)
	svc, _, _ := readinessService(t, upstream, readinessAgent(agentzv1alpha1.ConditionTypeReady))
	call := func() *httptest.ResponseRecorder {
		return callAgent(svc, http.MethodPost, opencodePrefix+"/"+readinessAgentName+"/api/pty")
	}
	markAsleep(t, svc, true)
	failNextLeaseUpdate(svc)

	res := call()
	if res.Code != http.StatusBadGateway || !strings.Contains(res.Body.String(), apiutil.AgentUnreachableCode) {
		t.Fatalf("failed renewal returned %d: %s", res.Code, res.Body)
	}
	for range 2 {
		res := call()
		if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), apiutil.AgentNotReadyCode) {
			t.Fatalf("status = %d, want %d %s: %s", res.Code, http.StatusConflict, apiutil.AgentNotReadyCode, res.Body)
		}
	}
	if upstream.hits.Load() != 0 {
		t.Fatal("gateway sent work to an Agent that is stopping")
	}
	if !woken(t, svc) {
		t.Fatal("the refused call did not wake the Agent")
	}

	markAsleep(t, svc, false)
	call()
	if upstream.hits.Load() == 0 {
		t.Fatal("gateway kept refusing work once the Agent was back")
	}
}

func clientFrame(opcode byte, payload []byte) []byte {
	frame := []byte{0x80 | opcode, 0x80 | byte(len(payload))}
	if len(payload) >= 126 {
		frame = []byte{0x80 | opcode, 0x80 | 126, byte(len(payload) >> 8), byte(len(payload))}
	}
	frame = append(frame, 1, 2, 3, 4)
	return append(frame, payload...)
}

// TestTerminalInputWakesAgent counts typed input, not the browser's pongs, and
// holds input back from an Agent that cannot be woken.
func TestTerminalInputWakesAgent(t *testing.T) {
	frames := [][]byte{
		clientFrame(0x1, []byte("ls\n")),
		clientFrame(0xA, nil),
		clientFrame(0x2, bytes.Repeat([]byte{0x81}, 300)),
		clientFrame(0x9, []byte("ping")),
	}
	stream := bytes.Join(frames, nil)
	whole := func(r io.Reader) io.Reader { return r }
	for _, reader := range []func(io.Reader) io.Reader{whole, iotest.OneByteReader} {
		wakes := 0
		wake := func() error {
			wakes++
			return nil
		}
		input := &native.TerminalInput{Reader: reader(bytes.NewReader(stream)), Wake: wake}
		forwarded, err := io.ReadAll(input)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(forwarded, stream) || wakes != 2 {
			t.Fatalf("forwarded %d of %d bytes with %d wakes, want all with 2", len(forwarded), len(stream), wakes)
		}
	}

	wakeErr := errors.New("Agent is unavailable")
	input := &native.TerminalInput{Reader: bytes.NewReader(frames[0]), Wake: func() error { return wakeErr }}
	forwarded, err := io.ReadAll(input)
	if len(forwarded) != 0 || !errors.Is(err, wakeErr) {
		t.Fatalf("read = %q, %v, want no input and %v", forwarded, err, wakeErr)
	}
}

// TestAgentActivity reports queued prompts, turns the Agent says are running
// and browsers in use, and fails rather than guessing when the Agent cannot
// answer.
func TestAgentActivity(t *testing.T) {
	ready := readinessAgent(agentzv1alpha1.ConditionTypeReady)
	busy := `{"ses_test":{"type":"running"}}`
	cases := map[string]activityCase{
		"queued prompt": {
			agent:    hibernatingAgent(agentzv1alpha1.ReasonAsleep),
			activity: gatewaydb.GatewayAgentActivityRow{PendingInputs: true},
			status:   http.StatusOK,
			inFlight: true,
		},
		"busy turn": {
			agent:    ready,
			active:   busy,
			status:   http.StatusOK,
			inFlight: true,
			dialed:   true,
		},
		"idle turn": {
			agent:  ready,
			active: "{}",
			status: http.StatusOK,
			dialed: true,
		},
		"busy checkout": {
			agent:         ready,
			workspaceType: agentzv1alpha1.WorkspaceTypeCoding,
			activity:      gatewaydb.GatewayAgentActivityRow{BusyCheckouts: []string{"repo"}},
			active:        busy,
			status:        http.StatusOK,
			inFlight:      true,
			dialed:        true,
		},
		"idle coding Agent": {
			agent:         ready,
			workspaceType: agentzv1alpha1.WorkspaceTypeCoding,
			status:        http.StatusOK,
		},
		"browser in use": {
			agent:    ready,
			browser:  `{"in_flight":true}`,
			status:   http.StatusOK,
			inFlight: true,
			dialed:   true,
		},
		"idle browser": {
			agent:   ready,
			browser: `{"in_flight":false}`,
			status:  http.StatusOK,
			dialed:  true,
		},
		"browser that cannot answer": {
			agent:   ready,
			browser: "ok",
			status:  http.StatusInternalServerError,
			dialed:  true,
		},
		"browser of an idle coding Agent": {
			agent:         ready,
			workspaceType: agentzv1alpha1.WorkspaceTypeCoding,
			browser:       `{"in_flight":true}`,
			status:        http.StatusOK,
			inFlight:      true,
			dialed:        true,
		},
		"browser of a sleeping coding Agent": {
			agent:         hibernatingAgent(agentzv1alpha1.ReasonAsleep),
			workspaceType: agentzv1alpha1.WorkspaceTypeCoding,
			browser:       `{"in_flight":true}`,
			status:        http.StatusConflict,
		},
		"Agent that cannot answer": {
			agent:  readinessAgent(agentzv1alpha1.ConditionTypeProgressing),
			status: http.StatusConflict,
		},
		"user": {
			agent:  ready,
			actor:  requestActorUser,
			status: http.StatusForbidden,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			upstream := newReadinessUpstream(t)
			if tc.active != "" {
				upstream.setActive(tc.active)
			}
			agent := tc.agent.DeepCopy()
			agent.Spec.Browser.Enabled = tc.browser != ""
			svc, queries, _ := readinessService(t, upstream, agent)
			svc.db.queries = &activityQueries{readinessQueries: queries, activity: tc.activity}
			svc.cfg.BrowserTargetOverride = strings.TrimPrefix(upstream.URL, "http://")
			upstream.setBrowser(tc.browser)
			if agent.Spec.Browser.Enabled {
				owner := metav1.NewControllerRef(agent, agentzv1alpha1.SchemeGroupVersion.WithKind("Agent"))
				secret := &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{
						Name:            readinessAgentName + agentzv1alpha1.BrowserSecretSuffix,
						Namespace:       testWorkspaceNS,
						OwnerReferences: []metav1.OwnerReference{*owner},
					},
					Data: map[string][]byte{
						agentzv1alpha1.BrowserGatewayTokenKey: []byte("browser-token"),
					},
				}
				if err := svc.kube.client.Create(t.Context(), secret); err != nil {
					t.Fatal(err)
				}
			}
			req := systemRequest(httptest.NewRequest(http.MethodGet, "/", nil), tc.workspaceType)
			if tc.actor != "" {
				auth, _ := requestAuthState(req.Context())
				auth.actorType = tc.actor
				req = req.WithContext(context.WithValue(req.Context(), authContextKey{}, auth))
			}
			res := httptest.NewRecorder()
			svc.GetAgentActivity(res, req, readinessAgentName)
			if res.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", res.Code, tc.status, res.Body)
			}
			if (upstream.hits.Load() != 0) != tc.dialed {
				t.Fatalf("dialed the Agent = %t, want %t", !tc.dialed, tc.dialed)
			}
			if woken(t, svc) {
				t.Fatal("checking activity woke the Agent")
			}
			if tc.status != http.StatusOK {
				return
			}
			var body gatewayapi.AgentActivity
			if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body.InFlight != tc.inFlight {
				t.Fatalf("in flight = %t, want %t", body.InFlight, tc.inFlight)
			}
		})
	}
}

type chatWorkspaceReads struct {
	gatewaydb.Querier
	reads int
}

func (q *chatWorkspaceReads) GatewayGetWorkspace(ctx context.Context, arg gatewaydb.GatewayGetWorkspaceParams) (gatewaydb.Workspace, error) {
	q.reads++
	return q.Querier.GatewayGetWorkspace(ctx, arg)
}

// TestQueuedPromptWaitsForAgent queues a prompt without reaching the Agent,
// wakes it, keeps the prompt until the Agent is ready, then delivers it and
// marks the turn busy for GetAgentActivity. The queue worker retries a wake
// that admission lost.
func TestQueuedPromptWaitsForAgent(t *testing.T) {
	cases := map[string]queuedPromptCase{
		"sleeping": {
			agent: hibernatingAgent(agentzv1alpha1.ReasonAsleep),
		},
		"sleeping in a Coding workspace": {
			agent:     hibernatingAgent(agentzv1alpha1.ReasonAsleep),
			workspace: gatewaydb.WorkspaceTypeCoding,
		},
		"restarting": {
			agent: readinessAgent(agentzv1alpha1.ConditionTypeProgressing),
		},
		"stopping": {
			agent:    readinessAgent(agentzv1alpha1.ConditionTypeReady),
			stopping: true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			upstream := newReadinessUpstream(t)
			svc, queries, agents := readinessService(t, upstream, tc.agent)
			if tc.workspace != "" {
				queries.workspace.Type = tc.workspace
			}
			markAsleep(t, svc, tc.stopping)
			ctx := readinessUserContext(t.Context())

			body, err := json.Marshal(gatewayapi.ChatInputRequest{
				Id:       uuid.New(),
				Delivery: gatewayapi.ChatInputRequestDelivery(gatewayapi.ChatInputDeliverySteer),
				Content:  gatewayapi.ChatInputContent{Text: "hello"},
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", bytes.NewReader(body))
			res := httptest.NewRecorder()
			workspaces := &chatWorkspaceReads{Querier: svc.db.queries}
			svc.db.queries = workspaces
			svc.SubmitChatInput(res, req, readinessAgentName, readinessSessionID)
			svc.db.queries = workspaces.Querier
			if workspaces.reads != 1 {
				t.Errorf("submission read the workspace %d times, want once", workspaces.reads)
			}
			if res.Code != http.StatusAccepted {
				t.Fatalf("submit status = %d, want %d: %s", res.Code, http.StatusAccepted, res.Body)
			}
			if upstream.hits.Load() != 0 || !woken(t, svc) {
				t.Fatal("admission reached the Agent or did not wake it")
			}

			svc.agents.activity = agentexec.Activity{}
			renew(t, svc, time.Now().Add(-time.Hour))
			if err := svc.deliverChatInput(ctx, queries.input); !agentNotReady(err) {
				t.Fatalf("deliverChatInput() error = %v, want agent not ready", err)
			}
			if upstream.prompt.Load() != nil || queries.input.State != string(gatewayapi.ChatInputStateQueued) {
				t.Fatalf("input %s reached an Agent that is not ready", queries.input.State)
			}
			if !woken(t, svc) {
				t.Fatal("the queue worker did not wake the Agent for a waiting prompt")
			}

			replacement := readinessAgent(agentzv1alpha1.ConditionTypeReady)
			replacement.UID = "replacement"
			if err := agents.Update(replacement); err != nil {
				t.Fatal(err)
			}
			markAsleep(t, svc, false)
			err = svc.deliverChatInput(ctx, queries.input)
			if !errors.Is(err, agentexec.ErrConflict) {
				t.Fatalf("delivery to a replacement Agent: %v", err)
			}
			queued := queries.input.State == string(gatewayapi.ChatInputStateQueued)
			if upstream.prompt.Load() != nil || !queued {
				t.Fatal("the replacement Agent received the original Agent's input")
			}
			if err := agents.Update(readinessAgent(agentzv1alpha1.ConditionTypeReady)); err != nil {
				t.Fatal(err)
			}
			stale := queries.input
			stale.ID = uuid.New()
			if err := svc.deliverChatInput(ctx, stale); err != nil {
				t.Fatal(err)
			}
			if upstream.prompt.Load() != nil {
				t.Fatal("a different queue head with the same revision was dispatched")
			}
			if err := svc.deliverChatInput(ctx, queries.input); err != nil {
				t.Fatalf("deliverChatInput() error = %v", err)
			}
			prompt := upstream.prompt.Load()
			if prompt == nil || !strings.Contains(*prompt, "hello") {
				t.Fatal("the Agent did not receive the queued text")
			}
			if !queries.busy {
				t.Fatal("delivery did not mark the turn busy, so the Agent could sleep mid-turn")
			}
		})
	}
}

func TestPendingPromptAfterRevocation(t *testing.T) {
	upstream := newReadinessUpstream(t)
	svc, queries, _ := readinessService(t, upstream, readinessAgent(agentzv1alpha1.ConditionTypeReady))
	queries.permissions = nil
	ctx := readinessUserContext(t.Context())
	pending := gatewaydb.ChatInput{
		ID:             uuid.New(),
		WorkspaceID:    testWorkspaceID,
		OrganizationID: testOrganizationID,
		AuthorID:       testUserID,
		AgentName:      readinessAgentName,
		SessionID:      readinessSessionID,
		Revision:       1,
		State:          "queued",
		Origin:         gatewaydb.ChatInputOriginUser,
		Delivery:       "queue",
	}
	queries.input = pending
	const draft = `{"text":"keep this edit"}`
	queries.input.Content = []byte(draft)
	queries.input.Revision++
	if err := svc.deliverChatInput(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if queries.input.State != "queued" || queries.input.Revision != 2 {
		t.Fatal("stale poll overwrote an edit")
	}
	pending.Revision = 2
	if err := svc.deliverChatInput(ctx, pending); err != nil {
		t.Fatal(err)
	}
	unexpected := queries.input.State != "failed" || queries.input.Error != authorLostAccess ||
		string(queries.input.Content) != draft || upstream.hits.Load() != 0
	if unexpected {
		t.Fatal("revoked author must retain the draft without delivery")
	}

	queries.input.State = "sending"
	queries.input.MessageID = "msg_inflight"
	queries.input.Error = ""
	if err := svc.deliverChatInput(ctx, queries.input); err != nil {
		t.Fatal(err)
	}
	failed := queries.input
	if err := svc.deliverChatInput(ctx, failed); err != nil {
		t.Fatal(err)
	}
	kept := failed.Error == authorLostAccess && queries.input.Revision == failed.Revision
	if failed.State != "failed" || failed.MessageID == "" || !kept {
		t.Fatal("polling a revoked in-flight prompt must leave the failure and its revision intact")
	}
}

type failedAgentTransport struct{ err error }

func (transport failedAgentTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, transport.err
}

// TestOnlyUndeliveredAgentRequestsAreSafeToRetry reports a failed dial as an
// unreachable Agent and a failure after sending as a proxy error.
func TestOnlyUndeliveredAgentRequestsAreSafeToRetry(t *testing.T) {
	upstream := &readinessUpstream{Server: &httptest.Server{URL: "http://agent.test"}}
	svc, _, _ := readinessService(t, upstream, readinessAgent(agentzv1alpha1.ConditionTypeReady))
	codes := map[string]string{"dial": apiutil.AgentUnreachableCode, "read": "proxy_error"}
	for op, code := range codes {
		err := &net.OpError{Op: op, Err: errors.New("connection failed")}
		svc.agents.http = &http.Client{Transport: failedAgentTransport{err: err}}
		res := callAgent(svc, http.MethodPost, opencodePrefix+"/"+readinessAgentName+"/api/pty")
		if res.Code != http.StatusBadGateway || !strings.Contains(res.Body.String(), code) {
			t.Errorf("%s returned %d %s, want 502 %s", op, res.Code, res.Body, code)
		}
	}
}

// statusQueries mirrors one turn and records what the mirror syncs it to.
type statusQueries struct {
	*readinessQueries
}

func (q *statusQueries) GatewayUnconfirmedRunningAgents(context.Context, pgtype.Timestamptz) ([]gatewaydb.GatewayUnconfirmedRunningAgentsRow, error) {
	if !q.busy {
		return nil, nil
	}
	return []gatewaydb.GatewayUnconfirmedRunningAgentsRow{{
		WorkspaceID: testWorkspaceID,
		AgentName:   readinessAgentName,
		Namespace:   testWorkspaceNS,
	}}, nil
}

func (q *statusQueries) GatewaySyncAgentChatSessionStatuses(_ context.Context, arg gatewaydb.GatewaySyncAgentChatSessionStatusesParams) error {
	q.busy = slices.Contains(arg.BusySessionIds, readinessSessionID)
	return nil
}

type unwatchedTurnCase struct {
	agent  *agentzv1alpha1.Agent
	active string
	busy   bool
	dialed bool
}

// TestUnwatchedTurnSettles settles a turn the mirror shows running without a
// reader: from the Agent while it is awake, and idle once it sleeps.
func TestUnwatchedTurnSettles(t *testing.T) {
	cases := map[string]unwatchedTurnCase{
		"running turn": {
			agent:  readinessAgent(agentzv1alpha1.ConditionTypeReady),
			active: `{"ses_test":{"type":"running"}}`,
			busy:   true,
			dialed: true,
		},
		"finished turn": {
			agent:  readinessAgent(agentzv1alpha1.ConditionTypeReady),
			active: "{}",
			dialed: true,
		},
		"sleeping Agent": {
			agent: hibernatingAgent(agentzv1alpha1.ReasonAsleep),
		},
		"waking Agent": {
			agent: hibernatingAgent(agentzv1alpha1.ReasonWaking),
			busy:  true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			upstream := newReadinessUpstream(t)
			if tc.active != "" {
				upstream.setActive(tc.active)
			}
			svc, readiness, _ := readinessService(t, upstream, tc.agent)
			readiness.busy = true
			svc.db.queries = &statusQueries{readinessQueries: readiness}
			ctx := context.WithValue(t.Context(), gatewayLockKey{}, gatewaydb.New(readinessLocks{}))
			var checks chatStatusChecks
			if err := svc.confirmChatStatuses(ctx, &checks); err != nil {
				t.Fatalf("confirmChatStatuses() error = %v", err)
			}
			checks.wg.Wait()
			if readiness.busy != tc.busy {
				t.Fatalf("busy = %t, want %t", readiness.busy, tc.busy)
			}
			if (upstream.hits.Load() != 0) != tc.dialed {
				t.Fatalf("dialed the Agent = %t, want %t", !tc.dialed, tc.dialed)
			}
		})
	}
}

type stalledStatusQueries struct {
	gatewaydb.Querier
	agents  []gatewaydb.GatewayUnconfirmedRunningAgentsRow
	started chan string
}

func (q *stalledStatusQueries) GatewayUnconfirmedRunningAgents(context.Context, pgtype.Timestamptz) ([]gatewaydb.GatewayUnconfirmedRunningAgentsRow, error) {
	return q.agents, nil
}

func (q *stalledStatusQueries) GatewayGetChatSession(ctx context.Context, arg gatewaydb.GatewayGetChatSessionParams) (gatewaydb.ChatSession, error) {
	q.started <- arg.WorkspaceID
	if arg.WorkspaceID == "slow" {
		<-ctx.Done()
	}
	return gatewaydb.ChatSession{}, errAgentNotFound
}

type sweepTarget struct {
	ws     string
	agents int
}

func TestStatusSweepIsolatesInstallations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		q := &stalledStatusQueries{started: make(chan string, 20)}
		targets := []sweepTarget{{"slow", 8}, {"healthy", 1}}
		for _, target := range targets {
			id := pgtype.UUID{Bytes: uuid.New(), Valid: true}
			for i := range target.agents {
				q.agents = append(q.agents, gatewaydb.GatewayUnconfirmedRunningAgentsRow{
					WorkspaceID:    target.ws,
					InstallationID: id,
					AgentName:      string(rune('a' + i)),
					Sessions:       []string{"session"},
				})
			}
		}
		s := &Service{db: database{queries: q}}
		go s.runChatStatuses(ctx)
		synctest.Wait()
		counts := map[string]int{}
		for sweep := 1; sweep <= 2; sweep++ {
			time.Sleep(runningConfirmAfter)
			synctest.Wait()
			for len(q.started) > 0 {
				counts[<-q.started]++
			}
			if counts["healthy"] != sweep || counts["slow"] != 1+(sweep-1)*6 {
				t.Fatalf("sweep %d started %v", sweep, counts)
			}
		}
	})
}

// externalCall sends a request through the OpenCode proxy as an OpenCode API key.
func externalCall(ctx context.Context, svc *Service, path string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.HandleFunc(opencodePrefix+"/{agentName}/*", svc.handleOpenCodeProxy)
	ctx = readinessUserContext(ctx)
	auth, _ := requestAuthState(ctx)
	auth.actorType = requestActorAPIKey
	auth.authority = svc.streams.authority.Load()
	ctx = context.WithValue(ctx, authContextKey{}, auth)
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, opencodePrefix+"/"+readinessAgentName+path, nil)
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)
	return res
}

// TestExternalClientWakesAgent holds an OpenCode client's read of a sleeping
// Agent until the Agent has woken for it. The client's event stream alone
// leaves the Agent asleep.
func TestExternalClientWakesAgent(t *testing.T) {
	upstream := newReadinessUpstream(t)
	svc, _, agents := readinessService(t, upstream, hibernatingAgent(agentzv1alpha1.ReasonAsleep))
	markAsleep(t, svc, true)

	listen, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if res := externalCall(listen, svc, "/api/event"); res.Code != http.StatusConflict {
		t.Fatalf("event stream status = %d, want %d: %s", res.Code, http.StatusConflict, res.Body)
	}
	if woken(t, svc) {
		t.Fatal("an event stream woke the Agent")
	}

	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- externalCall(t.Context(), svc, "/api/info") }()
	for !woken(t, svc) {
		select {
		case res := <-done:
			t.Fatalf("read returned %d before the Agent woke: %s", res.Code, res.Body)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if upstream.hits.Load() != 0 {
		t.Fatal("the read reached the Agent before it was ready")
	}
	markAsleep(t, svc, false)
	ready := readinessAgent(agentzv1alpha1.ConditionTypeReady)
	if err := agents.Update(ready); err != nil {
		t.Fatal(err)
	}
	svc.kube.resolver.agents.publish(ready, false)
	if res := <-done; res.Code != http.StatusOK || upstream.hits.Load() == 0 {
		t.Fatalf("read status = %d after the Agent woke, want it served: %s", res.Code, res.Body)
	}
}
