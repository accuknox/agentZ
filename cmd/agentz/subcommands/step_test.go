package subcommands

import (
	"context"
	"testing"
	"time"
)

type runStepCase struct {
	name   string
	script string
	cancel bool
	want   int
}

// TestRunStep stops a step's command once it has run for its timeout, and
// never lets a command that ran out of time succeed.
func TestRunStep(t *testing.T) {
	t.Parallel()
	tests := []runStepCase{
		{name: "finishes in time", script: "exit 3", want: 3},
		{name: "times out", script: "sleep 30", want: 124},
		{
			name:   "exits cleanly on the stop signal",
			script: `trap "exit 0" TERM; sleep 30 & wait`,
			want:   124,
		},
		{name: "ignores the stop signal", script: `trap "" TERM; sleep 30`, want: 137},
		{
			name:   "children ignore the stop signal",
			script: `(trap "" TERM; sleep 30) & wait`,
			want:   124,
		},
		{name: "canceled", script: "sleep 30", cancel: true, want: 143},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			timeout := time.Second
			if tt.cancel {
				timeout = time.Minute
				time.AfterFunc(time.Second, cancel)
			}
			start := time.Now()
			got, err := runStep(ctx, timeout, time.Second, []string{"sh", "-c", tt.script})
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("exit code = %d, want %d", got, tt.want)
			}
			if took := time.Since(start); took > 10*time.Second {
				t.Fatalf("took %s: the command outlived its stop", took)
			}
		})
	}
}
