package runtime

import (
	"context"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"log/slog"

	baoapi "github.com/openbao/openbao/api/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// refusal is a final answer that only a person can change.
type refusal runtimepb.CredentialRefusal

func (r refusal) Error() string { return runtimepb.CredentialRefusal(r).String() }

const (
	errInvalidCredential = refusal(runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_INVALID_CREDENTIAL)
	errResourceGone      = refusal(runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_RESOURCE_GONE)
	errConflict          = refusal(runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_CONFLICT)
)

// credentialKind connects one kind of resource to its stored credentials.
// Every method can be repeated and compares the resource's UID.
type credentialKind interface {
	// prefix returns the OpenBao path of the resource's revisions.
	prefix(d custody.Descriptor) (string, error)
	// record validates a credential for a resource that can still use it.
	record(ctx context.Context, d custody.Descriptor, credential jsontext.Value) (map[string]any, error)
	// activate switches the resource from the expected revision to d's.
	// usable must be checked after reading the resource and before writing it.
	activate(ctx context.Context, d custody.Descriptor, usable func() error) error
	// fence stops any later activation of d, and reports whether one already
	// happened. It deletes a resource that d was meant to create.
	fence(ctx context.Context, d custody.Descriptor) (active bool, err error)
	// remove deletes the resource and reports whether it is gone.
	remove(ctx context.Context, d custody.Descriptor) (complete bool, err error)
}

type credentialServer struct {
	runtimepb.UnimplementedCredentialsServer
	client client.Client
	reader client.Reader
	keys   *custody.Keyring
	store  *custody.Store
	kinds  map[custody.Kind]credentialKind
}

func newCredentialServer(cfg Config) *credentialServer {
	keys := custody.NewKeyring(cfg.OpenBao)
	target := scopedTarget{
		Target:       configuration.Target{Reader: cfg.APIReader, Writer: cfg.Client},
		destinations: cfg.Destinations,
	}
	return &credentialServer{
		client: cfg.Client,
		reader: cfg.APIReader,
		keys:   keys,
		store:  custody.NewStore(cfg.OpenBao, keys),
		kinds: map[custody.Kind]credentialKind{
			custody.KindInferenceProvider:   providerCredentials{target},
			custody.KindAgentSecret:         newAgentSecrets(cfg),
			custody.KindMCPConnection:       &mcpCredentials{target.Target},
			custody.KindGuardrailConnection: guardrailCredentials{&guardrailServer{scopedTarget: target}},
		},
	}
}

// Recipient returns the current encryption key and publishes its fingerprint
// in the cluster, where an administrator can compare it.
func (c *credentialServer) Recipient(ctx context.Context, req *runtimepb.RecipientRequest) (*runtimepb.RecipientKey, error) {
	installation, err := c.installation(ctx)
	if err != nil {
		return nil, err
	}
	key, held, err := c.keys.Ensure(ctx, installation.Spec.Identity.InstallationID, req.GetReplace())
	if errors.Is(err, custody.ErrKeyUnavailable) {
		return nil, status.Error(codes.FailedPrecondition, "This cluster offers no encryption key")
	}
	if err != nil {
		return nil, unknownOutcome(ctx, "read recipient key", err)
	}
	if installation.Status.EncryptionKey != key.KeyID {
		before := installation.DeepCopy()
		installation.Status.EncryptionKey = key.KeyID
		if err := c.client.Status().Patch(ctx, installation, client.MergeFrom(before)); err != nil {
			return nil, unknownOutcome(ctx, "publish recipient key fingerprint", err)
		}
	}
	public, err := key.MarshalJSON()
	if err != nil {
		return nil, unknownOutcome(ctx, "encode recipient key", err)
	}
	return &runtimepb.RecipientKey{KeyId: key.KeyID, PublicKey: public, HeldKeyIds: held}, nil
}

// ProveRecipient answers a challenge that only this cluster's key can read.
func (c *credentialServer) ProveRecipient(ctx context.Context, req *runtimepb.ProveRecipientRequest) (*runtimepb.RecipientProof, error) {
	installation, err := c.installation(ctx)
	if err != nil {
		return nil, err
	}
	identity := installation.Spec.Identity
	id, err := parseUUID(identity.InstallationID)
	if err != nil {
		return nil, err
	}
	nonce, err := c.keys.Prove(ctx, identity.OrganizationID, id, req.GetKeyId(), req.GetChallenge())
	if errors.Is(err, custody.ErrInvalidEnvelope) || errors.Is(err, custody.ErrKeyUnavailable) {
		return nil, status.Error(codes.FailedPrecondition, "This cluster cannot answer the challenge")
	}
	if err != nil {
		return nil, unknownOutcome(ctx, "answer recipient challenge", err)
	}
	return &runtimepb.RecipientProof{Nonce: nonce}, nil
}

// RetireRecipient destroys a private key that no submission needs.
func (c *credentialServer) RetireRecipient(ctx context.Context, req *runtimepb.RetireRecipientRequest) (*runtimepb.RetireRecipientResponse, error) {
	if err := c.keys.Retire(ctx, req.GetKeyId()); err != nil {
		return nil, unknownOutcome(ctx, "retire recipient key", err)
	}
	return &runtimepb.RetireRecipientResponse{}, nil
}

// Accept stores an encrypted credential with its receipt.
func (c *credentialServer) Accept(stream grpc.ClientStreamingServer[runtimepb.AcceptCredentialRequest, runtimepb.CredentialDecision]) error {
	ctx := stream.Context()
	var submission custody.Submission
	var envelope []byte
	for {
		part, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if len(part.GetIntent()) > 0 {
			if submission.Descriptor != nil {
				return status.Error(codes.InvalidArgument, "the descriptor was sent twice")
			}
			submission.Descriptor = part.Intent
		}
		if len(envelope)+len(part.GetEnvelope()) > custody.MaxEnvelope {
			return status.Error(codes.InvalidArgument, "the encrypted credential is too large")
		}
		envelope = append(envelope, part.GetEnvelope()...)
	}
	submission.Envelope = string(envelope)

	d, kind, prefix, err := c.resolve(ctx, submission.Descriptor)
	if err != nil {
		return err
	}
	receipt, err := c.store.Accept(ctx, prefix, submission, func(credential jsontext.Value) (map[string]any, error) {
		return kind.record(ctx, d, credential)
	})
	if refused, ok := refusalOf(err); ok {
		return stream.SendAndClose(&runtimepb.CredentialDecision{Refusal: refused})
	}
	if err != nil {
		return unknownOutcome(ctx, "accept credential", err)
	}
	raw, err := jsonv2.Marshal(receipt)
	if err != nil {
		return unknownOutcome(ctx, "encode credential receipt", err)
	}
	return stream.SendAndClose(&runtimepb.CredentialDecision{Receipt: raw})
}

// Activate switches a resource to a stored credential.
func (c *credentialServer) Activate(ctx context.Context, req *runtimepb.CredentialRequest) (*runtimepb.CredentialActivation, error) {
	d, kind, prefix, err := c.resolve(ctx, req.GetIntent())
	if err != nil {
		return nil, err
	}
	err = kind.activate(ctx, d, func() error {
		err := c.store.Usable(ctx, prefix, d.Operation)
		if errors.Is(err, custody.ErrRetired) {
			return errConflict
		}
		return err
	})
	if refused, ok := refusalOf(err); ok {
		return &runtimepb.CredentialActivation{Refusal: refused}, nil
	}
	if err != nil {
		return nil, unknownOutcome(ctx, "activate credential", err)
	}
	return &runtimepb.CredentialActivation{}, nil
}

// Close decides that a credential will never be used, unless it already is.
func (c *credentialServer) Close(ctx context.Context, req *runtimepb.CredentialRequest) (*runtimepb.CredentialClosure, error) {
	d, kind, prefix, err := c.resolve(ctx, req.GetIntent())
	if err != nil {
		return nil, err
	}
	receipt, err := c.store.Close(ctx, prefix, req.GetIntent(), req.GetEnvelopeSha256())
	if err != nil {
		return nil, unknownOutcome(ctx, "close credential", err)
	}
	raw, err := jsonv2.Marshal(receipt)
	if err != nil {
		return nil, unknownOutcome(ctx, "encode credential receipt", err)
	}
	active, err := kind.fence(ctx, d)
	if err != nil {
		return nil, unknownOutcome(ctx, "fence credential activation", err)
	}
	if active {
		return &runtimepb.CredentialClosure{Receipt: raw, Active: true}, nil
	}
	if err := c.store.Retire(ctx, prefix, d.Operation); err != nil {
		return nil, unknownOutcome(ctx, "retire closed credential", err)
	}
	return &runtimepb.CredentialClosure{Receipt: raw}, nil
}

// Remove deletes a resource. Its controller retires the stored credentials.
func (c *credentialServer) Remove(ctx context.Context, req *runtimepb.CredentialRequest) (*runtimepb.CredentialRemoval, error) {
	d, kind, _, err := c.resolve(ctx, req.GetIntent())
	if err != nil {
		return nil, err
	}
	complete, err := kind.remove(ctx, d)
	if err != nil {
		return nil, unknownOutcome(ctx, "remove credential", err)
	}
	return &runtimepb.CredentialRemoval{Complete: complete}, nil
}

// resolve checks that a descriptor was issued for this installation.
func (c *credentialServer) resolve(ctx context.Context, raw []byte) (custody.Descriptor, credentialKind, string, error) {
	d, err := custody.ParseDescriptor(raw)
	if err != nil {
		return d, nil, "", status.Error(codes.InvalidArgument, "the credential descriptor is invalid")
	}
	installation, err := c.installation(ctx)
	if err != nil {
		return d, nil, "", err
	}
	identity := installation.Spec.Identity
	if d.Organization != identity.OrganizationID || d.Installation.String() != identity.InstallationID {
		return d, nil, "", status.Error(codes.PermissionDenied, "the credential belongs to another installation")
	}
	kind, ok := c.kinds[d.Kind]
	if !ok {
		return d, nil, "", status.Error(codes.Unimplemented, "this worker does not support the credential's resource")
	}
	prefix, err := kind.prefix(d)
	if err != nil {
		return d, nil, "", status.Error(codes.InvalidArgument, "the credential descriptor is invalid")
	}
	return d, kind, prefix, nil
}

func (c *credentialServer) installation(ctx context.Context) (*agentzv1alpha1.Installation, error) {
	installation := &agentzv1alpha1.Installation{}
	err := c.reader.Get(ctx, client.ObjectKey{Name: agentzv1alpha1.InstallationName}, installation)
	if err != nil {
		return nil, unknownOutcome(ctx, "read installation", err)
	}
	if installation.Spec.Identity == nil {
		return nil, status.Error(codes.FailedPrecondition, "the cluster has not joined AgentZ")
	}
	return installation, nil
}

func refusalOf(err error) (runtimepb.CredentialRefusal, bool) {
	if refused, ok := errors.AsType[refusal](err); ok {
		return runtimepb.CredentialRefusal(refused), true
	}
	switch {
	case errors.Is(err, custody.ErrInvalidEnvelope):
		return runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_INVALID_ENVELOPE, true
	case errors.Is(err, custody.ErrKeyUnavailable):
		return runtimepb.CredentialRefusal_CREDENTIAL_REFUSAL_KEY_UNAVAILABLE, true
	}
	return 0, false
}

// unknownOutcome logs err in the cluster and tells the control plane to repeat
// the call. Errors never carry a decrypted value.
func unknownOutcome(ctx context.Context, action string, err error) error {
	if _, ok := status.FromError(err); ok {
		return err
	}
	slog.ErrorContext(ctx, action, storageFailure(err))
	return status.Error(codes.Unavailable, "The cluster could not complete the request")
}

// storageFailure describes err without OpenBao's text, which can echo request
// data.
func storageFailure(err error) slog.Attr {
	if response, ok := errors.AsType[*baoapi.ResponseError](err); ok {
		return slog.Int("openbao_status", response.StatusCode)
	}
	return slog.Any("err", err)
}
