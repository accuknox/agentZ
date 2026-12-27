// Package custody encrypts credentials for one installation and keeps the
// evidence of which ones that installation stored.
package custody

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"strings"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/types"
)

// MaxEnvelope bounds one encrypted credential. It holds every documented
// credential field and stays within OpenBao's default 1 MiB entry size once
// decrypted.
const MaxEnvelope = 1 << 20

const (
	credentialType = "agentz-credential-v1+jwe"
	challengeType  = "agentz-recipient-challenge-v1+jwe"
	keyBits        = 3072
)

// ErrInvalidEnvelope hides why an envelope was refused, so a sender learns
// nothing about its contents or the key.
var ErrInvalidEnvelope = errors.New("the encrypted credential is invalid")

// Kind names the type of resource that uses a credential.
type Kind string

const (
	// KindInferenceProvider authenticates one upstream model provider.
	KindInferenceProvider Kind = "inference_provider"

	// KindAgentSecret is a secret injected into one Agent's requests.
	KindAgentSecret Kind = "agent_secret"
	// KindMCPConnection authenticates requests to an MCP server.
	KindMCPConnection Kind = "mcp_connection"
	// KindGuardrailConnection authenticates requests to a guardrail detector.
	KindGuardrailConnection Kind = "guardrail_connection"
)

// Purpose says whether a credential is a resource's first.
type Purpose string

const (
	// PurposeCreate binds the first credential of a new resource.
	PurposeCreate Purpose = "create"
	// PurposeReplace supersedes the revision named by ExpectedRevision.
	PurposeReplace Purpose = "replace"
)

// Resource is the exact object a credential belongs to.
type Resource struct {
	ID  uuid.UUID `json:"id"`
	UID types.UID `json:"uid"`
}

// Binding ties one credential to everything that may use it. Its operation ID
// is also the credential's revision.
type Binding struct {
	Operation        uuid.UUID `json:"operation"`
	Actor            string    `json:"actor"`
	Organization     string    `json:"organization"`
	Workspace        string    `json:"workspace,omitzero"`
	Installation     uuid.UUID `json:"installation"`
	Kind             Kind      `json:"kind"`
	Purpose          Purpose   `json:"purpose"`
	Resource         Resource  `json:"resource"`
	ExpectedRevision uuid.UUID `json:"expected_revision,omitzero"`
	KeyID            string    `json:"key_id"`
}

// Descriptor is the public part of a credential submission. Its encoding is
// authenticated, so keep the exact bytes and never encode it again.
type Descriptor struct {
	Binding
	// Configuration holds the public settings of the resource's kind.
	Configuration jsontext.Value `json:"configuration"`
}

// ParseDescriptor strictly decodes descriptor bytes.
func ParseDescriptor(raw []byte) (Descriptor, error) {
	var d Descriptor
	if err := jsonv2.Unmarshal(raw, &d, jsonv2.RejectUnknownMembers(true)); err != nil {
		return Descriptor{}, fmt.Errorf("decode credential descriptor: %w", err)
	}
	return d, nil
}

type payload struct {
	Descriptor []byte         `json:"descriptor"`
	Credential jsontext.Value `json:"credential"`
}

// Seal encrypts a credential for the installation that holds key.
func Seal(key jose.JSONWebKey, descriptor []byte, credential any) (string, error) {
	value, err := jsonv2.Marshal(credential)
	if err != nil {
		return "", fmt.Errorf("encode credential: %w", err)
	}
	plaintext, err := jsonv2.Marshal(payload{Descriptor: descriptor, Credential: value})
	if err != nil {
		return "", fmt.Errorf("encode credential submission: %w", err)
	}
	return encrypt(key, credentialType, plaintext)
}

func open(key *rsa.PrivateKey, envelope string, descriptor []byte) (jsontext.Value, error) {
	plaintext, err := decrypt(key, credentialType, envelope)
	if err != nil {
		return nil, err
	}
	var sealed payload
	if err := jsonv2.Unmarshal(plaintext, &sealed, jsonv2.RejectUnknownMembers(true)); err != nil {
		return nil, ErrInvalidEnvelope
	}
	if !bytes.Equal(sealed.Descriptor, descriptor) {
		return nil, ErrInvalidEnvelope
	}
	return sealed.Credential, nil
}

