package local

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const (
	signInOperator = "witself_opr_fixture"
	signInAgent    = "witself_agt_fixture"
)

func signInTestAccount() Account {
	return Account{ID: "acc_abcdefghijklmnop", Route: &Route{Kind: "local", Endpoint: "http://127.0.0.1:4321"}}
}

func signInCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal("sign-in fixture operation failed")
	}
}

func signInCheckFiles(t *testing.T, home, name string, account Account, operator, agent string) {
	t.Helper()
	cfg, err := Load()
	signInCheck(t, err)
	if !reflect.DeepEqual(cfg.Accounts[name], account) {
		t.Fatal("binding differs")
	}
	dir := filepath.Join(home, "tokens", "accounts", name)
	for path, want := range map[string]string{
		filepath.Join(dir, "owner.token"):                                  operator,
		filepath.Join(dir, "realms", "default", "agents", "default.token"): agent,
	} {
		raw, err := os.ReadFile(path)
		if err != nil || string(raw) != want+"\n" {
			t.Fatal("credential bytes differ")
		}
		assertAccountProvisionPrivateTestPath(t, path, false)
		for parent := filepath.Dir(path); parent != home; parent = filepath.Dir(parent) {
			assertAccountProvisionPrivateTestPath(t, parent, true)
		}
	}
	assertAccountProvisionPrivateTestPath(t, filepath.Join(home, "config.json"), false)
}

func TestLocalSignInSave(t *testing.T) {
	home := privateAccountProvisionTestHome(t)
	t.Setenv("WITSELF_HOME", home)
	account := signInTestAccount()
	for _, bad := range []Account{{ID: "bad", Route: account.Route}, {ID: account.ID}, {ID: account.ID, Route: &Route{Kind: "local", Endpoint: "https://example.invalid"}}} {
		if SaveLocalSignIn("a", bad, signInOperator, signInAgent) == nil {
			t.Fatal("invalid account accepted")
		}
	}
	if SaveLocalSignIn("a", account, signInAgent, signInAgent) == nil || SaveLocalSignIn("a", account, signInOperator, signInOperator) == nil {
		t.Fatal("wrong token kind accepted")
	}
	signInCheck(t, SaveLocalSignIn("old", account, signInOperator, signInAgent))
	other := signInTestAccount()
	other.ID = "acc_bbcdefghijklmnop"
	signInCheck(t, SaveLocalSignIn("new", other, signInOperator+"2", signInAgent+"2"))
	if !errors.Is(SaveLocalSignIn("old", other, signInOperator+"2", signInAgent+"2"), ErrNameTaken) {
		t.Fatal("existing name accepted")
	}
	signInCheckFiles(t, home, "old", account, signInOperator, signInAgent)
	signInCheckFiles(t, home, "new", other, signInOperator+"2", signInAgent+"2")
	// No token remains to prevent publication. Only the check under the lock protects this name.
	signInCheck(t, os.RemoveAll(filepath.Join(home, "tokens", "accounts", "old")))
	if !errors.Is(SaveLocalSignIn("old", other, signInOperator, signInAgent), ErrNameTaken) {
		t.Fatal("binding alone was overwritten")
	}
	for _, rel := range []string{"a.token", "a/owner.token", "a/realms/default/agents/default.token", "a/agents/left.token"} {
		t.Run(rel, func(t *testing.T) {
			path := filepath.Join(home, "tokens", "accounts", rel)
			signInCheck(t, ensurePrivateProvisionDirectory(home, filepath.Dir(path)))
			if runtime.GOOS != "windows" {
				signInCheck(t, os.Symlink("missing", path))
				if !errors.Is(LocalSignInFree("a"), ErrNameTaken) || !errors.Is(SaveLocalSignIn("a", account, signInOperator, signInAgent), ErrNameTaken) {
					t.Fatal("dangling link counted as free")
				}
				signInCheck(t, os.Remove(path))
			}
			signInCheck(t, writeAccountProvisionPrivateTestFile(path, []byte("keep")))
			if !errors.Is(SaveLocalSignIn("a", account, signInOperator, signInAgent), ErrNameTaken) {
				t.Fatal("existing file accepted")
			}
			if raw, err := os.ReadFile(path); err != nil || string(raw) != "keep" {
				t.Fatal("existing file overwritten")
			}
			signInCheck(t, os.Remove(path))
		})
	}
	t.Run("blocked-destination", func(t *testing.T) {
		path := filepath.Join(home, "tokens", "accounts", "blocked", "realms", "default", "agents", "default.token")
		signInCheck(t, ensurePrivateProvisionDirectory(home, path))
		if !errors.Is(LocalSignInFree("blocked"), ErrNameTaken) {
			t.Fatal("blocked publication counted as free")
		}
	})
	// Different names meet only in the configuration. The lock keeps both.
	t.Run("together", func(t *testing.T) {
		for round := range 10 {
			names := []string{fmt.Sprintf("x%d", round), fmt.Sprintf("y%d", round), fmt.Sprintf("z%d", round)}
			out, start := make(chan error, len(names)), make(chan struct{})
			for _, name := range names {
				go func() {
					<-start
					out <- SaveLocalSignIn(name, account, signInOperator+name, signInAgent+name)
				}()
			}
			close(start)
			for range names {
				signInCheck(t, <-out)
			}
			for _, name := range names {
				signInCheckFiles(t, home, name, account, signInOperator+name, signInAgent+name)
			}
		}
	})
	t.Run("concurrent", func(t *testing.T) {
		type result struct {
			suffix string
			err    error
		}
		out := make(chan result, 2)
		start := make(chan struct{})
		for _, suffix := range []string{"1", "2"} {
			go func() {
				<-start
				out <- result{suffix, SaveLocalSignIn("race", account, signInOperator+suffix, signInAgent+suffix)}
			}()
		}
		close(start)
		first, second := <-out, <-out
		if first.err != nil {
			first, second = second, first
		}
		if first.err != nil || !errors.Is(second.err, ErrNameTaken) {
			t.Fatal("expected one winner and one name refusal")
		}
		signInCheckFiles(t, home, "race", account, signInOperator+first.suffix, signInAgent+first.suffix)
	})
}

