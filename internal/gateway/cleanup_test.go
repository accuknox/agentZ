package gateway

import (
	"errors"
	"testing"
	"time"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
)

func TestWaitingForAgentCleanupPreservesLastRetry(t *testing.T) {
	now := time.Now()
	job := gatewaydb.CleanupJob{Attempts: cleanupMaxAttempts}
	wait := cleanupJobResult(job, true, nil, now)
	if wait.State != gatewaydb.CleanupStatePending || wait.Attempts != cleanupMaxAttempts-1 {
		t.Fatalf("waiting consumed the final attempt: %+v", wait)
	}
	if !wait.NextAttemptAt.Time.After(now) || wait.LastError.Valid || wait.CompletedAt.Valid {
		t.Fatalf("expected a delayed retry without an error or completion: %+v", wait)
	}

	failed := cleanupJobResult(job, false, errors.New("delete denied"), now)
	if failed.State != gatewaydb.CleanupStateFailed || failed.LastError.String != "delete denied" {
		t.Fatalf("failed cleanup must remain visible: %+v", failed)
	}
}
