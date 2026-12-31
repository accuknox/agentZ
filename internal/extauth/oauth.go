package extauth

import (
	"context"
	"errors"
	"fmt"
	"time"

	baoapi "github.com/openbao/openbao/api/v2"

	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/oauth"
	secretstore "github.com/accuknox/agentz/internal/secret"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// oauthRenewalTimeout covers an exchange, its writes and waiting for another
// process to finish one.
const oauthRenewalTimeout = 90 * time.Second

type refreshStatus struct {
	attempted bool
	succeeded bool
}

func refreshOutcome(attempted bool, state *oauth.Renewal, err error) refreshStatus {
	// A failed renewal can still return an unexpired access token.
	succeeded := attempted && err == nil && state != nil && state.Attempt == "" && state.RetryAt.IsZero() && !state.Rejected
	return refreshStatus{attempted, succeeded}
}

// signInMessage explains a credential that only a person can repair.
func signInMessage(err error) string {
	switch {
	case errors.Is(err, oauth.ErrUnknown):
		return "The provider may have renewed this sign-in, but its answer was lost. Sign in again."
	case oauth.NeedsSignIn(err):
		return "The provider no longer accepts this sign-in. Sign in again."
	}
	return ""
}

func (s *Service) resolveOAuthRequest(ctx context.Context, conn *agentzv1alpha1.MCPConnection, attrs *requestAttrs) (injectedRequest, error) {
	token, location, refresh, err := s.resolveOAuthAccessToken(ctx, conn)
	attrs.refresh = refresh
	if err != nil {
		return injectedRequest{}, err
	}
	return injectionForLocation(location, token)
}

type oauthRenewal struct {
	record    mcp.OAuthSecretRecord
	attempted bool
}

func (s *Service) resolveOAuthAccessToken(ctx context.Context, conn *agentzv1alpha1.MCPConnection) (string, *agentzv1alpha1.MCPConnectionAuthLocation, refreshStatus, error) {
	auth := conn.Spec.Auth.OAuth
	if auth == nil || auth.SecretRef == nil {
		return "", nil, refreshStatus{}, fmt.Errorf("oauth secret ref is missing: %w", errCredentialUnavailable)
	}
	stored := mcp.StoredOAuth(s.http, auth)

	// Requests for one credential share a renewal. Renew coordinates with the
	// other processes that use it.
	resolved := s.oauthRefresh.DoChan(auth.SecretRef.Path, func() (any, error) {
		// A renewed token must be saved even after the caller that started it
		// has gone away.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oauthRenewalTimeout)
		defer cancel()
		record, attempted, err := stored.Renew(ctx, s.kv, auth.SecretRef.Path)
		return oauthRenewal{record, attempted}, err
	})
	select {
	case <-ctx.Done():
		return "", nil, refreshStatus{attempted: true}, ctx.Err()
	case result := <-resolved:
		value := result.Val.(oauthRenewal)
		refresh := refreshOutcome(value.attempted, value.record.Renewal, result.Err)
		if errors.Is(result.Err, baoapi.ErrSecretNotFound) {
			return "", nil, refresh, fmt.Errorf("%w: %w", result.Err, errCredentialPending)
		}
		if result.Err != nil {
			return "", nil, refresh, fmt.Errorf("%w: %w", result.Err, errCredentialUnavailable)
		}
		return value.record.Token.AccessToken, auth.Location, refresh, nil
	}
}

func (s *Service) readBearerRecord(ctx context.Context, ref agentzv1alpha1.MCPConnectionSecretRef) (mcp.BearerSecretRecord, error) {
	secretCtx, cancel := context.WithTimeout(ctx, kubeRequestTimeout)
	defer cancel()

	record, err := secretstore.ReadField[mcp.BearerSecretRecord](secretCtx, s.kv, ref.Path, ref.Key)
	if errors.Is(err, baoapi.ErrSecretNotFound) {
		return record, fmt.Errorf("%v: %w", err, errCredentialPending)
	}
	if err != nil {
		return record, fmt.Errorf("%v: %w", err, errCredentialUnavailable)
	}
	return record, nil
}
