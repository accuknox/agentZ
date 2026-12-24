package launcher

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cenkalti/backoff/v7"
	"github.com/gofrs/flock"
	"github.com/shirou/gopsutil/v4/process"
)

// appLifetime identifies a running app, so the relay can still find it if the
// launcher that started it is killed.
type appLifetime struct {
	PID     int32 `json:"pid"`
	Started int64 `json:"started"`
}

// ensureRelay starts this profile's relay unless one is already serving. When
// several launchers race, the port admits one relay and all of them accept it.
func (p *profile) ensureRelay(ctx context.Context) error {
	startCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	_, err := p.relayPID(startCtx)
	if err == nil {
		return nil
	}
	if !errors.Is(err, errRelayUnavailable) {
		return err
	}
	if err := startCtx.Err(); err != nil {
		return err
	}

	executable, err := os.Executable()
	if err != nil {
		return err
	}
	logPath := filepath.Join(p.dir, "relay.log")
	log, err := os.OpenFile(logPath, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	info, err := log.Stat()
	if err != nil {
		return err
	}

	child := exec.Command(executable, "--config", p.configPath, "--profile", p.name, "relay", "serve")
	child.Stdout, child.Stderr = log, log
	if err := startRelay(child); err != nil {
		return err
	}

	// The relay outlives this call by design. Reap it whenever it exits.
	var childErr error
	exited := make(chan struct{})
	go func() {
		childErr = child.Wait()
		close(exited)
	}()

	probe := func() (string, error) {
		// Look for an exit before probing. A child that lost the race to
		// another launcher's relay has exited, yet the winner still answers.
		finished := false
		select {
		case <-exited:
			finished = true
		default:
		}

		pid, err := p.relayPID(startCtx)
		if err == nil {
			return pid, nil
		}
		if !errors.Is(err, errRelayUnavailable) {
			return "", backoff.Permanent(err)
		}
		if !finished {
			return "", err
		}

		exitErr := childErr
		if exitErr == nil {
			exitErr = errors.New("relay exited before becoming ready")
		}
		output, readErr := io.ReadAll(io.NewSectionReader(log, info.Size(), 4<<10))
		err = fmt.Errorf("%w\n%s", errors.Join(exitErr, readErr), strings.TrimSpace(string(output)))
		return "", backoff.Permanent(err)
	}
	interval := backoff.NewConstantBackOff(100 * time.Millisecond)
	pid, err := backoff.Retry(startCtx, probe, backoff.WithBackOff(interval))

	// Stop a child that failed or lost the race. A canceled launcher leaves it
	// alone: releasing the ownership lock lets a relay that is already serving
	// drain its requests before shutting itself down.
	serving := err == nil && pid == strconv.Itoa(child.Process.Pid)
	if !serving && ctx.Err() == nil {
		child.Process.Kill()
		<-exited
	}
	if err != nil {
		return fmt.Errorf("start relay at %s: %w\nRelay log: %s", p.address, err, logPath)
	}
	return nil
}

// relayPID returns the process ID of the relay serving this profile.
func (p *profile) relayPID(ctx context.Context) (string, error) {
	response, err := p.controlRelay(ctx, "status")
	if err != nil {
		return "", err
	}
	response.Body.Close()

	if response.Header.Get("X-AgentZ-Relay-Lifetime") != "app" {
		return "", fmt.Errorf("stop the old persistent relay with agentz relay stop --profile %q, then launch again", p.name)
	}
	return response.Header.Get("X-AgentZ-Relay-Pid"), nil
}

// superviseRelay restarts the shared relay when something outside its lifetime
// check kills it, such as systemd stopping the scope of the launcher that
// started it while other sessions still depend on it.
func (p *profile) superviseRelay(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		err := p.ensureRelay(ctx)
		if err != nil && !failing && ctx.Err() == nil {
			slog.WarnContext(ctx, "restart AgentZ relay", slog.Any("error", err))
		}
		failing = err != nil
	}
}