func TestLocalSignInStops(t *testing.T) {
	for _, stop := range []string{"agent", "agent-sync", "agent-linked", "operator", "operator-sync", "operator-linked", "config", "renamed", "collision"} {
		t.Run(stop, func(t *testing.T) {
			home := privateAccountProvisionTestHome(t)
			t.Setenv("WITSELF_HOME", home)
			account := signInTestAccount()
			signInCheck(t, SaveLocalSignIn("other", account, signInOperator, signInAgent))
			before, err := os.ReadFile(filepath.Join(home, "config.json"))
			signInCheck(t, err)
			dir := filepath.Join(home, "tokens", "accounts", "test")
			owner := filepath.Join(dir, "owner.token")
			agent := filepath.Join(dir, "realms", "default", "agents", "default.token")
			hit := false
			err = saveLocalSignIn("test", account, signInOperator, signInAgent, func(stage string) error {
				if stage == "operator" {
					if _, err := os.Lstat(agent); err != nil {
						t.Fatal("agent was not published first")
					}
					if stop == "collision" {
						hit = true
						return writeAccountProvisionPrivateTestFile(owner, []byte("keep"))
					}
				}
				if stage == "config" {
					if _, err := os.Lstat(owner); err != nil {
						t.Fatal("operator missing before config")
					}
				}
				if stage == stop {
					if strings.HasSuffix(stage, "-sync") {
						path := agent
						if stage == "operator-sync" {
							path = owner
						}
						if _, err := os.Lstat(path); err != nil {
							t.Fatal("sync failure must follow publication")
						}
					}
					hit = true
					return errors.New("stop")
				}
				return nil
			})
			if !hit {
				t.Fatal("fault was not exercised")
			}
			signInCheckFiles(t, home, "other", account, signInOperator, signInAgent)
			if stop == "renamed" {
				if err != nil {
					t.Fatal("committed rename treated as failure")
				}
				signInCheckFiles(t, home, "test", account, signInOperator, signInAgent)
				return
			}
			if err == nil {
				t.Fatal("uncommitted save succeeded")
			}
			after, err := os.ReadFile(filepath.Join(home, "config.json"))
			if err != nil || string(before) != string(after) {
				t.Fatal("config changed before commit")
			}
			if _, err := os.Lstat(agent); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("agent left behind")
			}
			if stop == "collision" {
				if raw, err := os.ReadFile(owner); err != nil || string(raw) != "keep" {
					t.Fatal("unowned file removed")
				}
				return
			}
			if _, err := os.Lstat(owner); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("operator left behind")
			}
			if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("empty account tree left behind")
			}
		})
	}
}

