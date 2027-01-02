//go:build windows

package local

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/witwave-ai/witself/internal/sealed"
)

// privateStoreTestRecord is one kind of record of the store: where it lies, the
// bytes that are published there, and the calls that read and create it.
type privateStoreTestRecord struct {
	home, path                   string
	folders                      []string
	raw                          []byte
	read, create                 func() error
	unavailable, unsafe, storage error
}

// forEachPrivateStoreTestRecord runs the test for each kind of record in two
// homes. What os.MkdirAll makes below a temporary folder inherits its rights.
// The home that signup makes passes nothing on, so there a folder or a file of
// an earlier release has the default list of the login.
func forEachPrivateStoreTestRecord(t *testing.T, test func(*testing.T, privateStoreTestRecord)) {
	t.Helper()
	t.Run("plain_home", func(t *testing.T) {
		forEachPrivateStoreTestRecordIn(t, func(t *testing.T) string { return t.TempDir() }, test)
	})
	t.Run("signup_home", func(t *testing.T) {
		forEachPrivateStoreTestRecordIn(t, privateAccountProvisionTestHome, test)
	})
}

func forEachPrivateStoreTestRecordIn(t *testing.T, makeHome func(*testing.T) string, test func(*testing.T, privateStoreTestRecord)) {
	t.Helper()
	t.Run("key", func(t *testing.T) {
		home := makeHome(t)
		t.Setenv("WITSELF_HOME", home)
		key := newTestAgentVaultKey(t)
		raw, err := sealed.EncodeAgentVaultKey(key)
		if err != nil {
			t.Fatal(err)
		}
		path, err := AgentVaultKeyPath("default", "default", "scott")
		if err != nil {
			t.Fatal(err)
		}
		test(t, privateStoreTestRecord{
			home: home, path: path, folders: agentVaultKeyDirectories(home, filepath.Dir(path)), raw: raw,
			read: func() error {
				got, err := ReadAgentVaultKey("default", "default", "scott")
				if err == nil && got.Metadata() != key.Metadata() {
					t.Fatal("the key read back is another one")
				}
				return err
			},
			create:      func() error { return CreateAgentVaultKey("default", "default", "scott", key) },
			unavailable: ErrAgentVaultKeyUnavailable, unsafe: ErrAgentVaultKeyUnsafe, storage: ErrAgentVaultKeyStorage,
		})
	})
	t.Run("journal", func(t *testing.T) {
		home := makeHome(t)
		t.Setenv("WITSELF_HOME", home)
		raw := []byte(`{"request":"left over"}`)
		path, err := SecretCreateJournalPath("default", "default", "scott", testSecretCreateJournalHash)
		if err != nil {
			t.Fatal(err)
		}
		test(t, privateStoreTestRecord{
			home: home, path: path, folders: secretCreateJournalDirectories(home, filepath.Dir(path)), raw: raw,
			read: func() error {
				got, err := ReadSecretCreateJournal("default", "default", "scott", testSecretCreateJournalHash)
				if err == nil && !bytes.Equal(got, raw) {
					t.Fatal("the journal read back is another one")
				}
				return err
			},
			create: func() error {
				return CreateSecretCreateJournal("default", "default", "scott", testSecretCreateJournalHash, raw)
			},
			unavailable: ErrSecretCreateJournalUnavailable, unsafe: ErrSecretCreateJournalUnsafe, storage: ErrSecretCreateJournalStorage,
		})
	})
	t.Run("enrollment", func(t *testing.T) {
		home := makeHome(t)
		t.Setenv("WITSELF_HOME", home)
		recipient, pairing, _ := newLocalEnrollmentMaterial(t, localEnrollmentRequestID, localEnrollmentExpiresAt)
		raw, err := marshalAgentVaultKeyEnrollmentPrivate("default", "default", "scott", localEnrollmentRequestID, recipient, pairing)
		if err != nil {
			t.Fatal(err)
		}
		directory, err := AgentVaultKeyEnrollmentPath("default", "default", "scott", localEnrollmentRequestID)
		if err != nil {
			t.Fatal(err)
		}
		test(t, privateStoreTestRecord{
			home: home, path: filepath.Join(directory, agentVaultKeyEnrollmentPrivateFile),
			folders: agentVaultKeyEnrollmentDirectories(home, directory), raw: raw,
			read: func() error {
				state, err := ReadAgentVaultKeyEnrollmentState("default", "default", "scott", localEnrollmentRequestID)
				if err != nil {
					return err
				}
				defer state.Clear()
				want, _ := recipient.PublicKey()
				if got, err := state.RecipientKey.PublicKey(); err != nil || got != want {
					t.Fatal("the enrollment read back is another one")
				}
				return nil
			},
			create: func() error {
				return CreateAgentVaultKeyEnrollmentPreflight("default", "default", "scott", localEnrollmentRequestID, recipient, pairing)
			},
			unavailable: ErrAgentVaultKeyEnrollmentUnavailable, unsafe: ErrAgentVaultKeyEnrollmentUnsafe, storage: ErrAgentVaultKeyEnrollmentStorage,
		})
	})
	t.Run("recovery", func(t *testing.T) {
		home := makeHome(t)
		t.Setenv("WITSELF_HOME", home)
		raw, metadata := newLocalRecoveryArtifact(t, 1)
		_, directory, path, err := agentVaultKeyRecoveryLocation("default", "default", "scott", metadata.AVK.ID, metadata.AVK.Version)
		if err != nil {
			t.Fatal(err)
		}
		test(t, privateStoreTestRecord{
			home: home, path: path, folders: agentVaultKeyEnrollmentDirectories(home, directory), raw: raw,
			read: func() error {
				got, _, err := ReadAgentVaultKeyRecovery("default", "default", "scott", metadata.AVK.ID, metadata.AVK.Version)
				if err == nil && !bytes.Equal(got, raw) {
					t.Fatal("the recovery file read back is another one")
				}
				return err
			},
			create: func() error {
				_, err := CreateAgentVaultKeyRecovery("default", "default", "scott", raw)
				return err
			},
			unavailable: ErrAgentVaultKeyRecoveryUnavailable, unsafe: ErrAgentVaultKeyRecoveryUnsafe, storage: ErrAgentVaultKeyRecoveryStorage,
		})
	})
	t.Run("rotation", func(t *testing.T) {
		home := makeHome(t)
		t.Setenv("WITSELF_HOME", home)
		intent := localRotationIntent(t, true)
		raw, err := marshalAgentVaultKeyRotationIntent("default", "default", "scott", intent)
		if err != nil {
			t.Fatal(err)
		}
		path := mustLocalRotationIntentPath(t)
		test(t, privateStoreTestRecord{
			home: home, path: path, folders: agentVaultKeyEnrollmentDirectories(home, filepath.Dir(path)), raw: raw,
			read: func() error {
				got, err := ReadAgentVaultKeyRotationIntent("default", "default", "scott")
				if err == nil && *got != intent {
					t.Fatal("the rotation record read back is another one")
				}
				return err
			},
			create: func() error {
				return CreateAgentVaultKeyRotationIntent("default", "default", "scott", intent)
			},
			unavailable: ErrAgentVaultKeyRotationIntentUnavailable, unsafe: ErrAgentVaultKeyRotationIntentUnsafe, storage: ErrAgentVaultKeyRotationIntentStorage,
		})
	})
}