// PublicKey decodes and verifies a recipient key named by its thumbprint.
func PublicKey(raw []byte, keyID string) (jose.JSONWebKey, error) {
	var key jose.JSONWebKey
	if err := key.UnmarshalJSON(raw); err != nil {
		return key, fmt.Errorf("decode recipient key: %w", err)
	}
	public, ok := key.Key.(*rsa.PublicKey)
	if !ok || public.N.BitLen() != keyBits {
		return key, fmt.Errorf("recipient key must be a public %d-bit RSA key", keyBits)
	}
	if key.Algorithm != string(jose.RSA_OAEP_256) || key.Use != "enc" {
		return key, errors.New("recipient key must be for RSA-OAEP-256 encryption")
	}
	id, err := thumbprint(key)
	if err != nil {
		return key, err
	}
	if id != keyID || key.KeyID != keyID {
		return key, errors.New("recipient key does not match its ID")
	}
	return key, nil
}

func publicKey(private *rsa.PrivateKey) (jose.JSONWebKey, error) {
	key := jose.JSONWebKey{
		Key:       private.Public(),
		Algorithm: string(jose.RSA_OAEP_256),
		Use:       "enc",
	}
	id, err := thumbprint(key)
	key.KeyID = id
	return key, err
}

func thumbprint(key jose.JSONWebKey) (string, error) {
	sum, err := key.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", fmt.Errorf("fingerprint recipient key: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(sum), nil
}

func encrypt(key jose.JSONWebKey, typ jose.ContentType, plaintext []byte) (string, error) {
	options := (&jose.EncrypterOptions{}).WithType(typ)
	encrypter, err := jose.NewEncrypter(jose.A256GCM, jose.Recipient{Algorithm: jose.RSA_OAEP_256, Key: key}, options)
	if err != nil {
		return "", fmt.Errorf("prepare encryption: %w", err)
	}
	object, err := encrypter.Encrypt(plaintext)
	if err != nil {
		return "", fmt.Errorf("encrypt: %w", err)
	}
	envelope, err := object.CompactSerialize()
	if err != nil {
		return "", fmt.Errorf("encode encrypted value: %w", err)
	}
	if len(envelope) > MaxEnvelope {
		return "", fmt.Errorf("the encrypted value exceeds %d bytes", MaxEnvelope)
	}
	return envelope, nil
}

type protectedHeader struct {
	Algorithm string `json:"alg"`
	Encoding  string `json:"enc"`
	KeyID     string `json:"kid"`
	Type      string `json:"typ"`
}

func decrypt(key *rsa.PrivateKey, typ, envelope string) ([]byte, error) {
	if len(envelope) > MaxEnvelope {
		return nil, ErrInvalidEnvelope
	}
	public, err := publicKey(key)
	if err != nil {
		return nil, err
	}
	encoded, _, _ := strings.Cut(envelope, ".")
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, ErrInvalidEnvelope
	}
	// The library ignores header fields it does not know, such as remote keys.
	var header protectedHeader
	if err := jsonv2.Unmarshal(raw, &header, jsonv2.RejectUnknownMembers(true)); err != nil {
		return nil, ErrInvalidEnvelope
	}
	want := protectedHeader{
		Algorithm: string(jose.RSA_OAEP_256),
		Encoding:  string(jose.A256GCM),
		KeyID:     public.KeyID,
		Type:      typ,
	}
	if header != want {
		return nil, ErrInvalidEnvelope
	}
	object, err := jose.ParseEncryptedCompact(envelope, []jose.KeyAlgorithm{jose.RSA_OAEP_256}, []jose.ContentEncryption{jose.A256GCM})
	if err != nil {
		return nil, ErrInvalidEnvelope
	}
	plaintext, err := object.Decrypt(key)
	if err != nil {
		return nil, ErrInvalidEnvelope
	}
	return plaintext, nil
}
