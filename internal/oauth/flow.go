package oauth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	baoapi "github.com/openbao/openbao/api/v2"
)

// FlowLifetime is how long a person has to finish signing in.
const FlowLifetime = 15 * time.Minute

const flowField = "flow"

// Phase is how far a sign-in has come.
type Phase string

const (
	// PhaseWaiting means the person has not approved access yet.
	PhaseWaiting Phase = "waiting"
	// PhaseExchanging means the provider was asked for tokens. A flow that
	// stays here was interrupted, and its code must not be sent again.
	PhaseExchanging Phase = "exchanging"
	// PhaseUnknown means the exchange ended without a known outcome. Its code
	// must not be sent again either.
	PhaseUnknown Phase = "unknown"
	// PhaseGranted means the flow holds tokens that nothing uses yet.
	PhaseGranted Phase = "granted"
	// PhaseDone means the tokens were stored where they are used.
	PhaseDone Phase = "done"
	// PhaseFailed means the sign-in was refused or canceled.
	PhaseFailed Phase = "failed"
)

// These errors end a sign-in. The person has to start again.
var (
	ErrFlowGone    = errors.New("this sign-in expired")
	ErrFlowForeign = errors.New("this sign-in was started for something else")
	ErrFlowUsed    = errors.New("this sign-in was already used")
	ErrFlowDenied  = errors.New("the provider did not complete this sign-in")
	// ErrFlowPending means the person has not approved access yet.
	ErrFlowPending = errors.New("this sign-in is waiting for approval")
)

// Challenge is what a person needs to approve access.
type Challenge struct {
	URL string `json:"url"`
	// UserCode and Interval are set for device sign-in.
	UserCode string        `json:"userCode,omitempty"`
	Interval time.Duration `json:"interval,omitempty"`
	// State identifies the sign-in in the provider's callback.
	State string `json:"state"`
}

// Flow is one sign-in. It holds everything that must not leave the cluster.
type Flow struct {
	// Binding identifies what the sign-in is for, down to the exact resource.
	Binding   string    `json:"binding"`
	Phase     Phase     `json:"phase"`
	StartedAt time.Time `json:"startedAt,omitzero"`
	ExpiresAt time.Time `json:"expiresAt"`
	Challenge Challenge `json:"challenge,omitzero"`

	RedirectURL string `json:"redirectURL,omitempty"`
	Verifier    string `json:"verifier,omitempty"`
	DeviceID    string `json:"deviceID,omitempty"`
	Server      Server `json:"server,omitzero"`
	Client      Record `json:"client,omitzero"`

	// Grant holds the provider's tokens until Taker stores them.
	Grant json.RawMessage `json:"grant,omitempty"`
	Taker string          `json:"taker,omitempty"`
}

func (f Flow) closed(phase Phase) Flow {
	return Flow{
		Binding:   f.Binding,
		Phase:     phase,
		StartedAt: f.StartedAt,
		ExpiresAt: f.ExpiresAt,
		Taker:     f.Taker,
	}
}

// Provider signs people in to one kind of service.
type Provider interface {
	// Start sets the flow's challenge, except its state, and whatever Exchange
	// needs later.
	Start(ctx context.Context, flow *Flow) error
	// Exchange trades an authorization code for credentials.
	Exchange(ctx context.Context, flow Flow, code string) (any, error)
	// Revoke ends a grant that will not be used.
	Revoke(ctx context.Context, grant json.RawMessage) error
}

// DeviceProvider asks the service whether a device sign-in was approved.
type DeviceProvider interface {
	Provider
	// Poll returns the code to exchange, or ErrFlowPending.
	Poll(ctx context.Context, flow *Flow) (code string, err error)
}

// Callback is the provider's answer in the person's browser.
type Callback struct {
	State  string
	Code   string
	Issuer string
	// Error is set when the provider refused.
	Error string
}

// Flows stores sign-ins in OpenBao. Each has its own path.
type Flows struct{ KV *baoapi.KVv2 }

