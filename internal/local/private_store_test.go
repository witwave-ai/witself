package local

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

// HookPrivateStoreFlush runs before ahead of every flush of a folder of the
// store. An error of before is the error of the flush. Only the look at the
// volume of the home on Windows does not pass here.
func HookPrivateStoreFlush(t *testing.T, before func(directory string) error) {
	t.Helper()
	flush := syncPrivateStoreDirectory
	syncPrivateStoreDirectory = func(directory string) error {
		if err := before(directory); err != nil {
			return err
		}
		return flush(directory)
	}
	t.Cleanup(func() { syncPrivateStoreDirectory = flush })
}

// privateStoreTestCreate is the first create of one kind of record in a home.
type privateStoreTestCreate struct {
	home            string
	folders         []string
	create          func() error
	unsafe, storage error
}

func forEachPrivateStoreTestCreate(t *testing.T, test func(*testing.T, privateStoreTestCreate)) {
	t.Helper()
	t.Run("key", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("WITSELF_HOME", home)
		path, err := AgentVaultKeyPath("default", "default", "scott")
		if err != nil {
			t.Fatal(err)
		}
		key := newTestAgentVaultKey(t)
		test(t, privateStoreTestCreate{
			home: home, folders: agentVaultKeyDirectories(home, filepath.Dir(path)),
			create: func() error { return CreateAgentVaultKey("default", "default", "scott", key) },
			unsafe: ErrAgentVaultKeyUnsafe, storage: ErrAgentVaultKeyStorage,
		})
	})
	t.Run("journal", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("WITSELF_HOME", home)
		path, err := SecretCreateJournalPath("default", "default", "scott", testSecretCreateJournalHash)
		if err != nil {
			t.Fatal(err)
		}
		test(t, privateStoreTestCreate{
			home: home, folders: secretCreateJournalDirectories(home, filepath.Dir(path)),
			create: func() error {
				return CreateSecretCreateJournal("default", "default", "scott", testSecretCreateJournalHash, []byte(`{}`))
			},
			unsafe: ErrSecretCreateJournalUnsafe, storage: ErrSecretCreateJournalStorage,
		})
	})
}

func TestPrivateStoreFlushesEveryParent(t *testing.T) {
	forEachPrivateStoreTestCreate(t, func(t *testing.T, record privateStoreTestCreate) {
		var flushed []string
		HookPrivateStoreFlush(t, func(directory string) error {
			if entries, err := os.ReadDir(directory); err != nil || len(entries) == 0 {
				t.Errorf("%s is flushed before anything is made in it: %v", directory, err)
			}
			flushed = append(flushed, directory)
			return nil
		})
		if err := record.create(); err != nil {
			t.Fatal(err)
		}
		got, want := slices.Compact(flushed), append([]string{record.home}, record.folders...)
		if !slices.Equal(got, want) {
			t.Fatalf("flushed folders = %q, want %q", got, want)
		}
	})
}

func TestPrivateStoreRepeatsFailedParentFlush(t *testing.T) {
	forEachPrivateStoreTestCreate(t, func(t *testing.T, record privateStoreTestCreate) {
		failed, repeated := false, false
		HookPrivateStoreFlush(t, func(directory string) error {
			if directory != record.folders[1] {
				return nil
			}
			if failed {
				repeated = true
				return nil
			}
			failed = true
			return errors.New("the flush failed")
		})
		if err := record.create(); !errors.Is(err, record.storage) || !failed {
			t.Fatalf("create with a failed flush = %v, want %v", err, record.storage)
		}
		if err := record.create(); err != nil || !repeated {
			t.Fatalf("second create = %v, flush repeated = %t", err, repeated)
		}
	})
}