// runAgent runs child to completion and keeps the relay serving it meanwhile.
func (p *profile) runAgent(ctx context.Context, child *exec.Cmd) error {
	directory := filepath.Join(p.dir, "apps")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}

	// Publish ownership before starting the app. Its inherited marker covers
	// launcher death between Start and recording the native process identity.
	marker := filepath.Join(directory, rand.Text()+".app")
	if err := writeProfileFile(marker, []byte(`{}`)); err != nil {
		return err
	}
	defer os.Remove(marker)
	child.Env = append(child.Environ(), "AGENTZ_APP_LIFETIME="+marker)
	if err := child.Start(); err != nil {
		return err
	}

	superviseCtx, cancel := context.WithCancel(ctx)
	var supervisor sync.WaitGroup
	supervisor.Go(func() { p.superviseRelay(superviseCtx) })
	defer func() {
		cancel()
		supervisor.Wait()
	}()

	if err := recordApp(ctx, marker, child.Process.Pid); err != nil {
		child.Process.Kill()
		child.Wait()
		return fmt.Errorf("record app lifetime: %w", err)
	}
	return child.Wait()
}

// recordApp stores the identity of a started app in its marker. An app that
// has already exited needs no identity.
func recordApp(ctx context.Context, marker string, pid int) error {
	app, err := process.NewProcessWithContext(ctx, int32(pid))
	if errors.Is(err, process.ErrorProcessNotRunning) || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	started, err := app.CreateTimeWithContext(ctx)
	if err != nil {
		return err
	}
	data, err := json.Marshal(appLifetime{PID: app.Pid, Started: started})
	if err != nil {
		return err
	}
	return writeProfileFile(marker, data)
}

// awaitIdle returns when ctx ends, or when no launcher or app needs the relay.
// In the latter case it leaves owners locked, so that a new launcher waits for
// this relay to finish shutting down.
func (p *profile) awaitIdle(ctx context.Context, owners *flock.Flock) {
	// Desktop apps can replace their own process, leaving a gap between them.
	var grace time.Duration
	if strings.HasSuffix(p.Provider, "-desktop") {
		grace = 5 * time.Second
	}

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	var idleSince time.Time
	for ctx.Err() == nil {
		locked, err := owners.TryLock()
		if err != nil {
			slog.ErrorContext(ctx, "check relay ownership", slog.Any("error", err))
			return
		}

		busy := true
		if locked {
			busy, err = p.appsRunning(ctx)
			if err != nil {
				slog.ErrorContext(ctx, "check app lifetime", slog.Any("error", err))
				busy = true
			}
		}

		switch {
		case busy:
			idleSince = time.Time{}
		case idleSince.IsZero():
			idleSince = time.Now()
		}
		if !busy && time.Since(idleSince) >= grace {
			return
		}

		if err := owners.Unlock(); err != nil {
			slog.ErrorContext(ctx, "release relay ownership", slog.Any("error", err))
			return
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

// appsRunning removes the markers of exited apps until it finds a running one.
func (p *profile) appsRunning(ctx context.Context) (bool, error) {
	directory := filepath.Join(p.dir, "apps")
	entries, err := os.ReadDir(directory)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}

	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".app") {
			continue
		}
		marker := filepath.Join(directory, entry.Name())
		data, err := os.ReadFile(marker)
		if err != nil {
			return false, err
		}
		var app appLifetime
		if err := json.Unmarshal(data, &app); err != nil {
			return false, fmt.Errorf("read app lifetime: %w", err)
		}

		running, err := app.running(ctx, marker)
		if err != nil || running {
			return running, err
		}
		if err := os.Remove(marker); err != nil {
			return false, err
		}
	}
	return p.desktopRunning(ctx)
}

func (lifetime appLifetime) running(ctx context.Context, marker string) (bool, error) {
	// The launcher died before recording the app. Look for the marker that the
	// app inherited instead.
	if lifetime.PID == 0 {
		processes, err := process.ProcessesWithContext(ctx)
		if err != nil {
			return false, err
		}
		for _, app := range processes {
			env, err := app.EnvironWithContext(ctx)
			if err == nil && slices.Contains(env, "AGENTZ_APP_LIFETIME="+marker) {
				return true, nil
			}
		}
		return false, nil
	}

	app, err := process.NewProcessWithContext(ctx, lifetime.PID)
	if errors.Is(err, process.ErrorProcessNotRunning) || errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// A different start time means the process ID was reused.
	created, err := app.CreateTimeWithContext(ctx)
	if err != nil || created != lifetime.Started {
		return false, err
	}

	// Process existence excludes exited processes on Windows, which has no
	// zombie status to check.
	if runtime.GOOS == "windows" {
		return true, nil
	}
	status, err := app.StatusWithContext(ctx)
	return !slices.Contains(status, process.Zombie), err
}