// The configuration can be read but not replaced. The save must notice.
func TestLocalSignInConfigNotReplaced(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory modes do not stop this user")
	}
	home := privateAccountProvisionTestHome(t)
	t.Setenv("WITSELF_HOME", home)
	account := signInTestAccount()
	signInCheck(t, SaveLocalSignIn("other", account, signInOperator, signInAgent))
	err := saveLocalSignIn("test", account, signInOperator, signInAgent, func(stage string) error {
		if stage == "config" {
			return os.Chmod(home, 0500)
		}
		return nil
	})
	signInCheck(t, os.Chmod(home, 0700))
	if err == nil {
		t.Fatal("a configuration that was not written counted as a saved sign-in")
	}
	if _, err := os.Lstat(filepath.Join(home, "tokens", "accounts", "test")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("tokens left behind")
	}
	signInCheckFiles(t, home, "other", account, signInOperator, signInAgent)
}

// Delete must say so when a token stays, and it drops the binding first.
func TestDeleteReportsTokensThatStay(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory modes do not stop this user")
	}
	for _, mode := range []os.FileMode{0500, 0000} {
		t.Run(mode.String(), func(t *testing.T) {
			home := privateAccountProvisionTestHome(t)
			t.Setenv("WITSELF_HOME", home)
			signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
			agents := filepath.Join(home, "tokens", "accounts", "test", "realms", "default", "agents")
			signInCheck(t, os.Chmod(agents, mode))
			err := Delete("test")
			signInCheck(t, os.Chmod(agents, 0700))
			if err == nil || !AgentTokensLeft("test") {
				t.Fatal("a token that stayed was not reported")
			}
			cfg, err := Load()
			signInCheck(t, err)
			if _, bound := cfg.Accounts["test"]; bound != (mode == 0) {
				t.Fatal("binding must survive a failed scan but precede any file removal")
			}
			signInCheck(t, Delete("test"))
			if AgentTokensLeft("test") {
				t.Fatal("the second deletion left a token")
			}
		})
	}
}

// Only non-deleting writers proceed after the paused save's lock times out.
func TestLocalSignInKeepsOtherChanges(t *testing.T) {
	shortConfigLockWait(t)
	account := signInTestAccount()
	for name, change := range map[string]func() error{
		"forget": func() error { return Delete("other") },
		"route":  func() error { return SetRoute("other", &Route{Kind: "local", Endpoint: "http://127.0.0.1:2"}) },
		"email":  func() error { return SetEmail("other", "new@example.invalid") },
		"taken": func() error {
			cfg, err := Load()
			signInCheck(t, err)
			cfg.Accounts["test"] = Account{ID: "acc_bbcdefghijklmnop"}
			return write(cfg)
		},
	} {
		t.Run(name, func(t *testing.T) {
			home := privateAccountProvisionTestHome(t)
			t.Setenv("WITSELF_HOME", home)
			signInCheck(t, SaveLocalSignIn("other", account, signInOperator, signInAgent))
			var want *Config
			err := saveLocalSignIn("test", account, signInOperator, signInAgent, func(stage string) error {
				if stage != "config" {
					return nil
				}
				if name == "forget" {
					before := deletionSnapshot(t, home)
					checkDeleteLockRefusal(t, home, before, change(), true)
				} else {
					signInCheck(t, change())
				}
				var err error
				want, err = Load()
				signInCheck(t, err)
				return nil
			})
			if name == "taken" {
				if !errors.Is(err, ErrNameTaken) {
					t.Fatalf("overwrote a binding made during the save: %v", err)
				}
			} else {
				signInCheck(t, err)
				want.Accounts["test"] = account
			}
			got, err := Load()
			signInCheck(t, err)
			if !reflect.DeepEqual(got, want) {
				t.Fatal("the save undid another command's change")
			}
		})
	}
}

