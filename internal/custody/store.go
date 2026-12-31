package custody

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	baoapi "github.com/openbao/openbao/api/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ReceiptField is the member of a stored credential that holds its receipt.
const ReceiptField = "receipt"

// ErrMismatch means a revision already belongs to a different submission.
var ErrMismatch = errors.New("this credential revision belongs to a different submission")

// ErrRetired means a stored credential was retired and cannot be used again.
var ErrRetired = errors.New("this credential revision was retired")

// Outcome is the final decision about storing one credential revision.
type Outcome string

const (
	// OutcomeAccepted means the credential was stored.
	OutcomeAccepted Outcome = "accepted"
	// OutcomeClosed means the credential was not stored and never will be.
	OutcomeClosed Outcome = "closed"
)

// Receipt proves the decision about one submission. It contains no secret.
type Receipt struct {
	Binding
	Outcome          Outcome   `json:"outcome"`
	DescriptorSHA256 string    `json:"descriptor_sha256"`
	EnvelopeSHA256   string    `json:"envelope_sha256,omitzero"`
	RecordedAt       time.Time `json:"recorded_at"`
	// RetiredAt is when an accepted credential's secret was removed.
	RetiredAt time.Time `json:"retired_at,omitzero"`
}

// Digest identifies descriptor or envelope bytes in a receipt.
func Digest(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

// Proves reports whether r decides the submission of descriptor. A submission
// closed before it was delivered has no envelope digest.
func (r Receipt) Proves(binding Binding, descriptor []byte, envelopeSHA256 string) bool {
	sameEnvelope := r.EnvelopeSHA256 == envelopeSHA256 || r.Outcome == OutcomeClosed && r.EnvelopeSHA256 == ""
	return r.Binding == binding && r.DescriptorSHA256 == Digest(descriptor) && sameEnvelope
}

// Submission is a credential on its way to an installation.
type Submission struct {
	// Descriptor is the exact encoding that was authorized.
	Descriptor []byte
	Envelope   string
}

// Record validates a decrypted credential and returns what consumers read.
type Record func(credential jsontext.Value) (map[string]any, error)

// Store keeps each credential revision with its receipt in one OpenBao write.
type Store struct {
	kv   *baoapi.KVv2
	keys *Keyring
}

// NewStore returns the store in kv, which reads envelopes with keys.
func NewStore(kv *baoapi.KVv2, keys *Keyring) *Store { return &Store{kv: kv, keys: keys} }

// RevisionPath is where one revision of the credential at prefix lives.
func RevisionPath(prefix string, revision uuid.UUID) string { return prefix + "/" + revision.String() }

// Accept stores a credential and returns the receipt that decides its
// revision. A repeated call returns the first decision, which can be that the
// revision was closed, without needing the recipient key.
func (s *Store) Accept(ctx context.Context, prefix string, submission Submission, record Record) (Receipt, error) {
	descriptor, err := ParseDescriptor(submission.Descriptor)
	if err != nil {
		return Receipt{}, ErrInvalidEnvelope
	}
	path := RevisionPath(prefix, descriptor.Operation)
	envelopeSHA256 := Digest([]byte(submission.Envelope))
	decided, err := s.receipt(ctx, path)
	if err == nil {
		return settled(decided, descriptor.Binding, submission.Descriptor, envelopeSHA256)
	}
	if !errors.Is(err, baoapi.ErrSecretNotFound) {
		return Receipt{}, err
	}

	key, err := s.keys.find(ctx, descriptor.KeyID)
	if err != nil {
		return Receipt{}, err
	}
	credential, err := open(key.private, submission.Envelope, submission.Descriptor)
	if err != nil {
		return Receipt{}, err
	}
	data, err := record(credential)
	if err != nil {
		return Receipt{}, err
	}
	return s.decide(ctx, path, submission.Descriptor, data, Receipt{
		Binding:          descriptor.Binding,
		Outcome:          OutcomeAccepted,
		DescriptorSHA256: Digest(submission.Descriptor),
		EnvelopeSHA256:   envelopeSHA256,
	})
}

// Close makes sure a revision can never be stored and returns the receipt that
// decides it. If the credential was accepted first, that receipt wins.
func (s *Store) Close(ctx context.Context, prefix string, descriptor []byte, envelopeSHA256 string) (Receipt, error) {
	parsed, err := ParseDescriptor(descriptor)
	if err != nil {
		return Receipt{}, err
	}
	return s.decide(ctx, RevisionPath(prefix, parsed.Operation), descriptor, nil, Receipt{
		Binding:          parsed.Binding,
		Outcome:          OutcomeClosed,
		DescriptorSHA256: Digest(descriptor),
		EnvelopeSHA256:   envelopeSHA256,
	})
}

// decide races other decisions for the same path. Only the first write wins.
func (s *Store) decide(ctx context.Context, path string, descriptor []byte, data map[string]any, receipt Receipt) (Receipt, error) {
	receipt.RecordedAt = time.Now().UTC()
	record, err := withReceipt(data, receipt)
	if err != nil {
		return Receipt{}, err
	}
	_, writeErr := s.kv.Put(ctx, path, record, baoapi.WithCheckAndSet(0))
	if writeErr == nil {
		return receipt, nil
	}
	// The write may have lost the race, or only its reply.
	decided, err := s.receipt(ctx, path)
	if err != nil {
		return Receipt{}, fmt.Errorf("store credential revision: %w", errors.Join(writeErr, err))
	}
	return settled(decided, receipt.Binding, descriptor, receipt.EnvelopeSHA256)
}

func settled(decided Receipt, binding Binding, descriptor []byte, envelopeSHA256 string) (Receipt, error) {
	// A controller retires a revision by its ID, without reading the receipt.
	if !decided.RetiredAt.IsZero() && decided.Binding == (Binding{Operation: binding.Operation}) {
		decided.Binding = binding
		decided.DescriptorSHA256 = Digest(descriptor)
		decided.EnvelopeSHA256 = envelopeSHA256
	}
	if !decided.Proves(binding, descriptor, envelopeSHA256) {
		return Receipt{}, ErrMismatch
	}
	return decided, nil
}

// Usable reports an error unless a revision holds a credential.
func (s *Store) Usable(ctx context.Context, prefix string, revision uuid.UUID) error {
	receipt, err := s.receipt(ctx, RevisionPath(prefix, revision))
	if err != nil {
		return err
	}
	if receipt.Outcome != OutcomeAccepted || !receipt.RetiredAt.IsZero() {
		return ErrRetired
	}
	return nil
}

// Retire removes a revision's secret and keeps its receipt, so a delayed
// delivery cannot bring it back.
func (s *Store) Retire(ctx context.Context, prefix string, revision uuid.UUID) error {
	path := RevisionPath(prefix, revision)
	secret, err := s.kv.Get(ctx, path)
	if errors.Is(err, baoapi.ErrSecretNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read credential revision: %w", err)
	}
	receipt, err := receiptOf(secret.Data)
	if err != nil {
		return err
	}
	if secret.VersionMetadata == nil {
		return errors.New("credential revision has no version")
	}
	if receipt.Outcome == OutcomeClosed || !receipt.RetiredAt.IsZero() {
		return destroyBefore(ctx, s.kv, path, secret.VersionMetadata.Version)
	}
	return retire(ctx, s.kv, path, secret.VersionMetadata.Version, receipt)
}

// Retire removes the secret at a delivered revision's path. Unlike the store,
// it never reads the value, so controllers need no permission to. Use it only
// for revisions that were activated.
func Retire(ctx context.Context, kv *baoapi.KVv2, path string) error {
	revision, err := uuid.Parse(path[strings.LastIndex(path, "/")+1:])
	if err != nil {
		return fmt.Errorf("parse credential revision: %w", err)
	}
	metadata, err := kv.GetMetadata(ctx, path)
	if errors.Is(err, baoapi.ErrSecretNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read credential revision metadata: %w", err)
	}
	receipt := Receipt{Binding: Binding{Operation: revision}, Outcome: OutcomeAccepted}
	return retire(ctx, kv, path, metadata.CurrentVersion, receipt)
}

// supersededAnnotation lists replaced credential revisions that are still
// stored, separated by spaces. The spec cannot hold them: changing it would roll
// out a policy or raise the generation that delegated routes are bound to.
const supersededAnnotation = "agentz.accuknox.com/superseded-credentials"

// Superseded returns the replaced credential revisions obj still stores.
func Superseded(obj metav1.Object) []string {
	return strings.Fields(obj.GetAnnotations()[supersededAnnotation])
}

// Supersede remembers a replaced revision until ForgetSuperseded drops them all.
func Supersede(obj metav1.Object, revision string) {
	revisions := Superseded(obj)
	if revision == "" || slices.Contains(revisions, revision) {
		return
	}
	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[supersededAnnotation] = strings.Join(append(revisions, revision), " ")
	obj.SetAnnotations(annotations)
}

// ForgetSuperseded records that no replaced revision is stored.
func ForgetSuperseded(obj metav1.Object) {
	delete(obj.GetAnnotations(), supersededAnnotation)
}

// Remover returns how a controller removes the secret at a revision's path. On
// a customer cluster a delayed delivery could write the path again, so removal
// leaves a marker there. Hosted writes values directly and leaves nothing.
func Remover(kv *baoapi.KVv2, customerCluster bool) func(ctx context.Context, path string) error {
	if customerCluster {
		return func(ctx context.Context, path string) error { return Retire(ctx, kv, path) }
	}
	return func(ctx context.Context, path string) error {
		err := kv.DeleteMetadata(ctx, path)
		if err != nil && !errors.Is(err, baoapi.ErrSecretNotFound) {
			return fmt.Errorf("delete credential revision: %w", err)
		}
		return nil
	}
}

func retire(ctx context.Context, kv *baoapi.KVv2, path string, version int, receipt Receipt) error {
	receipt.RetiredAt = time.Now().UTC()
	record, err := withReceipt(nil, receipt)
	if err != nil {
		return err
	}
	written, err := kv.Put(ctx, path, record, baoapi.WithCheckAndSet(version))
	if err != nil {
		return fmt.Errorf("retire credential revision: %w", err)
	}
	return destroyBefore(ctx, kv, path, written.VersionMetadata.Version)
}

func (s *Store) receipt(ctx context.Context, path string) (Receipt, error) {
	secret, err := s.kv.Get(ctx, path)
	if err != nil {
		return Receipt{}, fmt.Errorf("read credential revision: %w", err)
	}
	return receiptOf(secret.Data)
}

func receiptOf(data map[string]any) (Receipt, error) {
	var receipt Receipt
	raw, ok := data[ReceiptField].(string)
	if !ok {
		return receipt, errors.New("credential revision has no receipt")
	}
	if err := jsonv2.Unmarshal([]byte(raw), &receipt); err != nil {
		return receipt, fmt.Errorf("decode credential receipt: %w", err)
	}
	return receipt, nil
}

func withReceipt(data map[string]any, receipt Receipt) (map[string]any, error) {
	raw, err := jsonv2.Marshal(receipt)
	if err != nil {
		return nil, fmt.Errorf("encode credential receipt: %w", err)
	}
	record := maps.Clone(data)
	if record == nil {
		record = map[string]any{}
	}
	record[ReceiptField] = string(raw)
	return record, nil
}

func destroyBefore(ctx context.Context, kv *baoapi.KVv2, path string, version int) error {
	if version <= 1 {
		return nil
	}
	earlier := make([]int, 0, version-1)
	for v := 1; v < version; v++ {
		earlier = append(earlier, v)
	}
	if err := kv.Destroy(ctx, path, earlier); err != nil {
		return fmt.Errorf("destroy earlier secret versions: %w", err)
	}
	return nil
}
