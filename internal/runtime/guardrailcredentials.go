package runtime

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/custody"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// closedCredential records the last credential withdrawn from a live connection.
const closedCredential = "agentz.accuknox.com/closed-credential"

// GuardrailCredentialConfiguration is the public part of an encrypted detector
// credential. Activation applies it together with the credential, so a value is
// never sent to a destination its author did not see.
type GuardrailCredentialConfiguration struct {
	Name        string                `json:"name"`
	Provider    api.GuardrailProvider `json:"provider"`
	Endpoint    string                `json:"endpoint"`
	Region      string                `json:"region"`
	DisplayName string                `json:"display_name"`
	Description string                `json:"description"`
	// New means the connection is created with this credential.
	New bool `json:"new"`
	// Generation and Decision identify the configuration the author was editing.
	Generation int64  `json:"generation"`
	Decision   string `json:"decision"`
}

// ParseGuardrailConfiguration strictly decodes a descriptor's configuration.
func ParseGuardrailConfiguration(raw jsontext.Value) (GuardrailCredentialConfiguration, error) {
	var cfg GuardrailCredentialConfiguration
	if err := jsonv2.Unmarshal(raw, &cfg, jsonv2.RejectUnknownMembers(true)); err != nil {
		return cfg, err
	}
	if cfg.Name == "" || strings.Contains(cfg.Name, "/") || cfg.Generation < 1 {
		return cfg, errors.New("guardrail credential configuration is incomplete")
	}
	return cfg, nil
}

// guardrailCredentials connects detector connections to their stored credentials.
type guardrailCredentials struct{ *guardrailServer }

func (g guardrailCredentials) prefix(d custody.Descriptor) (string, error) {
	cfg, err := ParseGuardrailConfiguration(d.Configuration)
	if err != nil {
		return "", err
	}
	return api.GuardrailCredentialPrefix(namespaceOf(d), cfg.Name), nil
}

func (g guardrailCredentials) record(ctx context.Context, d custody.Descriptor, credential jsontext.Value) (map[string]any, error) {
	var values gatewayapi.GuardrailCredentials
	if err := jsonv2.Unmarshal(credential, &values, jsonv2.RejectUnknownMembers(true)); err != nil {
		return nil, errInvalidCredential
	}
	connection, cfg, err := g.bound(ctx, d)
	if err != nil {
		return nil, err
	}
	if !accepts(connection, d, cfg) {
		return nil, errConflict
	}
	data, err := guardrails.CredentialData(cfg.Provider, values)
	if err != nil {
		return nil, errInvalidCredential
	}
	return data, nil
}

// accepts reports whether connection is still the one the author was editing.
func accepts(connection *api.GuardrailConnection, d custody.Descriptor, cfg GuardrailCredentialConfiguration) bool {
	unchanged := connection.Generation == cfg.Generation && configuration.Staged(connection) == cfg.New &&
		connection.Annotations[configuration.Decision] == cfg.Decision
	return unchanged && connection.Spec.CredentialRevision == expectedRevision(d) &&
		connection.Annotations[closedCredential] != d.Operation.String()
}

func (g guardrailCredentials) activate(ctx context.Context, d custody.Descriptor, usable func() error) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		connection, cfg, err := g.bound(ctx, d)
		if err != nil || connection.Spec.CredentialRevision == d.Operation.String() {
			return err
		}
		if !accepts(connection, d, cfg) {
			return errConflict
		}
		if err := usable(); err != nil {
			return err
		}
		connection.Spec.Endpoint = cfg.Endpoint
		connection.Spec.Region = cfg.Region
		connection.Spec.DisplayName = cfg.DisplayName
		connection.Spec.Description = cfg.Description
		connection.Spec.LastModifiedByUserID = d.Actor
		useCredential(connection, &connection.Spec, d.Operation.String())
		if err := validateDestination(&connection.Spec, g.destinations); err != nil {
			return errConflict
		}
		configuration.Activate(connection)
		return g.Update(ctx, connection)
	})
}

func (g guardrailCredentials) fence(ctx context.Context, d custody.Descriptor) (bool, error) {
	var active bool
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		connection, _, err := g.bound(ctx, d)
		if errors.Is(err, errResourceGone) {
			return nil
		}
		if err != nil {
			return err
		}
		if active = connection.Spec.CredentialRevision == d.Operation.String(); active {
			return nil
		}
		if configuration.Staged(connection) {
			return configuration.Delete(ctx, g.Target, connection)
		}
		// The write conflicts with an activation that has already read connection.
		if connection.Annotations[closedCredential] == d.Operation.String() {
			return nil
		}
		connection.Annotations[closedCredential] = d.Operation.String()
		return g.Update(ctx, connection)
	})
	return active, err
}

func (g guardrailCredentials) remove(ctx context.Context, d custody.Descriptor) (bool, error) {
	cfg, err := ParseGuardrailConfiguration(d.Configuration)
	if err != nil {
		return false, err
	}
	connection := &api.GuardrailConnection{}
	err = g.Get(ctx, client.ObjectKey{Namespace: namespaceOf(d), Name: cfg.Name}, connection)
	if apierrors.IsNotFound(err) || err == nil && connection.UID != d.Resource.UID {
		return true, nil
	}
	if err != nil || !connection.DeletionTimestamp.IsZero() {
		return false, err
	}
	if err := g.checkUnused(ctx, connection); err != nil {
		return false, err
	}
	return false, configuration.Delete(ctx, g.Target, connection)
}

// bound returns the exact connection d was issued for.
func (g guardrailCredentials) bound(ctx context.Context, d custody.Descriptor) (*api.GuardrailConnection, GuardrailCredentialConfiguration, error) {
	cfg, err := ParseGuardrailConfiguration(d.Configuration)
	if err != nil {
		return nil, cfg, err
	}
	connection := &api.GuardrailConnection{}
	err = g.Get(ctx, client.ObjectKey{Namespace: namespaceOf(d), Name: cfg.Name}, connection)
	if apierrors.IsNotFound(err) {
		return nil, cfg, errResourceGone
	}
	if err != nil {
		return nil, cfg, err
	}
	same := connection.UID == d.Resource.UID && connection.DeletionTimestamp.IsZero() &&
		connection.Annotations[configuration.ResourceID] == d.Resource.ID.String() && connection.Spec.Provider == cfg.Provider
	if !same {
		return nil, cfg, errResourceGone
	}
	return connection, cfg, nil
}