// makeLeftoverStoreTestFolders makes the folders as an earlier release left
// them and returns the access list of each.
func makeLeftoverStoreTestFolders(t *testing.T, record privateStoreTestRecord) []string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(record.path), 0o700); err != nil {
		t.Fatal(err)
	}
	rights := privateStoreTestRights(t, record.folders)
	for _, folder := range record.folders {
		info, err := os.Lstat(folder)
		if err != nil {
			t.Fatal(err)
		}
		if privateStoreDirectory(folder, info) {
			t.Fatalf("the fixture folder %s is private already", folder)
		}
	}
	return rights
}

func privateStoreTestRights(t *testing.T, paths []string) []string {
	t.Helper()
	rights := make([]string, len(paths))
	for i, path := range paths {
		rights[i] = accountProvisionTestPathRights(t, path)
	}
	return rights
}

func assertPrivateStoreTestRights(t *testing.T, paths, want []string) {
	t.Helper()
	for i, got := range privateStoreTestRights(t, paths) {
		if got != want[i] {
			t.Fatalf("the access list of %s changed from %s to %s", paths[i], want[i], got)
		}
	}
}

func TestPrivateStoreLeftoverFolders(t *testing.T) {
	forEachPrivateStoreTestRecord(t, func(t *testing.T, record privateStoreTestRecord) {
		homeRights := privateStoreTestRights(t, []string{record.home})
		rights := makeLeftoverStoreTestFolders(t, record)
		if err := record.read(); !errors.Is(err, record.unavailable) {
			t.Fatalf("read over folders of an earlier release = %v, want %v", err, record.unavailable)
		}
		assertPrivateStoreTestRights(t, record.folders, rights)
		if err := record.create(); err != nil {
			t.Fatalf("create over folders of an earlier release: %v", err)
		}
		for _, folder := range record.folders {
			assertAccountProvisionPrivateTestPath(t, folder, true)
		}
		assertAccountProvisionPrivateTestPath(t, record.path, false)
		assertPrivateStoreTestRights(t, []string{record.home}, homeRights)
		if err := record.read(); err != nil {
			t.Fatalf("read after create: %v", err)
		}
	})
}