// Begin starts flow at path. Repeating it returns the same challenge.
func (s Flows) Begin(ctx context.Context, path string, flow Flow, provider Provider) (Challenge, error) {
	current, _, err := s.read(ctx, path, flow.Binding)
	if err == nil {
		if current.Phase != PhaseWaiting {
			return Challenge{}, ErrFlowUsed
		}
		return current.Challenge, nil
	}
	if !errors.Is(err, ErrFlowGone) {
		return Challenge{}, err
	}
	flow.Phase, flow.ExpiresAt = PhaseWaiting, time.Now().UTC().Add(FlowLifetime)
	flow.Challenge.State = rand.Text() + rand.Text()
	if err := provider.Start(ctx, &flow); err != nil {
		return Challenge{}, err
	}
	// Only the latest version is kept, so spent secrets are destroyed at once.
	// The rest goes when nobody could still finish the sign-in.
	err = s.KV.PutMetadata(ctx, path, baoapi.KVMetadataPutInput{
		CASRequired:        true,
		MaxVersions:        1,
		DeleteVersionAfter: FlowLifetime + 2*renewalLimit,
	})
	if err != nil {
		return Challenge{}, fmt.Errorf("prepare sign-in: %w", storageError(err))
	}
	if _, err := s.write(ctx, path, flow, 0); err != nil {
		current, _, readErr := s.read(ctx, path, flow.Binding)
		if readErr != nil {
			return Challenge{}, errors.Join(err, readErr)
		}
		if current.Phase != PhaseWaiting {
			return Challenge{}, ErrFlowUsed
		}
		return current.Challenge, nil
	}
	return flow.Challenge, nil
}

// Complete exchanges the code in callback and passes the grant to keep, which
// must store it conditionally. Without keep, the flow holds the grant for Take.
func (s Flows) Complete(ctx context.Context, path, binding string, callback Callback, provider Provider, keep func(context.Context, any) error) error {
	flow, version, err := s.read(ctx, path, binding)
	if err != nil {
		return err
	}
	if flow.Phase != PhaseWaiting {
		return ErrFlowUsed
	}
	if subtle.ConstantTimeCompare([]byte(callback.State), []byte(flow.Challenge.State)) != 1 {
		return ErrFlowForeign
	}
	if callback.Error != "" || callback.Code == "" {
		_, err := s.write(ctx, path, flow.closed(PhaseFailed), version)
		return errors.Join(ErrFlowDenied, err)
	}
	if err := flow.Server.checkIssuer(callback.Issuer); err != nil {
		return err
	}
	return s.exchange(ctx, path, flow, version, callback.Code, provider, keep)
}

// Poll finishes a device sign-in once it was approved. See Complete for keep.
func (s Flows) Poll(ctx context.Context, path, binding string, provider DeviceProvider, keep func(context.Context, any) error) error {
	flow, version, err := s.read(ctx, path, binding)
	if err != nil {
		return err
	}
	if flow.Phase != PhaseWaiting || flow.DeviceID == "" {
		return ErrFlowUsed
	}
	code, err := provider.Poll(ctx, &flow)
	if errors.Is(err, ErrFlowDenied) {
		_, writeErr := s.write(ctx, path, flow.closed(PhaseFailed), version)
		return errors.Join(err, writeErr)
	}
	if err != nil {
		return err
	}
	return s.exchange(ctx, path, flow, version, code, provider, keep)
}

func (s Flows) exchange(ctx context.Context, path string, flow Flow, version int, code string, provider Provider, keep func(context.Context, any) error) error {
	claimed := flow.closed(PhaseExchanging)
	claimed.StartedAt = time.Now().UTC()
	version, err := s.write(ctx, path, claimed, version)
	if err != nil {
		current, _, readErr := s.read(ctx, path, flow.Binding)
		if readErr == nil && current.Phase != PhaseWaiting {
			return ErrFlowUsed
		}
		return fmt.Errorf("claim sign-in: %w", errors.Join(err, readErr))
	}
	// The code is spent from here on, so finish even if the caller goes away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renewalLimit)
	defer cancel()
	grant, err := provider.Exchange(ctx, flow, code)
	if errors.Is(err, ErrOutcomeUnknown) {
		_, writeErr := s.write(ctx, path, claimed.closed(PhaseUnknown), version)
		return errors.Join(err, writeErr)
	}
	if err != nil {
		_, writeErr := s.write(ctx, path, claimed.closed(PhaseFailed), version)
		return errors.Join(fmt.Errorf("%w: %w", ErrFlowDenied, err), writeErr)
	}
	encoded, err := json.Marshal(grant)
	if err != nil {
		return fmt.Errorf("encode sign-in grant: %w", err)
	}
	done := claimed.closed(PhaseDone)
	if keep == nil {
		done.Phase, done.Grant = PhaseGranted, encoded
		return s.settle(ctx, path, done, version)
	}
	if err := keep(ctx, grant); err != nil {
		// After any other error the grant may be stored and in use.
		if errors.Is(err, ErrWithdrawn) {
			err = errors.Join(err, provider.Revoke(ctx, encoded))
		}
		return err
	}
	return s.settle(ctx, path, done, version)
}

// settle records the result of an exchange that cannot be repeated.
func (s Flows) settle(ctx context.Context, path string, flow Flow, version int) error {
	for {
		_, writeErr := s.write(ctx, path, flow, version)
		if writeErr == nil {
			return nil
		}
		current, _, readErr := s.read(ctx, path, flow.Binding)
		if readErr == nil && current.Phase == flow.Phase {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: record sign-in: %w", ErrOutcomeUnknown, errors.Join(writeErr, readErr))
		case <-time.After(renewalPoll):
		}
	}
}

