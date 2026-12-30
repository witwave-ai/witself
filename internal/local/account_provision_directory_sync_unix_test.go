//go:build !windows

package local

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

func useProvisionParentSync(t *testing.T, sync func(string) error) {
	t.Helper()
	previous := syncAccountProvisionParentDirectory
	t.Cleanup(func() { syncAccountProvisionParentDirectory = previous })
	syncAccountProvisionParentDirectory = sync
}

func useProvisionHomeParent(t *testing.T, open func(string) (*os.File, error), sync func(*os.File) error) {
	t.Helper()
	oldOpen, oldSync := openAccountProvisionHomeParent, syncAccountProvisionHomeParent
	t.Cleanup(func() {
		openAccountProvisionHomeParent, syncAccountProvisionHomeParent = oldOpen, oldSync
	})
	if open != nil {
		openAccountProvisionHomeParent = open
	}
	if sync != nil {
		syncAccountProvisionHomeParent = sync
	}
}

func provisionHomeParentIs(t *testing.T, open *os.File, want os.FileInfo) bool {
	t.Helper()
	got, err := open.Stat()
	signInCheck(t, err)
	return os.SameFile(got, want)
}

func assertProvisionHomeUnpublished(t *testing.T, home string) {
	t.Helper()
	for _, name := range []string{"journal", "tokens", "config.json"} {
		if _, err := os.Lstat(filepath.Join(home, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("home-parent sync failure left %s visible or unreadable: %v", name, err)
		}
	}
}

func TestAccountProvisionHomeOpensParentBeforeMkdir(t *testing.T) {
	parent := t.TempDir()
	home := filepath.Join(parent, "home")
	t.Setenv("WITSELF_HOME", home)
	useProvisionHomeParent(t, func(path string) (*os.File, error) {
		if path != parent {
			return os.Open(path)
		}
		if _, err := os.Lstat(home); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("opening parent found the home already created: %v", err)
		}
		return nil, os.ErrPermission
	}, nil)
	if err := ensureAccountProvisionHome(home); !errors.Is(err, ErrAccountProvisionJournalStorage) {
		t.Fatalf("unreadable parent of missing home returned %v", err)
	}
	if _, err := os.Lstat(home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unreadable parent left the home created: %v", err)
	}
}

func TestAccountProvisionHomeSyncsParentsInOrder(t *testing.T) {
	base := t.TempDir()
	parent := filepath.Join(base, "parent")
	home := filepath.Join(parent, "home")
	t.Setenv("WITSELF_HOME", home)
	var synced []string
	useProvisionHomeParent(t, nil, func(file *os.File) error {
		name := filepath.Clean(file.Name())
		switch name {
		case base:
			assertAccountProvisionPrivateTestPath(t, parent, true)
			if _, err := os.Lstat(home); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("home already existed at the first parent sync: %v", err)
			}
		case parent:
			assertAccountProvisionPrivateTestPath(t, home, true)
		default:
			return file.Sync()
		}
		synced = append(synced, name)
		return file.Sync()
	})
	signInCheck(t, ensureAccountProvisionHome(home))
	if !slices.Equal(synced, []string{base, parent}) {
		t.Fatalf("syncs = %v, want the parents of both new directories in order", synced)
	}
}

func TestAccountProvisionHomeSyncsRacedDirectory(t *testing.T) {
	for _, failSync := range []bool{false, true} {
		name := "success"
		if failSync {
			name = "sync-failure"
		}
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			home := filepath.Join(parent, "home")
			t.Setenv("WITSELF_HOME", home)
			var opened *os.File
			synced := false
			useProvisionHomeParent(t, func(path string) (*os.File, error) {
				file, err := os.Open(path)
				if path == parent && err == nil {
					signInCheck(t, os.Mkdir(home, 0o700))
					opened = file
				}
				return file, err
			}, func(file *os.File) error {
				if file.Name() == parent {
					if file != opened {
						t.Fatal("raced mkdir synced a different parent handle")
					}
					synced = true
					if failSync {
						return os.ErrPermission
					}
				}
				return file.Sync()
			})
			err := ensureAccountProvisionHome(home)
			if !synced {
				t.Fatal("raced mkdir did not sync the parent")
			}
			if failSync && !errors.Is(err, ErrAccountProvisionJournalStorage) || !failSync && err != nil {
				t.Fatalf("raced mkdir with sync failure %t returned %v", failSync, err)
			}
		})
	}
}

