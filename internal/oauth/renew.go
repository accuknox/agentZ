package oauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	baoapi "github.com/openbao/openbao/api/v2"
	"golang.org/x/oauth2"
)

const (
	// renewalLimit exceeds the longest exchange and the writes around it. A
	// claim older than this belongs to a process that never learned the result.
	renewalLimit = 45 * time.Second
	renewalPoll  = 250 * time.Millisecond
	retryDelay   = 10 * time.Second
	saveLimit    = 20 * time.Second
)

// These errors describe a credential's state to the person who can fix it.
var (
	ErrRejected = errors.New("the provider no longer accepts this sign-in. Sign in again")
	ErrUnknown  = errors.New("the provider may have renewed this sign-in, but its answer was lost. Sign in again")
	ErrDelayed  = errors.New("the provider could not renew this sign-in. It is retried automatically")
	// ErrWithdrawn means the credential was replaced or removed meanwhile.
	ErrWithdrawn = errors.New("this sign-in was replaced or removed")

	errNoRefreshToken = errors.New("the provider did not issue a refresh token")
)

// NeedsSignIn reports whether only a new sign-in can repair a credential.
func NeedsSignIn(err error) bool {
	return errors.Is(err, ErrRejected) || errors.Is(err, ErrUnknown) || errors.Is(err, errNoRefreshToken)
}

// Stored describes one kind of credential kept in OpenBao.
type Stored[R any] struct {
	Decode func(data map[string]any) (R, error)
	Encode func(record R) (map[string]any, error)
	Token  func(record R) *oauth2.Token
	// Renewal returns the place record keeps its renewal state.
	Renewal func(record *R) **Renewal
	// Exchange returns record with a new token.
	Exchange func(ctx context.Context, record R) (R, error)
	// Revoke ends a grant that could not be kept. It is optional.
	Revoke func(ctx context.Context, record R) error
}

// Renew returns the credential at path, renewing it first if it is about to
// expire. Every process that uses the credential must renew it this way. The
// result reports whether this call or a concurrent one tried to renew it.
func (s Stored[R]) Renew(ctx context.Context, kv *baoapi.KVv2, path string) (R, bool, error) {
	var attempted bool
	for {
		record, data, version, err := s.read(ctx, kv, path)
		if err != nil {
			return record, attempted, err
		}
		token := s.Token(record)
		if token == nil {
			return record, attempted, ErrWithdrawn
		}
		renewal := Renewal{}
		if current := *s.Renewal(&record); current != nil {
			if current.Rejected {
				return record, true, ErrRejected
			}
			renewal = *current
		}
		now := time.Now()
		if TokenUsable(token, now) {
			return record, attempted, nil
		}
		attempted = true
		running := renewal.Attempt != "" && now.Before(renewal.StartedAt.Add(renewalLimit))
		if err := blocked(renewal, token, now); err != nil || running {
			// The refresh starts early, so the current token can still work.
			if validAt(token, now) {
				return record, attempted, nil
			}
			if err != nil {
				return record, attempted, err
			}
			select {
			case <-ctx.Done():
				return record, attempted, ctx.Err()
			case <-time.After(renewalPoll):
				continue
			}
		}

		claim := Renewal{
			Attempt:   uuid.NewString(),
			StartedAt: now.UTC(),
			Reusable:  renewal.Reusable,
		}
		claimed, version, err := s.claim(ctx, kv, path, record, data, version, claim)
		if err != nil {
			return record, attempted, err
		}
		if !claimed {
			continue
		}
		// The provider may replace the refresh token, so its answer must be
		// saved even if the caller has gone away.
		record, err = s.exchange(context.WithoutCancel(ctx), kv, path, record, data, version, claim)
		return record, attempted, err
	}
}

// blocked explains why the refresh token must not be sent now.
func blocked(renewal Renewal, token *oauth2.Token, now time.Time) error {
	switch {
	case token.RefreshToken == "":
		return errNoRefreshToken
	case renewal.Attempt != "" && !renewal.Reusable && !now.Before(renewal.StartedAt.Add(renewalLimit)):
		return ErrUnknown
	case now.Before(renewal.RetryAt):
		return ErrDelayed
	}
	return nil
}

func (s Stored[R]) read(ctx context.Context, kv *baoapi.KVv2, path string) (R, map[string]any, int, error) {
	var record R
	secret, err := kv.Get(ctx, path)
	if err != nil {
		return record, nil, 0, fmt.Errorf("read credential: %w", storageError(err))
	}
	if secret.VersionMetadata == nil {
		return record, nil, 0, errors.New("credential has no version")
	}
	record, err = s.Decode(secret.Data)
	return record, secret.Data, secret.VersionMetadata.Version, err
}

// claim marks the exchange as started. Only one process can do so for a
// version of the credential.
func (s Stored[R]) claim(ctx context.Context, kv *baoapi.KVv2, path string, record R, data map[string]any, version int, claim Renewal) (bool, int, error) {
	*s.Renewal(&record) = &claim
	writeErr := s.write(ctx, kv, path, record, data, version)
	if writeErr == nil {
		return true, version + 1, nil
	}
	// The write may have lost to another process, or only its reply was lost.
	current, _, latest, err := s.read(ctx, kv, path)
	if err != nil {
		return false, 0, errors.Join(writeErr, err)
	}
	if latest == version {
		return false, 0, fmt.Errorf("claim credential renewal: %w", writeErr)
	}
	found := *s.Renewal(&current)
	return found != nil && found.Attempt == claim.Attempt, latest, nil
}

