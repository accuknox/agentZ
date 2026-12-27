package oauth

import (
	"time"

	"golang.org/x/oauth2"
)

// Record stores the shared OAuth credential material kept in OpenBao.
type Record struct {
	ClientID     string `json:"clientId,omitempty"`
	ClientSecret string `json:"clientSecret,omitempty"`
	// AuthMethod is how the client authenticated when it obtained Token.
	AuthMethod   string         `json:"authMethod,omitempty"`
	Token        *oauth2.Token  `json:"token,omitempty"`
	Scopes       []string       `json:"scopes,omitempty"`
	Registration map[string]any `json:"registration,omitempty"`
	Revocation   map[string]any `json:"revocation,omitempty"`
	Renewal      *Renewal       `json:"renewal,omitempty"`
	UpdatedAt    time.Time      `json:"updatedAt"`
}

// Renewal tracks how a stored token is renewed. It is written before the
// provider is contacted, so a lost answer cannot spend a refresh token twice.
type Renewal struct {
	// Attempt identifies the exchange that was started last. It is empty once
	// that exchange's result is known.
	Attempt   string    `json:"attempt,omitempty"`
	StartedAt time.Time `json:"startedAt,omitzero"`
	// RetryAt delays the next attempt after the provider failed.
	RetryAt time.Time `json:"retryAt,omitzero"`
	// Rejected means the provider no longer accepts the refresh token.
	Rejected bool `json:"rejected,omitempty"`
	// Reusable means the provider has renewed this token without replacing it,
	// so repeating an exchange with an unknown result is harmless.
	Reusable bool `json:"reusable,omitempty"`
}