func TestAccountProvisionHomeRetriesInterruptedParentSync(t *testing.T) {
	parent := t.TempDir()
	home := filepath.Join(parent, "home")
	t.Setenv("WITSELF_HOME", home)
	syncs := 0
	useProvisionHomeParent(t, nil, func(file *os.File) error {
		if filepath.Clean(file.Name()) == parent {
			syncs++
			assertAccountProvisionPrivateTestPath(t, home, true)
			if syncs < 3 {
				return os.ErrPermission
			}
		}
		return file.Sync()
	})
	for _, attempt := range []string{"creation", "retry"} {
		if err := ensureAccountProvisionHome(home); !errors.Is(err, ErrAccountProvisionJournalStorage) {
			t.Fatalf("%s with failed sync returned %v, want journal storage error", attempt, err)
		}
	}
	signInCheck(t, ensureAccountProvisionHome(home))
	if syncs != 3 {
		t.Fatalf("parent syncs = %d, want three attempts", syncs)
	}
}

func TestAccountProvisionExistingHomeParentOpenError(t *testing.T) {
	for _, row := range []struct {
		name string
		open error
		want error
	}{
		{"permission", os.ErrPermission, nil},
		{"other", os.ErrNotExist, ErrAccountProvisionJournalStorage},
	} {
		t.Run(row.name, func(t *testing.T) {
			home := privateAccountProvisionTestHome(t)
			t.Setenv("WITSELF_HOME", home)
			want, err := os.Stat(filepath.Dir(home))
			signInCheck(t, err)
			opened := false
			useProvisionHomeParent(t, func(path string) (*os.File, error) {
				got, err := os.Stat(path)
				signInCheck(t, err)
				if !os.SameFile(got, want) {
					t.Fatalf("opening existing home's parent opened %s", path)
				}
				opened = true
				return nil, row.open
			}, func(*os.File) error {
				t.Fatal("attempted to sync after open failed")
				return nil
			})
			if err := ensureAccountProvisionHome(home); !opened || !errors.Is(err, row.want) {
				t.Fatalf("existing parent open attempted = %t, got %v, want %v", opened, err, row.want)
			}
		})
	}
}

func TestAccountProvisionHomeRejectsRacedIntermediateLink(t *testing.T) {
	base := t.TempDir()
	target := t.TempDir()
	intermediate := filepath.Join(base, "intermediate")
	home := filepath.Join(intermediate, "home")
	t.Setenv("WITSELF_HOME", home)
	useProvisionHomeParent(t, func(path string) (*os.File, error) {
		if filepath.Clean(path) == base {
			signInCheck(t, os.Symlink(target, intermediate))
		}
		return os.Open(path)
	}, nil)
	if err := ensureAccountProvisionHome(home); !errors.Is(err, ErrAccountProvisionJournalStorage) {
		t.Fatalf("raced intermediate symlink returned %v", err)
	}
	if _, err := os.Lstat(filepath.Join(target, "home")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("home creation crossed the raced symlink: %v", err)
	}
}

func TestAccountProvisionHomeFlushesDotDirectoryParent(t *testing.T) {
	parent := t.TempDir()
	home := filepath.Join(parent, "home")
	signInCheck(t, os.Mkdir(home, 0o700))
	t.Chdir(home)
	t.Setenv("WITSELF_HOME", ".")
	want, err := os.Stat(parent)
	signInCheck(t, err)
	synced := false
	useProvisionHomeParent(t, nil, func(file *os.File) error {
		got, err := file.Stat()
		signInCheck(t, err)
		if !os.SameFile(got, want) {
			t.Fatal("dot home synced a directory other than its containing directory")
		}
		synced = true
		return file.Sync()
	})
	signInCheck(t, ensureAccountProvisionHome("."))
	if !synced {
		t.Fatal("dot home did not sync its containing directory")
	}
}

// Only entering a directory mounts a dormant automount. A home that cannot be
// entered shows that the home was asked for and not its entry.
func TestAccountProvisionHomeIsEntered(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("NOT RUN: root enters every directory")
	}
	home := filepath.Join(t.TempDir(), "home")
	signInCheck(t, os.Mkdir(home, 0o600))
	useProvisionHomeParent(t, func(string) (*os.File, error) {
		t.Error("the home was taken from its entry")
		return nil, os.ErrPermission
	}, nil)
	if err := ensureAccountProvisionHome(home); !errors.Is(err, ErrAccountProvisionJournalStorage) {
		t.Fatalf("a home that cannot be entered returned %v", err)
	}
}

func TestAccountProvisionHomeOpenRequiresDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "parent")
	signInCheck(t, os.WriteFile(path, nil, 0o600))
	file, err := openAccountProvisionHomeParent(path)
	if err == nil {
		_ = file.Close()
		t.Fatal("opening the parent accepted a regular file")
	}
}

func splitProvisionHome(t *testing.T, createResolvedHome bool) (string, string) {
	t.Helper()
	base := t.TempDir()
	lexical := filepath.Join(base, "a", "h")
	resolved := filepath.Join(base, "b", "sub")
	signInCheck(t, os.MkdirAll(lexical, 0o700))
	signInCheck(t, os.MkdirAll(resolved, 0o700))
	if createResolvedHome {
		signInCheck(t, os.Mkdir(filepath.Join(base, "b", "h"), 0o700))
	}
	signInCheck(t, os.Symlink(resolved, filepath.Join(base, "a", "link")))
	home := filepath.Join(base, "a", "link") + "/../h"
	t.Setenv("WITSELF_HOME", home)
	t.Setenv("DSH_HOME", t.TempDir())
	return home, lexical
}

func TestLocalSignInRetriesAtCleanedHome(t *testing.T) {
	raw, home := splitProvisionHome(t, true)
	signInCheck(t, os.Remove(home))
	cleanedParent, err := os.Stat(filepath.Dir(home))
	signInCheck(t, err)
	rawParent, err := os.Stat(raw + "/..")
	signInCheck(t, err)
	if os.SameFile(cleanedParent, rawParent) {
		t.Fatal("the two home spellings reach the same parent")
	}

	syncs := 0
	useProvisionHomeParent(t, nil, func(file *os.File) error {
		if provisionHomeParentIs(t, file, rawParent) {
			t.Fatal("sign-in flushed the parent reached through the uncleaned home")
		}
		if provisionHomeParentIs(t, file, cleanedParent) {
			assertAccountProvisionPrivateTestPath(t, home, true)
			syncs++
			return syscall.EIO
		}
		return file.Sync()
	})
	for i, spelling := range []string{home, raw} {
		t.Setenv("WITSELF_HOME", spelling)
		if err := SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent); !errors.Is(err, ErrAccountProvisionJournalStorage) {
			t.Fatalf("attempt %d returned %v after the cleaned home's parent sync failed", i+1, err)
		}
		if syncs != i+1 {
			t.Fatalf("attempt %d did not flush the cleaned home's parent", i+1)
		}
		assertProvisionHomeUnpublished(t, home)
	}
}

func TestHostedProvisionRetriesAtPhysicalAncestor(t *testing.T) {
	for _, spelling := range []string{"link", "relative"} {
		t.Run(spelling, func(t *testing.T) { hostedProvisionRetriesAtPhysicalAncestor(t, spelling) })
	}
}

func hostedProvisionRetriesAtPhysicalAncestor(t *testing.T, spelling string) {
	t.Helper()
	base := t.TempDir()
	linkParent, physicalParent := filepath.Join(base, "a"), filepath.Join(base, "b")
	signInCheck(t, os.Mkdir(linkParent, 0o700))
	signInCheck(t, os.Mkdir(physicalParent, 0o700))
	ancestor := filepath.Join(physicalParent, "p")
	home := filepath.Join(ancestor, "h")
	link := filepath.Join(linkParent, "link")
	signInCheck(t, os.Symlink(ancestor, link))
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("WITSELF_HOME", home)

	want, err := os.Stat(physicalParent)
	signInCheck(t, err)
	syncs := 0
	useProvisionHomeParent(t, nil, func(file *os.File) error {
		if provisionHomeParentIs(t, file, want) {
			assertAccountProvisionPrivateTestPath(t, ancestor, true)
			if _, err := os.Lstat(home); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("home existed or was unreadable before the ancestor's parent sync: %v", err)
			}
			syncs++
			if syncs == 1 {
				return syscall.EIO
			}
		}
		return file.Sync()
	})
	if _, _, err := BeginAccountProvisionJournal("test", testAccountProvisionFingerprint); !errors.Is(err, ErrAccountProvisionJournalStorage) || syncs != 1 {
		t.Fatalf("interrupted ancestor creation returned %v after %d physical parent syncs", err, syncs)
	}
	if spelling == "link" {
		t.Setenv("WITSELF_HOME", filepath.Join(link, "h"))
	} else {
		t.Chdir(ancestor)
		t.Setenv("WITSELF_HOME", "./h")
	}
	_, created, err := BeginAccountProvisionJournal("test", testAccountProvisionFingerprint)
	if syncs != 2 {
		t.Fatalf("retry skipped the ancestor's physical parent: got %d total syncs, want 2", syncs)
	}
	if err != nil || !created {
		t.Fatalf("retry returned created=%t, err=%v", created, err)
	}
	assertAccountProvisionPrivateTestPath(t, filepath.Join(home, "journal", "account-provision", "test.json"), false)
}