func (s Stored[R]) exchange(ctx context.Context, kv *baoapi.KVv2, path string, record R, data map[string]any, version int, claim Renewal) (R, error) {
	previous := s.Token(record).RefreshToken
	renewed, exchangeErr := s.Exchange(ctx, record)
	if errors.Is(exchangeErr, ErrWithdrawn) {
		return record, exchangeErr
	}
	if errors.Is(exchangeErr, ErrOutcomeUnknown) {
		// Leave the claim in place to prevent replay. Unlike a saved result,
		// a lost answer has no conditional write to detect withdrawal.
		result := fmt.Errorf("%w: %w", ErrUnknown, exchangeErr)
		if !validAt(s.Token(record), time.Now()) {
			return record, result
		}
		current, _, latest, err := s.read(ctx, kv, path)
		if withdrawn(err) {
			return current, ErrWithdrawn
		}
		if err != nil {
			return current, errors.Join(result, err)
		}
		found := *s.Renewal(&current)
		if latest != version || found == nil || found.Attempt != claim.Attempt {
			return current, ErrWithdrawn
		}
		if validAt(s.Token(current), time.Now()) {
			slog.WarnContext(ctx, "OAuth renewal answer lost while current access token is still valid")
			return current, nil
		}
		return current, result
	}
	next := &Renewal{Reusable: claim.Reusable}
	result := exchangeErr
	switch {
	case exchangeErr == nil:
		record = renewed
		next.Reusable = s.Token(record).RefreshToken == previous
	case rejected(exchangeErr):
		next.Rejected = true
		result = fmt.Errorf("%w: %w", ErrRejected, exchangeErr)
	default:
		next.RetryAt = time.Now().UTC().Add(retryDelay)
		result = fmt.Errorf("%w: %w", ErrDelayed, exchangeErr)
	}
	*s.Renewal(&record) = next
	if err := s.save(ctx, kv, path, record, data, version); err != nil {
		if exchangeErr == nil && errors.Is(err, ErrWithdrawn) && s.Revoke != nil {
			if revokeErr := s.Revoke(ctx, record); revokeErr != nil {
				slog.WarnContext(ctx, "revoke withdrawn sign-in", slog.Any("err", revokeErr))
			}
		}
		return record, errors.Join(result, err)
	}
	if !next.RetryAt.IsZero() && validAt(s.Token(record), time.Now()) {
		return record, nil
	}
	return record, result
}

func rejected(err error) bool {
	failed, ok := errors.AsType[*ProviderError](err)
	if !ok {
		return errors.Is(err, errNoRefreshToken)
	}
	switch failed.Code {
	case "invalid_grant", "invalid_client", "unauthorized_client":
		return true
	case "":
		return failed.Status == http.StatusUnauthorized
	}
	return false
}

func withdrawn(err error) bool {
	return errors.Is(err, baoapi.ErrSecretNotFound) || errors.Is(err, ErrWithdrawn)
}

// save replaces the claimed version. It repeats a write only while that
// version is still current, so it cannot restore a withdrawn credential.
func (s Stored[R]) save(ctx context.Context, kv *baoapi.KVv2, path string, record R, data map[string]any, version int) error {
	ctx, cancel := context.WithTimeout(ctx, saveLimit)
	defer cancel()
	for {
		writeErr := s.write(ctx, kv, path, record, data, version)
		if writeErr == nil {
			return nil
		}
		current, _, latest, err := s.read(ctx, kv, path)
		switch {
		case withdrawn(err):
			return ErrWithdrawn
		case err == nil && latest != version:
			// Only the reply to this write was lost.
			token, renewal := s.Token(current), *s.Renewal(&current)
			saved := token != nil && token.AccessToken == s.Token(record).AccessToken && renewal != nil && renewal.Attempt == ""
			if saved {
				return nil
			}
			return ErrWithdrawn
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("save renewed credential: %w", errors.Join(writeErr, err))
		case <-time.After(renewalPoll):
		}
	}
}

func (s Stored[R]) write(ctx context.Context, kv *baoapi.KVv2, path string, record R, data map[string]any, version int) error {
	encoded, err := s.Encode(record)
	if err != nil {
		return err
	}
	// Members this record does not know, such as a receipt, stay as they are.
	for key, value := range data {
		if _, known := encoded[key]; !known {
			encoded[key] = value
		}
	}
	_, err = kv.Put(ctx, path, encoded, baoapi.WithCheckAndSet(version))
	return storageError(err)
}

// storageError drops OpenBao's error text, which can repeat a credential.
func storageError(err error) error {
	if response, ok := errors.AsType[*baoapi.ResponseError](err); ok {
		return fmt.Errorf("openbao answered with HTTP %d", response.StatusCode)
	}
	return err
}