func TestLocalSignInFree(t *testing.T) {
	home := missingAccountProvisionTestHome(t)
	t.Setenv("WITSELF_HOME", home)
	signInCheck(t, LocalSignInFree("new"))
	if LocalSignInFree("../bad") == nil {
		t.Fatal("invalid name accepted")
	}
	if _, err := os.Lstat(home); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preflight created home")
	}
	private := privateAccountProvisionTestHome(t)
	t.Setenv("WITSELF_HOME", private)
	signInCheck(t, writeAccountProvisionPrivateTestFile(filepath.Join(private, "config.json"), []byte(`{"accounts":{"other":{"route":{"kind":"bad"}}}}`)))
	if LocalSignInFree("new") == nil {
		t.Fatal("invalid route accepted")
	}
	if runtime.GOOS == "windows" {
		return
	}
	for _, rel := range []string{".", "journal", "journal/account-provision", "tokens", "tokens/accounts", "tokens/accounts/new", "tokens/accounts/new/realms", "tokens/accounts/new/realms/default", "tokens/accounts/new/realms/default/agents"} {
		for _, kind := range []string{"public", "link"} {
			t.Run(rel+"/"+kind, func(t *testing.T) {
				home := filepath.Join(t.TempDir(), ".witself")
				t.Setenv("WITSELF_HOME", home)
				path := filepath.Join(home, rel)
				signInCheck(t, os.MkdirAll(filepath.Dir(path), 0700))
				if kind == "link" {
					signInCheck(t, os.Symlink(privateAccountProvisionTestHome(t), path))
				} else {
					signInCheck(t, os.Mkdir(path, 0700))
					signInCheck(t, os.Chmod(path, 0755))
				}
				if LocalSignInFree("new") == nil {
					t.Fatal("unsafe directory accepted")
				}
			})
		}
	}
}

func TestLocalSignInPublicationRace(t *testing.T) {
	for _, kind := range []string{"taken", "invalid-route"} {
		t.Run(kind, func(t *testing.T) {
			home := privateAccountProvisionTestHome(t)
			t.Setenv("WITSELF_HOME", home)
			t.Setenv("DSH_HOME", t.TempDir())
			dir := filepath.Join(home, "tokens", "accounts", "test")
			winner := signInTestAccount()
			winner.ID = "acc_bbcdefghijklmnop"
			var before []byte
			err := saveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent, func(step string) error {
				if step != "config" {
					return nil
				}
				cfg := &Config{Accounts: map[string]Account{}}
				if kind == "taken" {
					for path, value := range map[string]string{
						filepath.Join(dir, "owner.token"):                                  signInOperator + "2",
						filepath.Join(dir, "realms", "default", "agents", "default.token"): signInAgent + "2",
					} {
						// Keep both old inodes allocated until rollback.
						signInCheck(t, os.Rename(path, path+".old"))
						signInCheck(t, writeAccountProvisionPrivateTestFile(path, []byte(value+"\n")))
					}
					cfg.Accounts["test"] = winner
				} else {
					cfg.Accounts["other"] = Account{Route: &Route{Kind: "bad"}}
				}
				signInCheck(t, replaceProvisionConfig(home, cfg))
				var err error
				before, err = os.ReadFile(filepath.Join(home, "config.json"))
				return err
			})
			if kind == "taken" {
				if !errors.Is(err, ErrNameTaken) {
					t.Fatal("concurrent binding not refused")
				}
				signInCheckFiles(t, home, "test", winner, signInOperator+"2", signInAgent+"2")
			} else {
				if !errors.Is(err, ErrAccountProvisionJournalInvalid) {
					t.Fatal("invalid second route accepted")
				}
				if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("uncommitted sign-in survived")
				}
			}
			after, err := os.ReadFile(filepath.Join(home, "config.json"))
			if err != nil || string(before) != string(after) {
				t.Fatal("concurrent configuration overwritten")
			}
		})
	}
}