// The file lies where the record belongs. To say "no record" there would hide
// it, and to write there would replace it.
func TestPrivateStoreLeftoverWithFile(t *testing.T) {
	forEachPrivateStoreTestRecord(t, func(t *testing.T, record privateStoreTestRecord) {
		rights := makeLeftoverStoreTestFolders(t, record)
		if err := os.WriteFile(record.path, record.raw, 0o600); err != nil {
			t.Fatal(err)
		}
		fileRights := privateStoreTestRights(t, []string{record.path})
		if err := record.read(); !errors.Is(err, record.unsafe) {
			t.Fatalf("read over a file of an earlier release = %v, want %v", err, record.unsafe)
		}
		assertPrivateStoreTestRights(t, record.folders, rights)
		if err := record.create(); !errors.Is(err, record.unsafe) {
			t.Fatalf("create over a file of an earlier release = %v, want %v", err, record.unsafe)
		}
		assertPrivateStoreTestRights(t, record.folders, rights)
		assertPrivateStoreTestRights(t, []string{record.path}, fileRights)
		if got, err := os.ReadFile(record.path); err != nil || !bytes.Equal(got, record.raw) {
			t.Fatalf("the file changed: %v", err)
		}
	})
}

// What lies beside the folders of the record counts as well.
func TestPrivateStoreLeftoverWalk(t *testing.T) {
	for _, test := range []struct {
		name string
		add  func(t *testing.T, folder string)
		want error
	}{
		{"empty_folder", func(t *testing.T, folder string) {
			if err := os.Mkdir(filepath.Join(folder, "other"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, ErrAgentVaultKeyUnavailable},
		{"file", func(t *testing.T, folder string) {
			if err := os.WriteFile(filepath.Join(folder, "note.txt"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, ErrAgentVaultKeyUnsafe},
		{"more_folders_than_the_walk_reads", func(t *testing.T, folder string) {
			for i := range maxLeftoverStoreEntries {
				if err := os.Mkdir(filepath.Join(folder, strconv.Itoa(i)), 0o700); err != nil {
					t.Fatal(err)
				}
			}
		}, ErrAgentVaultKeyUnsafe},
		{"link", func(t *testing.T, folder string) {
			if err := os.Symlink(t.TempDir(), filepath.Join(folder, "other")); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
		}, ErrAgentVaultKeyUnsafe},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("WITSELF_HOME", home)
			path, err := AgentVaultKeyPath("default", "default", "scott")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			test.add(t, filepath.Join(home, "keys", "accounts"))
			if _, err := ReadAgentVaultKey("default", "default", "scott"); !errors.Is(err, test.want) {
				t.Fatalf("read = %v, want %v", err, test.want)
			}
			folders := agentVaultKeyDirectories(home, filepath.Dir(path))
			rights := privateStoreTestRights(t, folders)
			err = CreateAgentVaultKey("default", "default", "scott", newTestAgentVaultKey(t))
			if errors.Is(test.want, ErrAgentVaultKeyUnavailable) {
				if err != nil {
					t.Fatalf("create = %v", err)
				}
				return
			}
			if !errors.Is(err, test.want) {
				t.Fatalf("create = %v, want %v", err, test.want)
			}
			assertPrivateStoreTestRights(t, folders, rights)
		})
	}
}

func TestPrivateStoreForeignCopy(t *testing.T) {
	forEachPrivateStoreTestRecord(t, func(t *testing.T, record privateStoreTestRecord) {
		makeStoreTestDirectories(t, record.home, record.folders)
		if err := os.WriteFile(record.path, record.raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := record.read(); !errors.Is(err, record.unsafe) {
			t.Fatalf("read of a copied record = %v, want %v", err, record.unsafe)
		}
		if got, err := os.ReadFile(record.path); err != nil || !bytes.Equal(got, record.raw) {
			t.Fatalf("the copied record changed: %v", err)
		}
	})
}

func TestPrivateStoreReaderSharesDeletion(t *testing.T) {
	for _, test := range []struct {
		name string
		open func(string) (*os.File, error)
	}{
		{"file", openPrivateStoreFile},
		{"lock", openPrivateStoreLock},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			temporary, published := filepath.Join(directory, "temporary"), filepath.Join(directory, "published")
			if err := writeAccountProvisionPrivateTestFile(temporary, []byte("record")); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(temporary, published); err != nil {
				t.Fatal(err)
			}
			reader, err := test.open(published)
			if err != nil {
				t.Fatal(err)
			}
			defer closeAccountProvisionWindowsTestFile(t, reader)
			if err := os.Remove(temporary); err != nil {
				t.Fatalf("remove the temporary name beside an open published name: %v", err)
			}
			if got, err := os.ReadFile(published); err != nil || string(got) != "record" {
				t.Fatalf("published record = %q, %v", got, err)
			}
			// Windows lets another hard link go beside any handle. The name that
			// is open itself goes only when the handle shares deletion.
			if err := os.Remove(published); err != nil {
				t.Fatalf("remove the name that the store has open: %v", err)
			}
			raw := make([]byte, 8)
			if n, err := reader.Read(raw); err != nil || string(raw[:n]) != "record" {
				t.Fatalf("the open record = %q, %v", raw[:n], err)
			}
		})
	}
}

func TestPrivateStoreSwappedFolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys")
	if err := makePrivateStoreDirectory(path); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !privateStoreDirectory(path, before) {
		t.Fatal("a new folder of the store is not private")
	}
	if err := os.Rename(path, path+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := makePrivateStoreDirectory(path); err != nil {
		t.Fatal(err)
	}
	after, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Fatal("the swapped folder passes for the one that was checked")
	}
	if privateStoreDirectory(path, before) {
		t.Fatal("the check accepts a folder that took the name of the checked one")
	}
}

func TestPrivateStoreReplace(t *testing.T) {
	fixture := func(t *testing.T) (temporary, path string) {
		t.Helper()
		directory := t.TempDir()
		temporary, path = filepath.Join(directory, "temporary"), filepath.Join(directory, "record")
		for name, raw := range map[string]string{path: "old", temporary: "new"} {
			if err := writeAccountProvisionPrivateTestFile(name, []byte(raw)); err != nil {
				t.Fatal(err)
			}
		}
		return temporary, path
	}
	content := func(t *testing.T, path, want string) {
		t.Helper()
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("record = %q, %v, want %q", got, err, want)
		}
	}
	t.Run("store_reader", func(t *testing.T) {
		temporary, path := fixture(t)
		reader, err := openPrivateStoreFile(path)
		if err != nil {
			t.Fatal(err)
		}
		defer closeAccountProvisionWindowsTestFile(t, reader)
		if err := replacePrivateStoreFile(temporary, path); err != nil {
			t.Fatalf("replace beside a reader of the store: %v", err)
		}
		content(t, path, "new")
		old := make([]byte, 8)
		if n, err := reader.Read(old); err != nil || string(old[:n]) != "old" {
			t.Fatalf("the reader sees %q, %v, want the old bytes", old[:n], err)
		}
	})
	t.Run("other_reader_closes", func(t *testing.T) {
		temporary, path := fixture(t)
		reader, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		closed := make(chan error, 1)
		time.AfterFunc(8*privateStoreRetryDelay, func() { closed <- reader.Close() })
		if err := replacePrivateStoreFile(temporary, path); err != nil {
			t.Fatalf("replace after the other reader closed: %v", err)
		}
		if err := <-closed; err != nil {
			t.Fatal(err)
		}
		content(t, path, "new")
	})
	t.Run("other_reader_stays", func(t *testing.T) {
		temporary, path := fixture(t)
		reader, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer closeAccountProvisionWindowsTestFile(t, reader)
		err = replacePrivateStoreFile(temporary, path)
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			t.Fatalf("replace beside a reader that stays = %v, want the refusal of Windows", err)
		}
		content(t, path, "old")
		content(t, temporary, "new")
	})
	t.Run("other_error_at_once", func(t *testing.T) {
		temporary, path := fixture(t)
		if err := os.Remove(temporary); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if err := replacePrivateStoreFile(temporary, path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("replace without a new record = %v, want not exist", err)
		}
		if elapsed := time.Since(start); elapsed >= privateStoreRetryLimit {
			t.Fatalf("an error that does not pass took %s", elapsed)
		}
		content(t, path, "old")
	})
}

