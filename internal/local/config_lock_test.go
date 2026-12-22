package local

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const configLockRounds = 20

type configWriter struct {
	name          string
	before, after Account // zero means absent
	run           func(string) error
}

func configWriters() []configWriter {
	old := Account{ID: "acc_old"}
	email := Account{ID: old.ID, Email: "new@example.invalid"}
	routed := Account{ID: old.ID, Route: signInTestAccount().Route}
	provisioned := Account{ID: testProvisionAccountID}
	return []configWriter{
		{"Save", Account{}, old, func(n string) error { return Save(n, old, signInOperator) }},
		{"SetRoute", old, routed, func(n string) error { return SetRoute(n, routed.Route) }},
		{"SetEmail", old, email, func(n string) error { return SetEmail(n, email.Email) }},
		{"Delete", old, Account{}, Delete},
		{"SaveProvisionedAccountDurable", Account{}, provisioned, func(n string) error {
			return SaveProvisionedAccountDurable(n, provisioned, testProvisionOperatorToken)
		}},
		{"SaveLocalSignIn", Account{}, signInTestAccount(), func(n string) error {
			return SaveLocalSignIn(n, signInTestAccount(), signInOperator, signInAgent)
		}},
		{"RefreshHostedToken", old, old, func(n string) error { return RefreshHostedToken(n, old.ID, signInOperator) }},
	}
}

func (w configWriter) journaled() bool {
	return w.name == "SaveProvisionedAccountDurable" || w.name == "SaveLocalSignIn"
}

func configTestHome(t *testing.T) string {
	t.Helper()
	home := privateAccountProvisionTestHome(t)
	t.Setenv("WITSELF_HOME", home)
	t.Setenv("DSH_HOME", t.TempDir())
	return home
}

func (w configWriter) prepare(t *testing.T, home, name string, cfg *Config) {
	t.Helper()
	if w.before.ID != "" {
		cfg.Accounts[name] = w.before
	}
	switch w.name {
	case "SaveProvisionedAccountDurable":
		record, _, err := BeginAccountProvisionJournal(name, testAccountProvisionFingerprint)
		signInCheck(t, err)
		signInCheck(t, SaveAccountProvisionCredential(name, testAccountProvisionFingerprint,
			record.ProvisionID, testProvisionAccountID, testProvisionOperatorToken))
	case "RefreshHostedToken":
		signInCheck(t, ensurePrivateProvisionDirectory(home, filepath.Join(home, "tokens", "accounts", name)))
	case "Delete":
		path, err := TokenPath(name)
		signInCheck(t, err)
		signInCheck(t, ensurePrivateProvisionDirectory(home, filepath.Dir(path)))
		signInCheck(t, writeAccountProvisionPrivateTestFile(path, []byte("fixture")))
	}
}

func checkConfigToken(t *testing.T, path string, want bool) {
	t.Helper()
	info, err := os.Stat(path)
	if want && (err != nil || !info.Mode().IsRegular() || info.Size() == 0) || !want && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected token present=%t", want)
	}
}

func (w configWriter) check(t *testing.T, name string, cfg *Config) {
	t.Helper()
	got, bound := cfg.Accounts[name]
	if bound != (w.after.ID != "") || !reflect.DeepEqual(got, w.after) {
		t.Fatalf("%s lost its change to %s", w.name, name)
	}
	if w.name != "SetRoute" && w.name != "SetEmail" {
		path, err := TokenPath(name)
		signInCheck(t, err)
		checkConfigToken(t, path, bound)
	}
	if w.name == "SaveLocalSignIn" {
		path, err := AgentTokenPath(name, "default", "default")
		signInCheck(t, err)
		checkConfigToken(t, path, true)
	}
}

func runConfigPair(a, b func() error) (error, error) {
	var ready sync.WaitGroup
	ready.Add(2)
	start := make(chan struct{})
	run := func(f func() error) <-chan error {
		done := make(chan error, 1)
		go func() {
			ready.Done()
			<-start
			done <- f()
		}()
		return done
	}
	first, second := run(a), run(b)
	ready.Wait()
	close(start)
	return <-first, <-second
}

func TestConfigLockPairs(t *testing.T) {
	writers := configWriters()
	for i, a := range writers {
		for _, b := range writers[i:] {
			t.Run(a.name+"-"+b.name, func(t *testing.T) {
				if runtime.GOOS == "windows" && a.journaled() != b.journaled() && b.name != "RefreshHostedToken" {
					// Some Windows configurations cannot mix ordinary temp-file ACLs
					// and protected journal ACLs even with sequential writes.
					home := configTestHome(t)
					signInCheck(t, write(&Config{Accounts: map[string]Account{}}))
					if _, _, err := readProvisionConfig(home); errors.Is(err, ErrAccountProvisionJournalUnsafe) {
						t.Skip("journal refuses the ordinary config ACL even without contention")
					}
				}
				for round := range configLockRounds {
					home := configTestHome(t)
					cfg := &Config{Accounts: map[string]Account{}}
					a.prepare(t, home, "first", cfg)
					b.prepare(t, home, "second", cfg)
					signInCheck(t, replaceProvisionConfig(home, cfg))
					left, right := runConfigPair(func() error { return a.run("first") }, func() error { return b.run("second") })
					if left != nil || right != nil {
						t.Fatalf("round %d: writer failed (first=%v second=%v)", round, left, right)
					}
					got, err := Load()
					signInCheck(t, err)
					a.check(t, "first", got)
					b.check(t, "second", got)
				}
			})
		}
	}
}

