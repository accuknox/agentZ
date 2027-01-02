package custody

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	baoapi "github.com/openbao/openbao/api/v2"
)

const recipientKeyPath = "recipient-keys/"

// ErrKeyUnavailable means this installation no longer holds a private key, so
// credentials encrypted for it can never be read.
var ErrKeyUnavailable = errors.New("the encryption key is no longer available")

// Challenge asks an installation to prove that it holds a recipient key.
type Challenge struct {
	Organization string    `json:"organization"`
	Installation uuid.UUID `json:"installation"`
	KeyID        string    `json:"key_id"`
	Nonce        string    `json:"nonce"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// NewChallenge returns a challenge and its encryption for key. Use it once.
func NewChallenge(key jose.JSONWebKey, organization string, installation uuid.UUID, lifetime time.Duration) (Challenge, string, error) {
	challenge := Challenge{
		Organization: organization,
		Installation: installation,
		KeyID:        key.KeyID,
		Nonce:        rand.Text(),
		ExpiresAt:    time.Now().Add(lifetime).UTC(),
	}
	plaintext, err := jsonv2.Marshal(challenge)
	if err != nil {
		return Challenge{}, "", fmt.Errorf("encode recipient challenge: %w", err)
	}
	envelope, err := encrypt(key, challengeType, plaintext)
	return challenge, envelope, err
}

// Answered reports whether nonce proves possession in time.
func (c Challenge) Answered(nonce string) bool {
	return time.Now().Before(c.ExpiresAt) && subtle.ConstantTimeCompare([]byte(nonce), []byte(c.Nonce)) == 1
}

// Keyring holds an installation's private recipient keys in OpenBao. Each
// generation has its own create-only path.
type Keyring struct {
	kv *baoapi.KVv2
}

// NewKeyring returns the keyring stored in kv.
func NewKeyring(kv *baoapi.KVv2) *Keyring { return &Keyring{kv: kv} }

type storedKey struct {
	generation int
	version    int
	id         string
	// private is nil once the key is retired.
	private *rsa.PrivateKey
	// closed names the installation that ended with this record, which never
	// held a key.
	closed string
}

// Ensure returns the newest key, creating the first one. A newer key replaces
// the one named by replace, unless that already happened. Also returned are
// the IDs of every key that can still decrypt. A closed installation gets
// ErrKeyUnavailable.
func (k *Keyring) Ensure(ctx context.Context, installation, replace string) (jose.JSONWebKey, []string, error) {
	keys, err := k.list(ctx)
	if err != nil {
		return jose.JSONWebKey{}, nil, err
	}
	closed := slices.ContainsFunc(keys, func(key storedKey) bool { return key.closed == installation })
	if closed {
		return jose.JSONWebKey{}, nil, ErrKeyUnavailable
	}
	last := len(keys) - 1
	if last < 0 || keys[last].private == nil || keys[last].id == replace {
		created, err := k.create(ctx, len(keys)+1)
		if err != nil {
			return jose.JSONWebKey{}, nil, err
		}
		keys = append(keys, created)
		last++
	}
	if keys[last].private == nil {
		return jose.JSONWebKey{}, nil, ErrKeyUnavailable
	}
	var held []string
	for _, key := range keys {
		if key.private != nil {
			held = append(held, key.id)
		}
	}
	public, err := publicKey(keys[last].private)
	return public, held, err
}

// Prove decrypts a challenge addressed to this installation.
func (k *Keyring) Prove(ctx context.Context, organization string, installation uuid.UUID, keyID, envelope string) (string, error) {
	key, err := k.find(ctx, keyID)
	if err != nil {
		return "", err
	}
	plaintext, err := decrypt(key.private, challengeType, envelope)
	if err != nil {
		return "", err
	}
	var challenge Challenge
	err = jsonv2.Unmarshal(plaintext, &challenge, jsonv2.RejectUnknownMembers(true))
	if err != nil {
		return "", ErrInvalidEnvelope
	}
	addressed := challenge.Organization == organization && challenge.Installation == installation && challenge.KeyID == keyID
	if !addressed || time.Now().After(challenge.ExpiresAt) {
		return "", ErrInvalidEnvelope
	}
	return challenge.Nonce, nil
}

// Retire destroys a private key. Credentials already accepted stay usable.
func (k *Keyring) Retire(ctx context.Context, keyID string) error {
	key, err := k.find(ctx, keyID)
	if errors.Is(err, ErrKeyUnavailable) {
		return nil
	}
	if err != nil {
		return err
	}
	return k.destroy(ctx, key)
}

// Close destroys every private key of an installation that is being removed.
// It also takes the next generation, which a delayed Ensure would need to
// create another key. A later installation continues after that record.
func (k *Keyring) Close(ctx context.Context, installation string) error {
	for {
		keys, err := k.list(ctx)
		if err != nil {
			return err
		}
		for _, key := range keys {
			if key.closed == installation {
				return nil
			}
			if err := k.destroy(ctx, key); err != nil {
				return err
			}
		}
		// A concurrent Ensure may take this generation first, so look again.
		marker := map[string]any{"key_id": "", "closed": installation}
		if _, err := k.add(ctx, len(keys)+1, marker); err != nil {
			return err
		}
	}
}

// destroy also finishes a retirement that stopped before destroying the key.
func (k *Keyring) destroy(ctx context.Context, key storedKey) error {
	path, version := recipientKeyPath+strconv.Itoa(key.generation), key.version
	if key.private != nil {
		// The empty record keeps the generation taken.
		written, err := k.kv.Put(ctx, path, map[string]any{"key_id": key.id}, baoapi.WithCheckAndSet(version))
		if err != nil {
			return fmt.Errorf("retire recipient key: %w", err)
		}
		version = written.VersionMetadata.Version
	}
	return destroyBefore(ctx, k.kv, path, version)
}

func (k *Keyring) find(ctx context.Context, keyID string) (storedKey, error) {
	keys, err := k.list(ctx)
	if err != nil {
		return storedKey{}, err
	}
	for _, key := range keys {
		if key.id != keyID {
			continue
		}
		if key.private == nil {
			if err := k.destroy(ctx, key); err != nil {
				return storedKey{}, err
			}
			return storedKey{}, ErrKeyUnavailable
		}
		return key, nil
	}
	return storedKey{}, ErrKeyUnavailable
}

func (k *Keyring) list(ctx context.Context) ([]storedKey, error) {
	var keys []storedKey
	for generation := 1; ; generation++ {
		key, err := k.read(ctx, generation)
		if errors.Is(err, baoapi.ErrSecretNotFound) {
			return keys, nil
		}
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
}

func (k *Keyring) read(ctx context.Context, generation int) (storedKey, error) {
	secret, err := k.kv.Get(ctx, recipientKeyPath+strconv.Itoa(generation))
	if err != nil {
		return storedKey{}, fmt.Errorf("read recipient key: %w", err)
	}
	id, ok := secret.Data["key_id"].(string)
	if !ok || secret.VersionMetadata == nil {
		return storedKey{}, fmt.Errorf("recipient key generation %d is damaged", generation)
	}
	key := storedKey{
		generation: generation,
		version:    secret.VersionMetadata.Version,
		id:         id,
	}
	key.closed, _ = secret.Data["closed"].(string)
	encoded, ok := secret.Data["pkcs8"].(string)
	if !ok {
		return key, nil
	}
	der, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return storedKey{}, fmt.Errorf("recipient key generation %d is damaged", generation)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return storedKey{}, fmt.Errorf("recipient key generation %d is damaged", generation)
	}
	if key.private, ok = parsed.(*rsa.PrivateKey); !ok {
		return storedKey{}, fmt.Errorf("recipient key generation %d is damaged", generation)
	}
	return key, nil
}

func (k *Keyring) create(ctx context.Context, generation int) (storedKey, error) {
	private, err := rsa.GenerateKey(rand.Reader, keyBits)
	if err != nil {
		return storedKey{}, fmt.Errorf("generate recipient key: %w", err)
	}
	public, err := publicKey(private)
	if err != nil {
		return storedKey{}, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		return storedKey{}, fmt.Errorf("encode recipient key: %w", err)
	}
	return k.add(ctx, generation, map[string]any{
		"key_id": public.KeyID,
		"pkcs8":  base64.StdEncoding.EncodeToString(der),
	})
}

// add writes a generation unless it is taken, and returns what it holds.
func (k *Keyring) add(ctx context.Context, generation int, record map[string]any) (storedKey, error) {
	_, writeErr := k.kv.Put(ctx, recipientKeyPath+strconv.Itoa(generation), record, baoapi.WithCheckAndSet(0))
	// Another process may have won, or the reply to this write may be lost.
	key, err := k.read(ctx, generation)
	if err != nil {
		return storedKey{}, errors.Join(writeErr, err)
	}
	return key, nil
}
