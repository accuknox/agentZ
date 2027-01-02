package custody

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"

	baoapi "github.com/openbao/openbao/api/v2"
)

// Unseal opens a value that accompanies a credential the installation obtains
// itself, such as the client secret for a provider sign-in. It stores nothing.
func (s *Store) Unseal(ctx context.Context, submission Submission) (jsontext.Value, error) {
	descriptor, err := ParseDescriptor(submission.Descriptor)
	if err != nil {
		return nil, ErrInvalidEnvelope
	}
	key, err := s.keys.find(ctx, descriptor.KeyID)
	if err != nil {
		return nil, err
	}
	return open(key.private, submission.Envelope, submission.Descriptor)
}

// Grant stores a credential the installation obtained itself. Its receipt has
// no envelope digest. Like Accept, it returns the first decision about the
// revision, which can be that it was closed.
func (s *Store) Grant(ctx context.Context, prefix string, descriptor []byte, data map[string]any) (Receipt, error) {
	parsed, err := ParseDescriptor(descriptor)
	if err != nil {
		return Receipt{}, err
	}
	return s.decide(ctx, RevisionPath(prefix, parsed.Operation), descriptor, data, Receipt{
		Binding:          parsed.Binding,
		Outcome:          OutcomeAccepted,
		DescriptorSHA256: Digest(descriptor),
	})
}

// Decision returns the receipt of a revision, if there is one.
func (s *Store) Decision(ctx context.Context, prefix string, descriptor []byte) (Receipt, bool, error) {
	parsed, err := ParseDescriptor(descriptor)
	if err != nil {
		return Receipt{}, false, err
	}
	receipt, err := s.receipt(ctx, RevisionPath(prefix, parsed.Operation))
	if errors.Is(err, baoapi.ErrSecretNotFound) {
		return Receipt{}, false, nil
	}
	if err != nil {
		return Receipt{}, false, err
	}
	receipt, err = settled(receipt, parsed.Binding, descriptor, "")
	return receipt, err == nil, err
}

// Discard removes a credential that was stored but never activated. The marker
// it leaves stops a delayed write from bringing the value back.
func Discard(ctx context.Context, kv *baoapi.KVv2, path string) error {
	secret, err := kv.Get(ctx, path)
	if errors.Is(err, baoapi.ErrSecretNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read credential revision: %w", err)
	}
	if secret.VersionMetadata == nil {
		return errors.New("credential revision has no version")
	}
	return retire(ctx, kv, path, secret.VersionMetadata.Version, Receipt{Outcome: OutcomeClosed})
}
