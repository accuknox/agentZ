package observer

import observerdb "github.com/accuknox/agentz/internal/observer/db"

const (
	actionAllowed = "Allowed"
	actionBlocked = "Blocked"
)

const (
	sourceKubeArmorLog   = "kubearmor-log"
	sourceKubeArmorAlert = "kubearmor-alert"
	sourceHubble         = "hubble"
)

type event struct {
	process   *observerdb.InsertProcessEventsParams
	file      *observerdb.InsertFileEventsParams
	network   *observerdb.InsertNetworkEventsParams
	trace     *traceSpanEvent
	app       *observerdb.InsertAppOperationParams
	guardrail *guardrailEvent
}

type traceSpanEvent struct {
	agentUID    string
	mcpGateway  bool
	span        observerdb.InsertTraceSpanParams
	payload     observerdb.InsertTraceSpanPayloadParams
	mcpToolCall *observerdb.InsertMCPToolInvocationParams
}

type batch struct {
	processes  []observerdb.InsertProcessEventsParams
	files      []observerdb.InsertFileEventsParams
	networks   []observerdb.InsertNetworkEventsParams
	traces     []traceSpanEvent
	apps       []observerdb.InsertAppOperationParams
	guardrails []guardrailEvent
}

func (b *batch) add(ev event) {
	if ev.process != nil {
		b.processes = append(b.processes, *ev.process)
	}
	if ev.file != nil {
		b.files = append(b.files, *ev.file)
	}
	if ev.network != nil {
		b.networks = append(b.networks, *ev.network)
	}
	if ev.trace != nil {
		b.traces = append(b.traces, *ev.trace)
	}
	if ev.app != nil {
		b.apps = append(b.apps, *ev.app)
	}
	if ev.guardrail != nil {
		b.guardrails = append(b.guardrails, *ev.guardrail)
	}
}

func (b *batch) count() int {
	return len(b.processes) + len(b.files) + len(b.networks) + len(b.traces) + len(b.apps) + len(b.guardrails)
}

// split partitions slice headers without copying captured payloads.
func (b batch) split(n int) (batch, batch) {
	var left batch
	left.processes, b.processes, n = cut(b.processes, n)
	left.files, b.files, n = cut(b.files, n)
	left.networks, b.networks, n = cut(b.networks, n)
	left.traces, b.traces, n = cut(b.traces, n)
	left.apps, b.apps, n = cut(b.apps, n)
	left.guardrails, b.guardrails, _ = cut(b.guardrails, n)
	return left, b
}

func cut[T any](s []T, n int) ([]T, []T, int) {
	k := min(n, len(s))
	return s[:k:k], s[k:], n - k
}

// release drops payload references in a completed partition while its siblings
// may still retain the shared backing arrays.
func (b batch) release() {
	clear(b.processes)
	clear(b.files)
	clear(b.networks)
	clear(b.traces)
	clear(b.apps)
	clear(b.guardrails)
}
