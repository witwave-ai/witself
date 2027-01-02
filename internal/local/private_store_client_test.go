package local_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/sealed"
	"github.com/witwave-ai/witself/internal/secretclient"
)

// A key that the secret client finds here may come from a run whose flush
// failed, so the client has the folder flushed before it relies on the key. The
// same holds for a secret journal and for the private record of an enrollment.
func TestSecretClientRepeatsFailedFlush(t *testing.T) {
	const account, realm, agent = "acc_aaaaaaaaaaaaaaaa", "realm_bbbbbbbbbbbbbbbb", "agent_cccccccccccccccc"
	fixture := func(t *testing.T, binding *client.VaultKeyBinding, registered func(), other http.HandlerFunc) *secretclient.Service {
		t.Helper()
		t.Setenv("WITSELF_HOME", t.TempDir())
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /v1/self":
				_ = json.NewEncoder(w).Encode(client.SelfDigest{Identity: client.SelfIdentity{
					AccountID: account, RealmID: realm, AgentID: agent, RealmName: "default", AgentName: "scott",
				}})
			case "GET /v1/vault/key-epochs/current":
				_ = json.NewEncoder(w).Encode(map[string]any{"key_epoch": binding})
			case "POST /v1/vault/key-epochs":
				registered()
				var in client.RegisterVaultKeyInput
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					t.Error(err)
				}
				_ = json.NewEncoder(w).Encode(client.VaultKeyMutationResult{KeyEpoch: client.VaultKeyBinding{
					ID: in.ID, AccountID: account, RealmID: realm, OwnerAgentID: agent, KeyVersion: in.KeyVersion,
					Algorithm: in.Algorithm, Fingerprint: in.Fingerprint, LifecycleState: "current",
				}})
			default:
				if other != nil {
					other(w, r)
					return
				}
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(server.Close)
		service, err := secretclient.New(secretclient.Config{
			Endpoint: server.URL, Token: "test", AccountID: account,
			AccountName: "default", RealmName: "default", AgentName: "scott",
		})
		if err != nil {
			t.Fatal(err)
		}
		return service
	}
	newKey := func(t *testing.T) (*sealed.AgentVaultKey, *client.VaultKeyBinding) {
		t.Helper()
		key, err := sealed.GenerateAgentVaultKey(sealed.InitialAgentVaultKeyVersion)
		if err != nil {
			t.Fatal(err)
		}
		return key, &client.VaultKeyBinding{
			ID: key.ID(), AccountID: account, RealmID: realm, OwnerAgentID: agent, KeyVersion: int64(key.Version()),
			Algorithm: key.Algorithm(), Fingerprint: key.Fingerprint(), LifecycleState: "current",
		}
	}
	// failTwice fails the first two flushes of the folder of the record and
	// returns how many flushes of it succeeded. A * in path stands for one name.
	failTwice := func(t *testing.T, path string) *int {
		t.Helper()
		failures, flushed := 2, 0
		local.HookPrivateStoreFlush(t, func(directory string) error {
			if match, err := filepath.Match(filepath.Dir(path), directory); err != nil || !match {
				return err
			}
			if failures > 0 {
				failures--
				return errors.New("the flush failed")
			}
			flushed++
			return nil
		})
		return &flushed
	}

	t.Run("import", func(t *testing.T) {
		key, binding := newKey(t)
		service := fixture(t, binding, func() { t.Error("an import registered a key") }, nil)
		passphrase := []byte("recovery passphrase for the test")
		artifact, err := sealed.ExportAgentVaultKeyRecovery(key, passphrase, sealed.AVKRecoveryScope{
			AccountID: account, RealmID: realm, OwnerAgentID: agent,
		})
		if err != nil {
			t.Fatal(err)
		}
		path, err := local.AgentVaultKeyEpochPath("default", "default", "scott", key.ID(), key.Version())
		if err != nil {
			t.Fatal(err)
		}
		flushed := failTwice(t, path)
		for try := range 2 {
			if _, err := service.ImportVaultKeyRecovery(context.Background(), artifact, passphrase); !errors.Is(err, secretclient.ErrOperation) {
				t.Fatalf("import %d with a failed flush = %v, want ErrOperation", try+1, err)
			}
		}
		if _, err := service.ImportVaultKeyRecovery(context.Background(), artifact, passphrase); err != nil || *flushed == 0 {
			t.Fatalf("third import = %v after %d flushes of the folder of the key", err, *flushed)
		}
	})

	t.Run("first_key", func(t *testing.T) {
		registered := -1
		var flushed *int
		service := fixture(t, nil, func() { registered = *flushed }, nil)
		path, err := local.AgentVaultKeyPath("default", "default", "scott")
		if err != nil {
			t.Fatal(err)
		}
		flushed = failTwice(t, path)
		for try := range 2 {
			if _, err := service.ReconcileVaultKey(context.Background()); !errors.Is(err, secretclient.ErrOperation) || registered != -1 {
				t.Fatalf("run %d with a failed flush = %v, registered after %d flushes, want ErrOperation and no registration", try+1, err, registered)
			}
		}
		if _, err := service.ReconcileVaultKey(context.Background()); err != nil || registered < 1 {
			t.Fatalf("third run = %v, registered after %d flushes of the folder of the key", err, registered)
		}
	})

	t.Run("journal", func(t *testing.T) {
		sent := -1
		var flushed *int
		service := fixture(t, nil, nil, func(w http.ResponseWriter, _ *http.Request) {
			sent = *flushed
			w.WriteHeader(http.StatusInternalServerError)
		})
		path, err := local.SecretCreateJournalPath("default", "default", "scott", strings.Repeat("a", 64))
		if err != nil {
			t.Fatal(err)
		}
		flushed = failTwice(t, path)
		for try, want := range []bool{false, false, true} {
			_, err := service.Create(context.Background(), secretclient.CreateInput{
				Name: "note", IdempotencyKey: "one-create",
				Fields: []secretclient.FieldInput{{Name: "url", Kind: "url", Value: []byte("https://example.com")}},
			})
			if !errors.Is(err, secretclient.ErrOperation) || (sent > 0) != want || (sent != -1) != want {
				t.Fatalf("create %d = %v, sent after %d flushes, want it sent: %t", try+1, err, sent, want)
			}
		}
	})

	t.Run("enrollment", func(t *testing.T) {
		_, binding := newKey(t)
		sent := -1
		var flushed *int
		service := fixture(t, binding, nil, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			sent = *flushed
			w.WriteHeader(http.StatusInternalServerError)
		})
		path, err := local.AgentVaultKeyEnrollmentPath("default", "default", "scott", "enr_aaaaaaaaaaaaaaaa")
		if err != nil {
			t.Fatal(err)
		}
		flushed = failTwice(t, filepath.Join(filepath.Dir(path), "*", "recipient.state"))
		for try, want := range []bool{false, false, true} {
			_, err := service.BeginVaultKeyEnrollment(context.Background(), secretclient.BeginVaultKeyEnrollmentInput{})
			if !errors.Is(err, secretclient.ErrOperation) || (sent > 0) != want || (sent != -1) != want {
				t.Fatalf("begin %d = %v, sent after %d flushes, want it sent: %t", try+1, err, sent, want)
			}
		}
	})

	// Reading relies on no flush: a person with a working key gets the value also
	// when the store cannot be flushed.
	t.Run("reveal_without_flush", func(t *testing.T) {
		key, binding := newKey(t)
		var created client.CreateSecretInput
		service := fixture(t, binding, nil, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/secrets" {
				if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
					t.Error(err)
				}
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			field := created.Fields[0]
			_ = json.NewEncoder(w).Encode(map[string]any{"material": client.SecretMaterial{
				SecretID: created.ID, FieldID: field.ID, FieldKind: field.Kind, Encoding: field.Encoding,
				ValueVersion: field.ValueVersion, EnvelopeVersion: field.Sealed.EnvelopeVersion,
				Ciphertext: field.Sealed.Ciphertext, Algorithm: field.Sealed.Algorithm,
				AADVersion: field.Sealed.AADVersion, DEK: field.Sealed.DEK,
			}})
		})
		if err := local.CreateAgentVaultKeyEpoch("default", "default", "scott", key); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Create(context.Background(), secretclient.CreateInput{
			Name: "login", IdempotencyKey: "one-create",
			Fields: []secretclient.FieldInput{{Name: "password", Kind: "password", Sensitive: true, Value: []byte("value")}},
		}); !errors.Is(err, secretclient.ErrOperation) || len(created.Fields) != 1 {
			t.Fatalf("create with a lost answer = %v, sent %d fields", err, len(created.Fields))
		}
		local.HookPrivateStoreFlush(t, func(string) error { return errors.New("the flush failed") })
		value, err := service.RevealField(context.Background(), created.ID, created.Fields[0].ID, "")
		if err != nil || string(value) != "value" {
			t.Fatalf("reveal without a flush = %q, %v", value, err)
		}
	})
}
