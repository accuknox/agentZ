package gateway

import (
	"testing"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestBroadcastDisconnectsAWatcherThatFallsBehind(t *testing.T) {
	r := &resolver{runWatchers: map[chan workflowRunWatchEvent]struct{}{}}
	slow, cancelSlow := r.watchWorkflowRuns()
	defer cancelSlow()
	run := &agentzv1alpha1.WorkflowRun{}
	for range cap(slow) + 1 {
		r.broadcastWorkflowRunEvent(workflowRunWatchEventChanged, run)
	}
	received := 0
	for range slow {
		received++
	}
	if received != cap(slow) {
		t.Fatalf("received %d events before the channel closed, want %d", received, cap(slow))
	}
	if len(r.runWatchers) != 0 {
		t.Fatalf("%d watchers remain, want the slow one dropped", len(r.runWatchers))
	}
}