func TestDeleteTokenTempNames(t *testing.T) {
	home := privateAccountProvisionTestHome(t)
	t.Setenv("WITSELF_HOME", home)
	t.Setenv("DSH_HOME", t.TempDir())
	signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
	root := filepath.Join(home, "tokens", "accounts", "test")
	dirs := []string{root, filepath.Join(root, "realms", "default", "agents")}
	keep := []string{".account-token-", ".account-token-.tmp", ".account-token-a.tmp", ".account-token-1.tmp.keep", ".account-token-1.token", ".account-token-１２.tmp", ".account-token-" + strings.Repeat("A", 25) + ".tmp", ".account-token-" + strings.Repeat("1", 25) + "A.tmp"}
	remove := []string{".account-token-234.tmp", ".account-token-" + rand.Text() + ".tmp"}
	for _, dir := range dirs {
		for _, file := range append(slices.Clone(keep), remove...) {
			signInCheck(t, writeAccountProvisionPrivateTestFile(filepath.Join(dir, file), []byte("fixture")))
		}
	}
	signInCheck(t, Delete("test"))
	for _, dir := range dirs {
		for _, file := range keep {
			if data, err := os.ReadFile(filepath.Join(dir, file)); err != nil || string(data) != "fixture" {
				t.Fatal("prefix lookalike deleted")
			}
		}
		for _, file := range remove {
			if _, err := os.Lstat(filepath.Join(dir, file)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("temporary file remains")
			}
		}
	}
	// Windows commands write config.json without the private access list that a
	// local sign-in demands there.
	if runtime.GOOS != "windows" {
		signInCheck(t, LocalSignInFree("test"))
	}
}

func TestLocalSignInRechecksFiles(t *testing.T) {
	for _, file := range []string{"owner.token", "realms/default/agents/default.token"} {
		for _, change := range []string{"missing", "replaced", "linked"} {
			t.Run(file+"/"+change, func(t *testing.T) {
				if change == "linked" && runtime.GOOS == "windows" {
					t.Skip("symbolic links require a privilege")
				}
				home := configTestHome(t)
				signInCheck(t, SaveLocalSignIn("other", signInTestAccount(), signInOperator, signInAgent))
				config := filepath.Join(home, "config.json")
				before, err := os.ReadFile(config)
				signInCheck(t, err)
				dir := filepath.Join(home, "tokens", "accounts", "test")
				path := filepath.Join(dir, file)
				var replacement os.FileInfo
				err = saveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent, func(stage string) error {
					if stage != "config" {
						return nil
					}
					// Keep the original inode allocated through rollback.
					signInCheck(t, os.Rename(path, path+".old"))
					switch change {
					case "missing":
						return nil
					case "replaced":
						signInCheck(t, writeAccountProvisionPrivateTestFile(path, []byte("keep")))
					case "linked":
						signInCheck(t, os.Symlink(path+".old", path))
					}
					var statErr error
					replacement, statErr = os.Lstat(path)
					return statErr
				})
				if !errors.Is(err, ErrAccountProvisionJournalStorage) {
					t.Fatal("save accepted a changed publication")
				}
				after, err := os.ReadFile(config)
				if err != nil || string(after) != string(before) {
					t.Fatal("configuration changed")
				}
				for _, candidate := range []string{filepath.Join(dir, "owner.token"), filepath.Join(dir, "realms", "default", "agents", "default.token")} {
					info, err := os.Lstat(candidate)
					if candidate == path && change != "missing" {
						if err != nil || !os.SameFile(info, replacement) {
							t.Fatal("rollback removed the replacement")
						}
					} else if !errors.Is(err, os.ErrNotExist) {
						t.Fatal("rollback left a publication")
					}
				}
			})
		}
	}
}