func TestProvisionHomeParentSyncFailureBeforePublication(t *testing.T) {
	for _, row := range []struct {
		name string
		run  func() error
	}{
		{"SaveLocalSignIn", func() error { return SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent) }},
		{"BeginAccountProvisionJournal", func() error {
			_, _, err := BeginAccountProvisionJournal("test", testAccountProvisionFingerprint)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			parent := t.TempDir()
			home := filepath.Join(parent, "home")
			t.Setenv("WITSELF_HOME", home)
			t.Setenv("DSH_HOME", t.TempDir())
			want, err := os.Stat(parent)
			signInCheck(t, err)
			syncs := 0
			useProvisionHomeParent(t, nil, func(file *os.File) error {
				if provisionHomeParentIs(t, file, want) {
					assertAccountProvisionPrivateTestPath(t, home, true)
					assertProvisionHomeUnpublished(t, home)
					syncs++
					return syscall.EIO
				}
				return file.Sync()
			})
			for i, attempt := range []string{"creation", "retry"} {
				if err := row.run(); !errors.Is(err, ErrAccountProvisionJournalStorage) {
					t.Fatalf("%s returned %v after the home's parent sync failed", attempt, err)
				}
				if syncs != i+1 {
					t.Fatalf("%s did not retry the home's parent sync", attempt)
				}
				assertProvisionHomeUnpublished(t, home)
			}
		})
	}
}

func TestHostedProvisionHomeDeviceBoundary(t *testing.T) {
	for _, row := range []struct {
		name      string
		mounted   bool
		firstHome bool
	}{
		{name: "existing-mounted-home", mounted: true},
		{name: "first-home-below-mount", mounted: true, firstHome: true},
		{name: "existing-home-on-same-device"},
		{name: "first-home-on-same-device", firstHome: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			parent := t.TempDir()
			folder := filepath.Join(parent, "folder")
			signInCheck(t, os.Mkdir(folder, 0o700))
			home := folder
			if row.firstHome {
				home = filepath.Join(folder, "home")
			}
			t.Setenv("WITSELF_HOME", home)
			t.Setenv("DSH_HOME", t.TempDir())

			parentInfo, err := os.Stat(parent)
			signInCheck(t, err)
			folderInfo, err := os.Stat(folder)
			signInCheck(t, err)
			device := accountProvisionDirectoryDevice
			t.Cleanup(func() { accountProvisionDirectoryDevice = device })
			accountProvisionDirectoryDevice = func(info os.FileInfo) uint64 {
				if row.mounted && os.SameFile(info, folderInfo) {
					return device(parentInfo) + 1
				}
				return device(info)
			}

			parentSyncs, folderSyncs := 0, 0
			useProvisionHomeParent(t, nil, func(file *os.File) error {
				if provisionHomeParentIs(t, file, parentInfo) {
					parentSyncs++
					return syscall.EINVAL
				}
				if provisionHomeParentIs(t, file, folderInfo) {
					folderSyncs++
					assertAccountProvisionPrivateTestPath(t, home, true)
				}
				return file.Sync()
			})
			_, created, err := BeginAccountProvisionJournal("test", testAccountProvisionFingerprint)
			if row.mounted {
				if parentSyncs != 0 {
					t.Fatalf("flushed across the device boundary %d times", parentSyncs)
				}
				if err != nil || !created {
					t.Fatalf("mounted home returned created=%t, err=%v", created, err)
				}
				if row.firstHome && folderSyncs != 1 {
					t.Fatalf("new home did not flush within the mount: got %d syncs, want 1", folderSyncs)
				}
				return
			}
			if !errors.Is(err, ErrAccountProvisionJournalStorage) || parentSyncs != 1 {
				t.Fatalf("same-device parent sync returned %v after %d calls", err, parentSyncs)
			}
			if row.firstHome {
				if _, err := os.Lstat(home); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("failure to flush the ancestor's parent left the new home: %v", err)
				}
			}
			assertProvisionHomeUnpublished(t, home)
		})
	}
}

