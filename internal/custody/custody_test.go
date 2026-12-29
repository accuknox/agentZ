package custody_test

import (
	"encoding/base64"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	baoapi "github.com/openbao/openbao/api/v2"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/custody/custodytest"
)

const marker = "synthetic-marker-7f3a"

type installation struct {
	bao   *custodytest.OpenBao
	kv    *baoapi.KVv2
	keys  *custody.Keyring
	store *custody.Store
	key   jose.JSONWebKey
}

func newInstallation(t *testing.T) *installation {
	t.Helper()
	bao, kv := custodytest.New(t)
	keys := custody.NewKeyring(kv)
	key, _, err := keys.Ensure(t.Context(), "here", "")
	if err != nil {
		t.Fatal(err)
	}
	return &installation{
		bao:   bao,
		kv:    kv,
		keys:  keys,
		store: custody.NewStore(kv, keys),
		key:   key,
	}
}

func (i *installation) seal(t *testing.T, change func(*custody.Descriptor)) (custody.Descriptor, custody.Submission) {
	t.Helper()
	d := custody.Descriptor{
		Binding: custody.Binding{
			Operation:    uuid.New(),
			Actor:        "user-1",
			Organization: "org-1",
			Workspace:    "ws-1",
			Installation: uuid.New(),
			Kind:         custody.KindAgentSecret,
			Purpose:      custody.PurposeCreate,
			Resource:     custody.Resource{ID: uuid.New(), UID: "uid-1"},
			KeyID:        i.key.KeyID,
		},
		Configuration: jsontext.Value(`{"key":"API_KEY"}`),
	}
	if change != nil {
		change(&d)
	}
	raw, err := jsonv2.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := custody.Seal(i.key, raw, map[string]string{"value": marker})
	if err != nil {
		t.Fatal(err)
	}
	return d, custody.Submission{Descriptor: raw, Envelope: envelope}
}

type storedCredential struct {
	Value string `json:"value"`
}

func record(credential jsontext.Value) (map[string]any, error) {
	var value storedCredential
	err := jsonv2.Unmarshal(credential, &value)
	return map[string]any{"value": value.Value}, err
}