func TestConfigLockSaveDeleteSameName(t *testing.T) {
	for round := range configLockRounds {
		configTestHome(t)
		if round%2 != 0 {
			signInCheck(t, Save("same", Account{ID: "old"}, signInOperator))
		}
		save, del := runConfigPair(
			func() error { return Save("same", Account{ID: "new"}, signInOperator) },
			func() error { return Delete("same") },
		)
		signInCheck(t, del)
		if save != nil && (!errors.Is(save, ErrNameTaken) || round%2 == 0) {
			t.Fatal("unexpected save refusal")
		}
		cfg, err := Load()
		signInCheck(t, err)
		acct, bound := cfg.Accounts["same"]
		if bound && (acct.ID != "new" || save != nil) || !bound && round%2 != 0 && save == nil {
			t.Fatal("save and delete did not produce a serial outcome")
		}
		path, err := TokenPath("same")
		signInCheck(t, err)
		checkConfigToken(t, path, bound)
	}
}

func checkJournalHeld(t *testing.T, home string) {
	t.Helper()
	path := filepath.Join(home, "journal", "account-provision", accountProvisionJournalLockFile)
	file, _, err := openLocalLockFileNoFollow(path, false)
	if err != nil {
		t.Error("config lock attempted before opening journal lock")
		return
	}
	defer func() { _ = file.Close() }()
	locked, err := tryLockLocalFile(file)
	if err != nil || locked {
		t.Error("journal lock not held while waiting for config lock")
	}
}

func TestConfigLockBeforeRead(t *testing.T) {
	for _, w := range configWriters() {
		t.Run(w.name, func(t *testing.T) {
			home := configTestHome(t)
			cfg := &Config{Accounts: map[string]Account{}}
			w.prepare(t, home, "test", cfg)
			// No writer can succeed if it reads this version.
			signInCheck(t, writeAccountProvisionPrivateTestFile(filepath.Join(home, "config.json"), []byte("{")))
			file, _, err := openLocalLockFileNoFollow(filepath.Join(home, "config.lock"), true)
			signInCheck(t, err)
			defer func() { _ = file.Close() }()
			signInCheck(t, lockLocalFile(file))
			synctest.Test(t, func(t *testing.T) {
				done := make(chan error, 1)
				go func() { done <- w.run("test") }()
				time.Sleep(256 * time.Millisecond) // advance the fake clock past the initial backoff
				synctest.Wait()                    // the writer must be sleeping between attempts
				select {
				case <-done:
					t.Fatal("writer passed the held config lock before the first read")
				default:
				}
				if w.journaled() {
					checkJournalHeld(t, home)
				}
				signInCheck(t, replaceProvisionConfig(home, cfg))
				signInCheck(t, unlockLocalFile(file))
				released := time.Now()
				if err := <-done; err != nil {
					t.Fatalf("writer did not use the configuration published under lock: %v", err)
				}
				if time.Since(released) > 50*time.Millisecond {
					t.Fatal("retry step exceeded 50 ms of simulated time")
				}
			})
			got, err := Load()
			signInCheck(t, err)
			w.check(t, "test", got)
		})
	}
}

func TestConfigLockFirstWrite(t *testing.T) {
	home := missingAccountProvisionTestHome(t)
	t.Setenv("WITSELF_HOME", home)
	t.Setenv("DSH_HOME", t.TempDir())
	if Save("bad!", Account{}, signInOperator) == nil || SetEmail("missing", "x") == nil ||
		SetRoute("missing", nil) == nil || RefreshHostedToken("missing", "old", signInOperator) == nil {
		t.Fatal("expected refusal")
	}
	signInCheck(t, Available("new"))
	if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("refusal or availability check created a home")
	}
	signInCheck(t, Save("new", Account{ID: "new"}, signInOperator))
	path := filepath.Join(home, "config.lock")
	before, err := os.Stat(path)
	if err != nil || !before.Mode().IsRegular() || before.Size() != 0 || runtime.GOOS != "windows" && before.Mode().Perm() != 0600 {
		t.Fatal("missing or invalid lock file after first save")
	}
	signInCheck(t, Delete("new"))
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) || after.Size() != 0 {
		t.Fatal("lock file removed, replaced or written")
	}
}

func shortConfigLockWait(t *testing.T) {
	t.Helper()
	original := configLockWait
	t.Cleanup(func() { configLockWait = original })
	configLockWait = 125 * time.Millisecond
}