// Binding returns what the sign-in at path is for.
func (s Flows) Binding(ctx context.Context, path string) (string, error) {
	flow, _, err := s.load(ctx, path)
	return flow.Binding, err
}

// Status reports how far a sign-in has come. ErrOutcomeUnknown means that the
// result of its exchange was lost.
func (s Flows) Status(ctx context.Context, path, binding string) (Phase, error) {
	flow, _, err := s.read(ctx, path, binding)
	if err != nil {
		return "", err
	}
	interrupted := flow.Phase == PhaseExchanging && time.Since(flow.StartedAt) > renewalLimit
	if flow.Phase == PhaseUnknown || interrupted {
		return flow.Phase, ErrOutcomeUnknown
	}
	return flow.Phase, nil
}

// Held returns a grant that nothing uses yet, without taking it.
func (s Flows) Held(ctx context.Context, path, binding string) (json.RawMessage, error) {
	flow, _, err := s.read(ctx, path, binding)
	if err != nil {
		return nil, err
	}
	if flow.Phase != PhaseGranted || flow.Taker != "" {
		return nil, ErrFlowUsed
	}
	return flow.Grant, nil
}

// Take gives a held grant to one taker, which keep must store. The same taker
// can repeat the call until it succeeds.
func (s Flows) Take(ctx context.Context, path, binding, taker string, keep func(json.RawMessage) error) error {
	flow, version, err := s.read(ctx, path, binding)
	if err != nil {
		return err
	}
	if flow.Taker != "" && flow.Taker != taker {
		return ErrFlowUsed
	}
	if flow.Phase == PhaseDone {
		return nil
	}
	if flow.Phase != PhaseGranted {
		return ErrFlowPending
	}
	if flow.Taker == "" {
		flow.Taker = taker
		if version, err = s.write(ctx, path, flow, version); err != nil {
			return fmt.Errorf("take sign-in grant: %w", err)
		}
	}
	if err := keep(flow.Grant); err != nil {
		return err
	}
	_, err = s.write(ctx, path, flow.closed(PhaseDone), version)
	return err
}

// Cancel ends a sign-in, and revokes a grant that nothing took.
func (s Flows) Cancel(ctx context.Context, path, binding string, provider Provider) error {
	flow, version, err := s.read(ctx, path, binding)
	if errors.Is(err, ErrFlowGone) {
		return nil
	}
	if err != nil {
		return err
	}
	unused := flow.Phase == PhaseGranted && flow.Taker == ""
	if flow.Phase != PhaseWaiting && !unused {
		return nil
	}
	if _, err := s.write(ctx, path, flow.closed(PhaseFailed), version); err != nil {
		return fmt.Errorf("cancel sign-in: %w", err)
	}
	if unused {
		return provider.Revoke(ctx, flow.Grant)
	}
	return nil
}

func (s Flows) read(ctx context.Context, path, binding string) (Flow, int, error) {
	flow, version, err := s.load(ctx, path)
	if err == nil && subtle.ConstantTimeCompare([]byte(flow.Binding), []byte(binding)) != 1 {
		return Flow{}, 0, ErrFlowForeign
	}
	return flow, version, err
}

func (s Flows) load(ctx context.Context, path string) (Flow, int, error) {
	var flow Flow
	secret, err := s.KV.Get(ctx, path)
	if errors.Is(err, baoapi.ErrSecretNotFound) {
		return flow, 0, ErrFlowGone
	}
	if err != nil {
		return flow, 0, fmt.Errorf("read sign-in: %w", storageError(err))
	}
	raw, ok := secret.Data[flowField].(string)
	if !ok || secret.VersionMetadata == nil {
		return flow, 0, ErrFlowGone
	}
	if err := json.Unmarshal([]byte(raw), &flow); err != nil {
		return flow, 0, errors.New("stored sign-in is damaged")
	}
	if flow.Phase == PhaseWaiting && time.Now().After(flow.ExpiresAt) {
		return Flow{}, 0, ErrFlowGone
	}
	return flow, secret.VersionMetadata.Version, nil
}

func (s Flows) write(ctx context.Context, path string, flow Flow, version int) (int, error) {
	raw, err := json.Marshal(flow)
	if err != nil {
		return 0, fmt.Errorf("encode sign-in: %w", err)
	}
	if _, err := s.KV.Put(ctx, path, map[string]any{flowField: string(raw)}, baoapi.WithCheckAndSet(version)); err != nil {
		return 0, storageError(err)
	}
	return version + 1, nil
}
