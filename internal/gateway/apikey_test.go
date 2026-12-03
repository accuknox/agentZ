package gateway

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
)

const (
	testAPIKeyPepper = "test-pepper-0123456789abcdef0123456789"
	testAPIKeySecret = "opk_abc123secret"
	// HMAC-SHA256(testAPIKeyPepper, testAPIKeySecret), base64url without padding.
	testAPIKeyHMACHash   = "KgIqGZubhbwwDDwEPAsAFDEsH9qjMx2CppF7tEef_xA"
	testAPIKeyLegacyHash = "O5THL0dl3NKXWYJu_Z4k9cwbFS3f_RtAJrMG01Sg8B4"
)

func TestHashAPIKey(t *testing.T) {
	if got := hashAPIKey(testAPIKeyPepper, testAPIKeySecret); got != testAPIKeyHMACHash {
		t.Fatalf("hashAPIKey = %q, want %q", got, testAPIKeyHMACHash)
	}
	if got := legacyAPIKeyHash(testAPIKeySecret); got != testAPIKeyLegacyHash {
		t.Fatalf("legacyAPIKeyHash = %q, want %q", got, testAPIKeyLegacyHash)
	}
	if hashAPIKey(testAPIKeyPepper, testAPIKeySecret) == legacyAPIKeyHash(testAPIKeySecret) {
		t.Fatal("peppered hash must differ from the legacy unsalted digest")
	}
	if hashAPIKey("other-pepper-0123456789abcdef012345678", testAPIKeySecret) == testAPIKeyHMACHash {
		t.Fatal("hash must depend on the pepper")
	}
}

type fakeAPIKeyStore struct {
	byHash     map[string]gatewaydb.GatewayGetAPIKeyByHashRow
	lookups    []string
	rehashed   []gatewaydb.GatewayRehashAPIKeyParams
	rehashErr  error
	lookupErr  error
	lookupCall int
}

func (f *fakeAPIKeyStore) GatewayGetAPIKeyByHash(_ context.Context, arg gatewaydb.GatewayGetAPIKeyByHashParams) (gatewaydb.GatewayGetAPIKeyByHashRow, error) {
	f.lookupCall++
	f.lookups = append(f.lookups, arg.Key)
	if f.lookupErr != nil {
		return gatewaydb.GatewayGetAPIKeyByHashRow{}, f.lookupErr
	}
	row, ok := f.byHash[arg.Key]
	if !ok {
		return gatewaydb.GatewayGetAPIKeyByHashRow{}, pgx.ErrNoRows
	}
	return row, nil
}

func (f *fakeAPIKeyStore) GatewayRehashAPIKey(_ context.Context, arg gatewaydb.GatewayRehashAPIKeyParams) error {
	if f.rehashErr != nil {
		return f.rehashErr
	}
	f.rehashed = append(f.rehashed, arg)
	return nil
}

func TestLookupAPIKeyByHashPrefersPepperedHash(t *testing.T) {
	row := gatewaydb.GatewayGetAPIKeyByHashRow{ID: "apikey-1", ReferenceID: "org-1"}
	store := &fakeAPIKeyStore{byHash: map[string]gatewaydb.GatewayGetAPIKeyByHashRow{
		testAPIKeyHMACHash: row,
	}}
	got, err := lookupAPIKeyByHash(context.Background(), store, testAPIKeyPepper, testAPIKeySecret, "webhook")
	if err != nil {
		t.Fatalf("lookupAPIKeyByHash: %v", err)
	}
	if got.ID != row.ID {
		t.Fatalf("got key %q, want %q", got.ID, row.ID)
	}
	if len(store.lookups) != 1 || store.lookups[0] != testAPIKeyHMACHash {
		t.Fatalf("lookups = %v, want only the peppered hash", store.lookups)
	}
	if len(store.rehashed) != 0 {
		t.Fatalf("rehash must not run for peppered keys, got %v", store.rehashed)
	}
}

func TestLookupAPIKeyByHashUpgradesLegacyHash(t *testing.T) {
	row := gatewaydb.GatewayGetAPIKeyByHashRow{ID: "apikey-legacy", ReferenceID: "org-1"}
	store := &fakeAPIKeyStore{byHash: map[string]gatewaydb.GatewayGetAPIKeyByHashRow{
		testAPIKeyLegacyHash: row,
	}}
	got, err := lookupAPIKeyByHash(context.Background(), store, testAPIKeyPepper, testAPIKeySecret, "webhook")
	if err != nil {
		t.Fatalf("lookupAPIKeyByHash: %v", err)
	}
	if got.ID != row.ID {
		t.Fatalf("got key %q, want %q", got.ID, row.ID)
	}
	if len(store.lookups) != 2 || store.lookups[0] != testAPIKeyHMACHash || store.lookups[1] != testAPIKeyLegacyHash {
		t.Fatalf("lookups = %v, want peppered then legacy", store.lookups)
	}
	if len(store.rehashed) != 1 {
		t.Fatalf("rehash calls = %d, want 1", len(store.rehashed))
	}
	rehash := store.rehashed[0]
	if rehash.ID != row.ID || rehash.Key != testAPIKeyHMACHash {
		t.Fatalf("rehash params = %+v, want id %q key %q", rehash, row.ID, testAPIKeyHMACHash)
	}
	if !rehash.UpdatedAt.Valid {
		t.Fatal("rehash must set updated_at")
	}
}

func TestLookupAPIKeyByHashLegacyRehashFailureStillAuthenticates(t *testing.T) {
	row := gatewaydb.GatewayGetAPIKeyByHashRow{ID: "apikey-legacy", ReferenceID: "org-1"}
	store := &fakeAPIKeyStore{
		byHash:    map[string]gatewaydb.GatewayGetAPIKeyByHashRow{testAPIKeyLegacyHash: row},
		rehashErr: errors.New("db write failed"),
	}
	got, err := lookupAPIKeyByHash(context.Background(), store, testAPIKeyPepper, testAPIKeySecret, "webhook")
	if err != nil {
		t.Fatalf("lookupAPIKeyByHash: %v", err)
	}
	if got.ID != row.ID {
		t.Fatalf("got key %q, want %q", got.ID, row.ID)
	}
}

func TestLookupAPIKeyByHashMiss(t *testing.T) {
	store := &fakeAPIKeyStore{byHash: map[string]gatewaydb.GatewayGetAPIKeyByHashRow{}}
	_, err := lookupAPIKeyByHash(context.Background(), store, testAPIKeyPepper, testAPIKeySecret, "webhook")
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("err = %v, want pgx.ErrNoRows", err)
	}
	if len(store.rehashed) != 0 {
		t.Fatal("rehash must not run when no key matches")
	}
}

func TestLookupAPIKeyByHashLookupError(t *testing.T) {
	boom := errors.New("connection reset")
	store := &fakeAPIKeyStore{lookupErr: boom}
	_, err := lookupAPIKeyByHash(context.Background(), store, testAPIKeyPepper, testAPIKeySecret, "webhook")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if store.lookupCall != 1 {
		t.Fatalf("lookup calls = %d, want 1 (no legacy fallback on hard errors)", store.lookupCall)
	}
}