func TestPrivateStoreRefusesPlainFileAsFolder(t *testing.T) {
	forEachPrivateStoreTestCreate(t, func(t *testing.T, record privateStoreTestCreate) {
		if err := os.WriteFile(record.folders[0], []byte("note"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := record.create(); !errors.Is(err, record.unsafe) {
			t.Fatalf("create below a plain file = %v, want %v", err, record.unsafe)
		}
		if got, err := os.ReadFile(record.folders[0]); err != nil || string(got) != "note" {
			t.Fatalf("the plain file = %q, %v", got, err)
		}
	})
}

func TestPrivateStoreMakesNothingBehindLinkBelowFirstFolder(t *testing.T) {
	forEachPrivateStoreTestCreate(t, func(t *testing.T, record privateStoreTestCreate) {
		if err := makePrivateStoreDirectory(record.folders[0]); err != nil {
			t.Fatal(err)
		}
		target := t.TempDir()
		if err := os.Symlink(target, record.folders[1]); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if err := record.create(); !errors.Is(err, record.unsafe) {
			t.Fatalf("create through a link = %v, want %v", err, record.unsafe)
		}
		if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
			t.Fatalf("the target of the link holds %v, %v", entries, err)
		}
	})
}

func TestAgentVaultKeyExistsOnlyAfterFlush(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	key := newTestAgentVaultKey(t)
	path, err := AgentVaultKeyEpochPath("default", "default", "scott", key.ID(), key.Version())
	if err != nil {
		t.Fatal(err)
	}
	failures, flushed := 2, false
	HookPrivateStoreFlush(t, func(directory string) error {
		if directory != filepath.Dir(path) {
			return nil
		}
		if failures > 0 {
			failures--
			return errors.New("the flush failed")
		}
		flushed = true
		return nil
	})
	for try, want := range []error{ErrAgentVaultKeyStorage, ErrAgentVaultKeyStorage, ErrAgentVaultKeyExists} {
		if err := CreateAgentVaultKeyEpoch("default", "default", "scott", key); !errors.Is(err, want) {
			t.Fatalf("create %d = %v, want %v", try+1, err, want)
		}
	}
	if !flushed {
		t.Fatal("the key passes for stored without a flush of its folder")
	}
}

func TestSecretCreateJournalSurvivesFailedFlush(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	path, err := SecretCreateJournalPath("default", "default", "scott", testSecretCreateJournalHash)
	if err != nil {
		t.Fatal(err)
	}
	HookPrivateStoreFlush(t, func(directory string) error {
		if directory == filepath.Dir(path) {
			return errors.New("the flush failed")
		}
		return nil
	})
	raw := []byte(`{"request": "sent by another client"}`)
	if err := CreateSecretCreateJournal("default", "default", "scott", testSecretCreateJournalHash, raw); !errors.Is(err, ErrSecretCreateJournalStorage) {
		t.Fatalf("create with a failed flush = %v, want ErrSecretCreateJournalStorage", err)
	}
	if got, err := ReadSecretCreateJournal("default", "default", "scott", testSecretCreateJournalHash); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("journal after the failed flush = %q, %v, want %q", got, err, raw)
	}
}

// Three processes: the flush of the first fails while the second has its lock.
func TestAgentVaultKeyRotationIntentLockSurvivesFailedFlush(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	home, directory, _, err := agentVaultKeyRotationIntentLocation("default", "default", "scott")
	if err != nil {
		t.Fatal(err)
	}
	var second atomic.Pointer[agentVaultKeyRotationIntentLock]
	failed := false
	HookPrivateStoreFlush(t, func(flushed string) error {
		if flushed != directory || failed {
			return nil
		}
		failed = true
		lock, err := acquireAgentVaultKeyRotationIntentLock(home, directory)
		if err != nil {
			t.Errorf("second process: %v", err)
		}
		second.Store(lock)
		return errors.New("the flush failed")
	})
	acquire := func() <-chan error {
		done := make(chan error, 1)
		go func() {
			lock, err := acquireAgentVaultKeyRotationIntentLock(home, directory)
			lock.release()
			done <- err
		}()
		return done
	}
	first := acquire()
	select {
	case err := <-first:
		if !errors.Is(err, ErrAgentVaultKeyEnrollmentStorage) {
			t.Fatalf("first process = %v, want ErrAgentVaultKeyEnrollmentStorage", err)
		}
	case <-time.After(10 * time.Second):
		second.Load().release()
		<-first
		t.Fatal("the first process did not stop at its failed flush and waited for the lock of the second")
	}
	defer second.Load().release()
	third := acquire()
	select {
	case err := <-third:
		t.Fatalf("the third process did not wait for the lock of the second: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	second.Load().release()
	if err := <-third; err != nil {
		t.Fatalf("third process after the release: %v", err)
	}
}