// TestAcceptIsDecidedOnce repeats a delivery after its reply, and then the
// recipient key, were lost.
func TestAcceptIsDecidedOnce(t *testing.T) {
	t.Parallel()
	i := newInstallation(t)
	d, submission := i.seal(t, nil)

	i.bao.After = func(r *http.Request) error {
		if r.Method == http.MethodPut || r.Method == http.MethodPost {
			return custodytest.ErrLost
		}
		return nil
	}
	first, err := i.store.Accept(t.Context(), "ns/secret", submission, record)
	if err != nil || first.Outcome != custody.OutcomeAccepted {
		t.Fatalf("accept with a lost reply = %+v, %v", first, err)
	}
	i.bao.After = nil
	if err := i.keys.Retire(t.Context(), i.key.KeyID); err != nil {
		t.Fatal(err)
	}
	second, err := i.store.Accept(t.Context(), "ns/secret", submission, record)
	if err != nil || second != first {
		t.Fatalf("repeated accept = %+v, %v, want %+v", second, err, first)
	}
	digest := custody.Digest([]byte(submission.Envelope))
	if !second.Proves(d.Binding, submission.Descriptor, digest) {
		t.Fatal("receipt does not prove its own submission")
	}

	other := submission
	other.Envelope, err = custody.Seal(i.key, submission.Descriptor, map[string]string{"value": "changed"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = i.store.Accept(t.Context(), "ns/secret", other, record)
	if !errors.Is(err, custody.ErrMismatch) {
		t.Fatalf("changed submission = %v, want ErrMismatch", err)
	}
	if err := i.store.Usable(t.Context(), "ns/secret", d.Operation); err != nil {
		t.Fatal(err)
	}
}

// TestUnknownOutcomeIsNotRejection fails the write and the read that follows.
func TestUnknownOutcomeIsNotRejection(t *testing.T) {
	t.Parallel()
	i := newInstallation(t)
	_, submission := i.seal(t, nil)
	var written bool
	i.bao.After = func(r *http.Request) error {
		written = written || r.Method != http.MethodGet
		if written {
			return custodytest.ErrLost
		}
		return nil
	}
	if _, err := i.store.Accept(t.Context(), "ns/secret", submission, record); err == nil {
		t.Fatal("an unknown outcome was reported as decided")
	}
	i.bao.After = nil
	receipt, err := i.store.Close(t.Context(), "ns/secret", submission.Descriptor, custody.Digest([]byte(submission.Envelope)))
	if err != nil || receipt.Outcome != custody.OutcomeAccepted {
		t.Fatalf("close after an unseen acceptance = %+v, %v", receipt, err)
	}
}

// TestCloseRacesAccept runs both decisions at once. Each caller must see the
// same winner, and a closed revision must never hold the secret.
func TestCloseRacesAccept(t *testing.T) {
	t.Parallel()
	i := newInstallation(t)
	for range 20 {
		_, submission := i.seal(t, nil)
		digest := custody.Digest([]byte(submission.Envelope))
		var accepted, closed custody.Receipt
		var acceptErr, closeErr error
		var race sync.WaitGroup
		race.Go(func() { accepted, acceptErr = i.store.Accept(t.Context(), "ns/secret", submission, record) })
		race.Go(func() { closed, closeErr = i.store.Close(t.Context(), "ns/secret", submission.Descriptor, digest) })
		race.Wait()
		if acceptErr != nil || closeErr != nil {
			t.Fatal(acceptErr, closeErr)
		}
		if accepted.Outcome != closed.Outcome {
			t.Fatalf("accept saw %q, close saw %q", accepted.Outcome, closed.Outcome)
		}
	}
	_, submission := i.seal(t, nil)
	if _, err := i.store.Close(t.Context(), "ns/closed", submission.Descriptor, ""); err != nil {
		t.Fatal(err)
	}
	late, err := i.store.Accept(t.Context(), "ns/closed", submission, record)
	if err != nil || late.Outcome != custody.OutcomeClosed {
		t.Fatalf("late delivery = %+v, %v", late, err)
	}
}

// TestRetireKeepsEvidence removes every copy of the secret and still fences a
// delayed delivery, including when the first attempt stops halfway.
func TestRetireKeepsEvidence(t *testing.T) {
	t.Parallel()
	i := newInstallation(t)
	d, submission := i.seal(t, nil)
	if _, err := i.store.Accept(t.Context(), "ns/secret", submission, record); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(i.bao.Dump(), marker) {
		t.Fatal("the credential was not stored")
	}
	i.bao.Before = func(r *http.Request) error {
		if strings.Contains(r.URL.Path, "/destroy/") {
			return custodytest.ErrLost
		}
		return nil
	}
	if err := i.store.Retire(t.Context(), "ns/secret", d.Operation); err == nil {
		t.Fatal("retirement succeeded without destroying the secret")
	}
	i.bao.Before = nil
	if err := i.store.Retire(t.Context(), "ns/secret", d.Operation); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(i.bao.Dump(), marker) {
		t.Fatal("a retired secret can still be read")
	}
	if _, err := i.store.Accept(t.Context(), "ns/secret", submission, record); err != nil {
		t.Fatal(err)
	}
	err := i.store.Usable(t.Context(), "ns/secret", d.Operation)
	if !errors.Is(err, custody.ErrRetired) {
		t.Fatalf("replayed retired revision = %v, want ErrRetired", err)
	}
	if strings.Contains(i.bao.Dump(), marker) {
		t.Fatal("a replay restored the secret")
	}
}

// TestControllerRetirementKeepsTheDecision repeats a cancellation for a value
// that a controller has since retired without reading it.
func TestControllerRetirementKeepsTheDecision(t *testing.T) {
	t.Parallel()
	i := newInstallation(t)
	d, submission := i.seal(t, nil)
	if _, err := i.store.Accept(t.Context(), "ns/secret", submission, record); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		err := custody.Retire(t.Context(), i.kv, custody.RevisionPath("ns/secret", d.Operation))
		if err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(i.bao.Dump(), marker) {
		t.Fatal("a retired secret can still be read")
	}
	digest := custody.Digest([]byte(submission.Envelope))
	receipt, err := i.store.Close(t.Context(), "ns/secret", submission.Descriptor, digest)
	if err != nil || receipt.Outcome != custody.OutcomeAccepted {
		t.Fatalf("close = %+v, %v", receipt, err)
	}
	if !receipt.Proves(d.Binding, submission.Descriptor, digest) {
		t.Fatal("the receipt does not prove the submission")
	}
	err = i.store.Usable(t.Context(), "ns/secret", d.Operation)
	if !errors.Is(err, custody.ErrRetired) {
		t.Fatalf("usable = %v, want ErrRetired", err)
	}
}

func TestRefusedEnvelopes(t *testing.T) {
	t.Parallel()
	i := newInstallation(t)
	other := newInstallation(t)
	_, valid := i.seal(t, nil)
	_, foreign := other.seal(t, func(d *custody.Descriptor) { d.KeyID = i.key.KeyID })
	changed, _ := i.seal(t, nil)
	changed.Configuration = jsontext.Value(`{"key":"OTHER"}`)
	changedRaw, err := jsonv2.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	header, rest, _ := strings.Cut(valid.Envelope, ".")
	rawHeader, err := base64.RawURLEncoding.DecodeString(header)
	if err != nil {
		t.Fatal(err)
	}
	reheader := func(change string) string {
		altered := strings.Replace(string(rawHeader), "{", "{"+change+",", 1)
		return base64.RawURLEncoding.EncodeToString([]byte(altered)) + "." + rest
	}
	submissions := map[string]custody.Submission{
		"changed destination": {Descriptor: changedRaw, Envelope: valid.Envelope},
		"another key":         foreign,
		"remote key": {
			Descriptor: valid.Descriptor,
			Envelope:   reheader(`"jku":"https://attacker.invalid"`),
		},
		"compression":      {Descriptor: valid.Descriptor, Envelope: reheader(`"zip":"DEF"`)},
		"duplicate header": {Descriptor: valid.Descriptor, Envelope: reheader(`"alg":"RSA-OAEP-256"`)},
		"truncated":        {Descriptor: valid.Descriptor, Envelope: valid.Envelope[:len(valid.Envelope)-8]},
		"plaintext":        {Descriptor: valid.Descriptor, Envelope: marker},
		"oversized": {
			Descriptor: valid.Descriptor,
			Envelope:   strings.Repeat("a", custody.MaxEnvelope+1),
		},
		"duplicate field": {
			Descriptor: []byte(strings.Replace(string(valid.Descriptor), "{", `{"actor":"user-2",`, 1)),
			Envelope:   valid.Envelope,
		},
	}
	for name, submission := range submissions {
		t.Run(name, func(t *testing.T) {
			_, err := i.store.Accept(t.Context(), "ns/refused", submission, record)
			refused := errors.Is(err, custody.ErrInvalidEnvelope)
			if !refused || strings.Contains(err.Error(), marker) {
				t.Fatalf("accept = %v, want ErrInvalidEnvelope", err)
			}
		})
	}
	if strings.Contains(i.bao.Dump(), "ns/refused") {
		t.Fatal("a refused envelope left a record")
	}
}

// TestRecipientKeyReplacement keeps the old key readable until it is retired
// and never replaces a key twice for one request.
func TestRecipientKeyReplacement(t *testing.T) {
	t.Parallel()
	i := newInstallation(t)
	_, queued := i.seal(t, nil)

	keys := make([]jose.JSONWebKey, 4)
	var race sync.WaitGroup
	for n := range keys {
		race.Go(func() {
			key, _, err := i.keys.Ensure(t.Context(), "here", i.key.KeyID)
			if err != nil {
				t.Error(err)
			}
			keys[n] = key
		})
	}
	race.Wait()
	next, held, err := i.keys.Ensure(t.Context(), "here", i.key.KeyID)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		if key.KeyID != next.KeyID || key.KeyID == i.key.KeyID {
			t.Fatalf("replacements disagree: %q and %q", key.KeyID, next.KeyID)
		}
	}
	if len(held) != 2 {
		t.Fatalf("installation holds %d keys, want 2", len(held))
	}
	if _, err := i.store.Accept(t.Context(), "ns/secret", queued, record); err != nil {
		t.Fatalf("queued credential for the previous key: %v", err)
	}

	_, lost := i.seal(t, nil)
	if err := i.keys.Retire(t.Context(), i.key.KeyID); err != nil {
		t.Fatal(err)
	}
	_, err = i.store.Accept(t.Context(), "ns/secret", lost, record)
	if !errors.Is(err, custody.ErrKeyUnavailable) {
		t.Fatalf("credential for a retired key = %v, want ErrKeyUnavailable", err)
	}
	current, held, err := i.keys.Ensure(t.Context(), "here", "")
	if err != nil || current.KeyID != next.KeyID || len(held) != 1 {
		t.Fatalf("after retirement: key %q, %d held, %v", current.KeyID, len(held), err)
	}
}

// TestRetireReportsUnfinishedDestruction loses the request that destroys a key
// after its empty record was written.
func TestRetireReportsUnfinishedDestruction(t *testing.T) {
	t.Parallel()
	i := newInstallation(t)
	i.bao.Before = func(r *http.Request) error {
		if strings.Contains(r.URL.Path, "/destroy/") {
			return custodytest.ErrLost
		}
		return nil
	}
	for range 2 {
		if err := i.keys.Retire(t.Context(), i.key.KeyID); !errors.Is(err, custodytest.ErrLost) {
			t.Fatalf("retire = %v while the key is still readable", err)
		}
	}
	i.bao.Before = nil
	if err := i.keys.Retire(t.Context(), i.key.KeyID); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(i.bao.Dump(), "pkcs8") {
		t.Error("the private key is still readable")
	}
}

// TestClosedInstallationGetsNoKey closes an installation while a request for
// another key is in flight, whichever of them takes the next generation.
func TestClosedInstallationGetsNoKey(t *testing.T) {
	t.Parallel()
	// next matches the write that takes the generation both sides want.
	next := func(r *http.Request) bool {
		return r.Method != http.MethodGet && strings.HasSuffix(r.URL.Path, "/data/recipient-keys/2")
	}
	closed := func(t *testing.T, i *installation) {
		t.Helper()
		if err := i.keys.Close(t.Context(), "here"); err != nil {
			t.Fatal(err)
		}
		_, _, err := i.keys.Ensure(t.Context(), "here", "")
		if !errors.Is(err, custody.ErrKeyUnavailable) {
			t.Errorf("key for a closed installation = %v, want ErrKeyUnavailable", err)
		}
		if n := strings.Count(i.bao.Dump(), "pkcs8"); n != 0 {
			t.Errorf("%d private keys are left", n)
		}
	}

	t.Run("closing wins", func(t *testing.T) {
		t.Parallel()
		i := newInstallation(t)
		reached, release := make(chan struct{}), make(chan struct{})
		var delayed atomic.Bool
		i.bao.Before = func(r *http.Request) error {
			if next(r) && delayed.CompareAndSwap(false, true) {
				close(reached)
				<-release
			}
			return nil
		}
		late := make(chan error, 1)
		go func() {
			_, _, err := i.keys.Ensure(t.Context(), "here", i.key.KeyID)
			late <- err
		}()
		<-reached
		err := i.keys.Close(t.Context(), "here")
		close(release)
		if err != nil {
			t.Fatal(err)
		}
		if err := <-late; !errors.Is(err, custody.ErrKeyUnavailable) {
			t.Errorf("delayed key = %v, want ErrKeyUnavailable", err)
		}
		closed(t, i)
	})
	t.Run("the key wins", func(t *testing.T) {
		t.Parallel()
		i := newInstallation(t)
		raced := false
		i.bao.Before = func(r *http.Request) error {
			if !next(r) || raced {
				return nil
			}
			raced = true
			_, _, err := i.keys.Ensure(t.Context(), "here", i.key.KeyID)
			return err
		}
		closed(t, i)
		if !raced {
			t.Error("nothing raced")
		}
	})
	t.Run("interrupted", func(t *testing.T) {
		t.Parallel()
		i := newInstallation(t)
		steps := []string{"/data/recipient-keys/1", "/destroy/recipient-keys/1", "/data/recipient-keys/2"}
		for _, step := range steps {
			i.bao.After = func(r *http.Request) error {
				if r.Method != http.MethodGet && strings.HasSuffix(r.URL.Path, step) {
					i.bao.After = nil
					return custodytest.ErrLost
				}
				return nil
			}
			err := i.keys.Close(t.Context(), "here")
			if err != nil && !errors.Is(err, custodytest.ErrLost) {
				t.Fatal(err)
			}
		}
		closed(t, i)
	})
	t.Run("a later installation", func(t *testing.T) {
		t.Parallel()
		i := newInstallation(t)
		closed(t, i)
		key, held, err := i.keys.Ensure(t.Context(), "later", "")
		if err != nil || key.KeyID == i.key.KeyID || len(held) != 1 {
			t.Fatalf("key = %q, %d held, %v", key.KeyID, len(held), err)
		}
		// Repeated requests of the closed installation change nothing.
		if err := i.keys.Close(t.Context(), "here"); err != nil {
			t.Fatal(err)
		}
		_, _, err = i.keys.Ensure(t.Context(), "here", key.KeyID)
		if !errors.Is(err, custody.ErrKeyUnavailable) {
			t.Errorf("late key = %v, want ErrKeyUnavailable", err)
		}
		same, _, err := i.keys.Ensure(t.Context(), "later", "")
		if err != nil || same.KeyID != key.KeyID {
			t.Errorf("the later installation's key changed: %v", err)
		}
	})
}

func TestProofOfPossession(t *testing.T) {
	t.Parallel()
	i := newInstallation(t)
	id := uuid.New()
	raw, err := i.key.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	key, err := custody.PublicKey(raw, i.key.KeyID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := custody.PublicKey(raw, "another-id"); err == nil {
		t.Fatal("a key was accepted under another ID")
	}
	challenge, sealed, err := custody.NewChallenge(key, "org-1", id, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	nonce, err := i.keys.Prove(t.Context(), "org-1", id, key.KeyID, sealed)
	if err != nil || !challenge.Answered(nonce) || challenge.Answered("guess") {
		t.Fatalf("proof = %q, %v", nonce, err)
	}
	_, err = i.keys.Prove(t.Context(), "org-2", id, key.KeyID, sealed)
	if !errors.Is(err, custody.ErrInvalidEnvelope) {
		t.Fatalf("challenge for another organization = %v", err)
	}
	_, submission := i.seal(t, nil)
	_, err = i.keys.Prove(t.Context(), "org-1", id, key.KeyID, submission.Envelope)
	if !errors.Is(err, custody.ErrInvalidEnvelope) {
		t.Fatalf("a credential was decrypted as a challenge: %v", err)
	}
}