// The flush of a folder does not share its deletion.
func TestPrivateStoreRemoveDirectoryWaits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enrollment")
	if err := makePrivateStoreDirectory(path); err != nil {
		t.Fatal(err)
	}
	pin, err := openAccountProvisionDirectoryPin(path, false)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	time.AfterFunc(8*privateStoreRetryDelay, func() { closed <- pin.file.Close() })
	if err := removePrivateStoreDirectory(path); err != nil {
		t.Fatalf("remove after the flush closed: %v", err)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the folder survived: %v", err)
	}
}

func TestPrivateStoreDirectoryNotEmpty(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "enrollment")
	if err := makePrivateStoreDirectory(directory); err != nil {
		t.Fatal(err)
	}
	if err := writeAccountProvisionPrivateTestFile(filepath.Join(directory, "file"), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(directory); !isDirectoryNotEmpty(err) {
		t.Fatalf("remove of a folder with a file = %v, not recognised as not empty", err)
	}
	if isDirectoryNotEmpty(os.Remove(filepath.Join(directory, "missing"))) {
		t.Fatal("a missing file passes for a folder that is not empty")
	}
}

// Signup refuses such homes as well. The store does it before it makes a folder,
// whatever the record. No network drive and no other file system is at hand:
// a folder that cannot be flushed is refused by the same check.
func TestPrivateStoreRefusedHome(t *testing.T) {
	for _, test := range []struct {
		name   string
		refuse func(t *testing.T, home string) string
	}{
		{"without_drive_letter", func(_ *testing.T, home string) string { return `\\?\` + home }},
		{"cannot_be_flushed", func(t *testing.T, home string) string {
			denyPrivateStoreTestFlush(t, home)
			return home
		}},
		{"link", func(t *testing.T, home string) string {
			link := filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(home, link); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			return link
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			forEachPrivateStoreTestRecord(t, func(t *testing.T, record privateStoreTestRecord) {
				t.Setenv("WITSELF_HOME", test.refuse(t, record.home))
				if err := record.create(); !errors.Is(err, record.storage) {
					t.Fatalf("create in a home that the store refuses = %v, want %v", err, record.storage)
				}
				if entries, err := os.ReadDir(record.home); err != nil || len(entries) != 0 {
					t.Fatalf("the refused home holds %v, %v", entries, err)
				}
			})
		})
	}
}

// denyPrivateStoreTestFlush leaves every right on the folder but the one to
// write extended attributes. New files still go in, but the open for writing
// that a flush needs is refused.
func denyPrivateStoreTestFlush(t *testing.T, path string) {
	t.Helper()
	user, err := accountProvisionWindowsUser()
	if err != nil {
		t.Fatal(err)
	}
	principals, err := accountProvisionWindowsPrincipals(user)
	if err != nil {
		t.Fatal(err)
	}
	rights := fmt.Sprintf("(A;;0x%x;;;", accountProvisionWindowsFullAccess&^windows.FILE_WRITE_EA)
	descriptor := accountProvisionWindowsTestDescriptor(t,
		"O:"+user.String()+"D:P"+strings.ReplaceAll(accountProvisionWindowsTestGrants(principals), "(A;;FA;;;", rights))
	defer runtime.KeepAlive(descriptor)
	dacl, _, err := descriptor.DACL()
	if err != nil || dacl == nil {
		t.Fatal("flush fixture DACL unavailable")
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	if err := syncAccountProvisionJournalDirectory(path); err == nil {
		t.Fatal("the fixture folder can be flushed")
	}
}

// A stick without access lists is the natural target of an export. A new file
// is not private there, and the store does not learn its name, so it would stay.
// The folder is asked first. Here it is one that cannot be flushed, and Windows
// tells whether a name came or went in it.
func TestPrivateStoreExportAsksFolderFirst(t *testing.T) {
	directory := resolvedRecoveryTempDir(t)
	denyPrivateStoreTestFlush(t, directory)
	artifact, _ := newLocalRecoveryArtifact(t, 1)
	changes, err := windows.FindFirstChangeNotification(directory, false, windows.FILE_NOTIFY_CHANGE_FILE_NAME)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = windows.FindCloseChangeNotification(changes) }()
	changed := func(milliseconds uint32) bool {
		event, err := windows.WaitForSingleObject(changes, milliseconds)
		if err != nil {
			t.Fatal(err)
		}
		return event == windows.WAIT_OBJECT_0
	}
	if err := WriteRecoveryArtifact(filepath.Join(directory, "key.recovery"), artifact); !errors.Is(err, ErrAgentVaultKeyRecoveryStorage) {
		t.Fatalf("export to a folder that the store refuses = %v, want storage", err)
	}
	if changed(100) {
		t.Fatal("the refused export made a file in the folder")
	}
	if err := os.WriteFile(filepath.Join(directory, "other"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !changed(10_000) {
		t.Fatal("Windows does not tell of a new file in the folder")
	}
}

// An import compares the parent folder only once, after it has read the file.
func TestPrivateStoreSwappedRecoveryParent(t *testing.T) {
	directory := filepath.Join(resolvedRecoveryTempDir(t), "parent")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	_, located, before, err := explicitAgentVaultKeyRecoveryLocation(filepath.Join(directory, "key.recovery"))
	if err != nil || located != directory {
		t.Fatalf("location = %q, %v, want %q", located, err, directory)
	}
	if err := validateExplicitAgentVaultKeyRecoveryDirectory(directory, before); err != nil {
		t.Fatalf("the same folder = %v", err)
	}
	_, _, before, err = explicitAgentVaultKeyRecoveryLocation(filepath.Join(directory, "key.recovery"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(directory, directory+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := validateExplicitAgentVaultKeyRecoveryDirectory(directory, before); !errors.Is(err, ErrAgentVaultKeyRecoveryUnsafe) {
		t.Fatalf("a folder that took the name of the parent = %v, want unsafe", err)
	}
}

// The folder of Windows itself is a real folder of somebody else. The row only
// reads it.
func TestPrivateStoreForeignOwner(t *testing.T) {
	foreign, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, path string
		trusted    bool
	}{
		{"own", t.TempDir(), true},
		{"foreign", foreign, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			info, err := os.Lstat(test.path)
			if err != nil {
				t.Fatal(err)
			}
			directory, err := openPrivateStoreObject(test.path, privateStoreCheckAccess)
			if err != nil {
				t.Fatal(err)
			}
			defer closeAccountProvisionWindowsTestFile(t, directory)
			if got := trustedStoreDirectory(directory, info); got != test.trusted {
				t.Fatalf("the store trusts the folder = %t, want %t; its rights are %s", got, test.trusted, accountProvisionTestPathRights(t, test.path))
			}
		})
	}
}