func useProvisionConfigDirectorySync(t *testing.T, sync func(string) error) {
	t.Helper()
	previous := syncProvisionConfigDirectory
	t.Cleanup(func() { syncProvisionConfigDirectory = previous })
	syncProvisionConfigDirectory = sync
}

func TestProvisionConfigUsesFinalDirectory(t *testing.T) {
	t.Run("temporary-file", func(t *testing.T) {
		home, directory := splitProvisionHome(t, false)
		if err := replaceProvisionConfig(home, &Config{}); err != nil {
			t.Fatalf("temporary config depended on the unresolved home: %v", err)
		}
		assertAccountProvisionPrivateTestPath(t, filepath.Join(directory, "config.json"), false)
	})
	t.Run("rename", func(t *testing.T) {
		_, directory := splitProvisionHome(t, true)
		syncs := 0
		useProvisionConfigDirectorySync(t, func(path string) error {
			if path != directory {
				t.Fatalf("config publication synced %s, want %s", path, directory)
			}
			assertAccountProvisionPrivateTestPath(t, filepath.Join(directory, "config.json"), false)
			syncs++
			return syncAccountProvisionJournalDirectory(path)
		})
		signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
		if syncs != 1 {
			t.Fatalf("config publication synced its final directory %d times", syncs)
		}
	})
	t.Run("repeat", func(t *testing.T) {
		_, directory := splitProvisionHome(t, true)
		record, _, err := BeginAccountProvisionJournal("test", testAccountProvisionFingerprint)
		signInCheck(t, err)
		signInCheck(t, SaveAccountProvisionCredential("test", testAccountProvisionFingerprint, record.ProvisionID,
			testProvisionAccountID, testProvisionOperatorToken))
		account := Account{ID: testProvisionAccountID}
		signInCheck(t, SaveProvisionedAccountDurable("test", account, testProvisionOperatorToken))
		configPath := filepath.Join(directory, "config.json")
		original, err := os.Lstat(configPath)
		signInCheck(t, err)
		syncs := 0
		useProvisionConfigDirectorySync(t, func(path string) error {
			if path != directory {
				t.Fatalf("exact replay synced %s, want %s", path, directory)
			}
			if info, err := os.Lstat(configPath); err != nil || !os.SameFile(info, original) {
				t.Fatal("exact replay did not preserve the existing config")
			}
			syncs++
			return syncAccountProvisionJournalDirectory(path)
		})
		signInCheck(t, SaveProvisionedAccountDurable("test", account, testProvisionOperatorToken))
		if syncs != 1 {
			t.Fatalf("exact replay synced its final directory %d times", syncs)
		}
	})
}

// A parent sync covers only the children already present when it runs.
func recordProvisionParentSyncs(t *testing.T, publication string, children []string) func() {
	t.Helper()
	next := 0
	useProvisionParentSync(t, func(parent string) error {
		if _, err := os.Lstat(publication); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("parent sync after publication or publication unreadable: %v", err)
		}
		if next >= len(children) || parent != filepath.Dir(children[next]) {
			t.Fatalf("parent sync %d opened %s, remaining children %v", next+1, parent, children[next:])
		}
		child := children[next]
		if info, err := os.Lstat(child); err != nil || !privateAccountProvisionJournalDirectory(info) {
			t.Fatalf("parent sync happened before %s existed as a private directory: %v", child, err)
		}
		next++
		return syncAccountProvisionJournalDirectory(parent)
	})
	return func() {
		if next != len(children) {
			t.Errorf("no parent sync after directory existed and before publication: %v", children[next:])
		}
	}
}

func TestLocalSignInDirectoryParentsSync(t *testing.T) {
	for _, state := range []string{"existing-home-and-accounts", "missing-home-and-parent", "existing-chains"} {
		t.Run(state, func(t *testing.T) {
			parent := filepath.Join(t.TempDir(), "parent")
			home := filepath.Join(parent, "home")
			t.Setenv("WITSELF_HOME", home)
			journal := filepath.Join(home, "journal")
			journals := filepath.Join(journal, "account-provision")
			tokens := filepath.Join(home, "tokens")
			accounts := filepath.Join(tokens, "accounts")
			account := filepath.Join(accounts, "test")
			realms := filepath.Join(account, "realms")
			realm := filepath.Join(realms, "default")
			agents := filepath.Join(realm, "agents")
			children := []string{journal, journals, tokens, accounts, account, realms, realm, agents}
			switch state {
			case "existing-home-and-accounts":
				signInCheck(t, os.MkdirAll(accounts, 0o700))
			case "existing-chains":
				signInCheck(t, os.MkdirAll(journals, 0o700))
				signInCheck(t, os.MkdirAll(agents, 0o700))
			}
			checkSyncs := recordProvisionParentSyncs(t, filepath.Join(home, "config.json"), children)
			signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
			checkSyncs()
		})
	}
}

func TestLocalSignInDirectoryParentSyncFailure(t *testing.T) {
	home := configTestHome(t)
	signInCheck(t, SaveLocalSignIn("existing", signInTestAccount(), signInOperator, signInAgent))
	config := filepath.Join(home, "config.json")
	before, err := os.Lstat(config)
	signInCheck(t, err)
	account := filepath.Join(home, "tokens", "accounts", "test")
	realms := filepath.Join(account, "realms")
	signInCheck(t, os.MkdirAll(realms, 0o700))
	keep, err := os.Lstat(realms)
	signInCheck(t, err)
	useProvisionParentSync(t, func(parent string) error {
		if parent == realms {
			return errors.New("ancestor sync failed")
		}
		return syncAccountProvisionJournalDirectory(parent)
	})
	if err := SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent); !errors.Is(err, ErrAccountProvisionJournalStorage) {
		t.Fatalf("ancestor sync failure got %v, want journal storage error", err)
	}
	if after, err := os.Lstat(config); err != nil || !os.SameFile(before, after) {
		t.Fatal("ancestor sync failure replaced existing config")
	}
	if after, err := os.Lstat(realms); err != nil || !os.SameFile(keep, after) {
		t.Fatal("ancestor sync failure removed a pre-existing directory")
	}
	for _, path := range []string{filepath.Join(account, "owner.token"), filepath.Join(realms, "default")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("ancestor sync failure left an uncommitted path: %s", path)
		}
	}
}

func TestHostedProvisionDirectoryParentsSync(t *testing.T) {
	t.Run("journal", func(t *testing.T) {
		home := configTestHome(t)
		journal := filepath.Join(home, "journal")
		journals := filepath.Join(journal, "account-provision")
		signInCheck(t, os.Mkdir(journal, 0o700))
		checkSyncs := recordProvisionParentSyncs(t, filepath.Join(journals, "test.json"), []string{journal, journals})
		_, _, err := BeginAccountProvisionJournal("test", testAccountProvisionFingerprint)
		signInCheck(t, err)
		checkSyncs()
	})
	t.Run("credential", func(t *testing.T) {
		home := configTestHome(t)
		record, _, err := BeginAccountProvisionJournal("test", testAccountProvisionFingerprint)
		signInCheck(t, err)
		signInCheck(t, SaveAccountProvisionCredential("test", testAccountProvisionFingerprint, record.ProvisionID,
			testProvisionAccountID, testProvisionOperatorToken))
		tokens := filepath.Join(home, "tokens")
		accounts := filepath.Join(tokens, "accounts")
		account := filepath.Join(accounts, "test")
		signInCheck(t, os.MkdirAll(accounts, 0o700))
		checkSyncs := recordProvisionParentSyncs(t, filepath.Join(home, "config.json"), []string{tokens, accounts, account})
		signInCheck(t, SaveProvisionedAccountDurable("test", Account{ID: testProvisionAccountID}, testProvisionOperatorToken))
		checkSyncs()
	})
}

func TestHostedProvisionDirectoryParentSyncFailure(t *testing.T) {
	home := configTestHome(t)
	journal := filepath.Join(home, "journal")
	signInCheck(t, os.Mkdir(journal, 0o700))
	before, err := os.Lstat(journal)
	signInCheck(t, err)
	useProvisionParentSync(t, func(parent string) error {
		if parent == journal {
			return errors.New("journal parent sync failed")
		}
		return syncAccountProvisionJournalDirectory(parent)
	})
	if _, _, err := BeginAccountProvisionJournal("test", testAccountProvisionFingerprint); !errors.Is(err, ErrAccountProvisionJournalStorage) {
		t.Fatalf("journal parent sync failure got %v, want journal storage error", err)
	}
	if _, err := os.Lstat(filepath.Join(journal, "account-provision", "test.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("journal parent sync failure left a journal record")
	}
	if after, err := os.Lstat(journal); err != nil || !os.SameFile(before, after) {
		t.Fatal("journal parent sync failure removed a pre-existing directory")
	}
}
