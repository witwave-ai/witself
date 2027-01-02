// Package local tracks this machine's named accounts. A local name binds an
// account id and its operator token, so commands can say --account NAME (or
// nothing at all, which means the name "default") instead of carrying
// --endpoint/--token-file ceremony. Nothing here is server-side: local names
// are how ONE MACHINE keeps track of its accounts.
//
// Hosted cell endpoints are resolved through the control plane directory, so
// migrated accounts keep working with no local edits. An optional connection
// route binds an account to a local cell instead.
//
// Layout (WITSELF_HOME overrides ~/.witself):
//
//	~/.witself/config.json                                                     non-secret bindings, CLI-managed
//	~/.witself/tokens/accounts/<name>/owner.token                              the owner's operator token, 0600
//	~/.witself/tokens/accounts/<name>/realms/<realm>/agents/<agent>.token      agent tokens, 0600
//
// Each account gets a directory so future per-operator tokens have a home
// beside the owner's. (One legacy generation is still read: the flat
// accounts/<name>.token files written before the per-account directories.)
//
// The name "default" is what commands use when no --account flag and no
// WITSELF_ACCOUNT env are given. There is no separate default pointer: the
// name IS the defaultness.
package local

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"syscall"
)

// namePattern: lowercase letters, digits, hyphens. No underscore — so a raw
// account id (acc_...) can never collide with a local name.
var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// ValidName reports whether name is a valid local account name.
func ValidName(name string) bool { return namePattern.MatchString(name) }

// Account is one named binding (the non-secret half).
type Account struct {
	ID    string `json:"id"`
	Email string `json:"email,omitempty"`
	Route *Route `json:"route,omitempty"`
}

// Config is the CLI-managed local configuration file.
type Config struct {
	Accounts map[string]Account `json:"accounts"`
}

// ErrNameTaken is returned by Save for an already-used name — never silently
// overwrite a binding (that orphans the old account's credential).
var ErrNameTaken = errors.New("local account name already exists")

func root() (string, error) {
	if r := os.Getenv("WITSELF_HOME"); r != "" {
		return r, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".witself"), nil
}

// Home returns the local Witself state directory. Integrations use the same
// WITSELF_HOME override as account and token storage.
func Home() (string, error) {
	return root()
}

func configPath() (string, error) {
	r, err := root()
	if err != nil {
		return "", err
	}
	return filepath.Join(r, "config.json"), nil
}

// TokenPath returns where the named account's owner token lives.
func TokenPath(name string) (string, error) {
	r, err := root()
	if err != nil {
		return "", err
	}
	return filepath.Join(r, "tokens", "accounts", name, "owner.token"), nil
}

// AgentTokenPath returns the canonical realm-scoped token path for a named
// agent. Every component is a local selector, not a server-side identity
// claim; the token loaded from the path remains the authenticated identity.
func AgentTokenPath(account, realm, agent string) (string, error) {
	for label, value := range map[string]string{
		"account": account,
		"realm":   realm,
		"agent":   agent,
	} {
		if !namePattern.MatchString(value) {
			return "", fmt.Errorf("invalid local %s name %q (lowercase letters, digits, hyphens)", label, value)
		}
	}
	r, err := root()
	if err != nil {
		return "", err
	}
	return filepath.Join(r, "tokens", "accounts", account, "realms", realm, "agents", agent+".token"), nil
}

// legacyAgentTokenPath is the pre-realm agent token layout emitted by the
// first token-create implementation. Reads retain this fallback so upgrading
// the CLI does not strand an existing agent credential.
func legacyAgentTokenPath(account, agent string) (string, error) {
	r, err := root()
	if err != nil {
		return "", err
	}
	return filepath.Join(r, "tokens", "accounts", account, "agents", agent+".token"), nil
}

// ReadAgentToken loads a named agent's credential from the canonical path,
// falling back to the original account-level agent path. The returned path is
// the file that supplied the credential and is safe to report in errors.
func ReadAgentToken(account, realm, agent string) (token, path string, err error) {
	tp, err := AgentTokenPath(account, realm, agent)
	if err != nil {
		return "", "", err
	}
	b, err := os.ReadFile(tp)
	if errors.Is(err, os.ErrNotExist) {
		lp, lerr := legacyAgentTokenPath(account, agent)
		if lerr == nil {
			if lb, lerr := os.ReadFile(lp); lerr == nil {
				tok := strings.TrimSpace(string(lb))
				if tok == "" {
					return "", "", fmt.Errorf("agent token file %s is empty", lp)
				}
				return tok, lp, nil
			}
		}
	}
	if err != nil {
		return "", "", fmt.Errorf("agent token %s: %w", tp, err)
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", "", fmt.Errorf("agent token file %s is empty", tp)
	}
	return tok, tp, nil
}

// AgentNames lists locally stored agent credentials for one account realm.
// It includes the legacy pre-realm directory so upgrades can infer the same
// unambiguous agent that ReadAgentToken can load.
func AgentNames(account, realm string) ([]string, error) {
	probe, err := AgentTokenPath(account, realm, "agent")
	if err != nil {
		return nil, err
	}
	r, err := root()
	if err != nil {
		return nil, err
	}
	dirs := []string{
		filepath.Dir(probe),
		filepath.Join(r, "tokens", "accounts", account, "agents"),
	}
	names := map[string]bool{}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.IsDir() || filepath.Ext(entry.Name()) != ".token" {
				continue
			}
			name := strings.TrimSuffix(entry.Name(), ".token")
			if namePattern.MatchString(name) {
				names[name] = true
			}
		}
	}
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

// legacyTokenPath is the flat pre-directory layout, still honored on reads.
func legacyTokenPath(name string) (string, error) {
	r, err := root()
	if err != nil {
		return "", err
	}
	return filepath.Join(r, "tokens", "accounts", name+".token"), nil
}

// readTokenFile reads the named account's token, preferring the per-account
// directory and falling back to the legacy flat file.
func readTokenFile(name string) (string, string, error) {
	tp, err := TokenPath(name)
	if err != nil {
		return "", "", err
	}
	b, err := os.ReadFile(tp)
	if errors.Is(err, os.ErrNotExist) {
		if lp, lerr := legacyTokenPath(name); lerr == nil {
			if lb, lerr := os.ReadFile(lp); lerr == nil {
				return string(lb), lp, nil
			}
		}
	}
	if err != nil {
		return "", "", err
	}
	return string(b), tp, nil
}

// Load reads the config; a missing file is an empty config.
func Load() (*Config, error) {
	p, err := configPath()
	if err != nil {
		return nil, err
	}
	file, err := openSettingsFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return &Config{Accounts: map[string]Account{}}, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	b, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", p, err)
	}
	if cfg.Accounts == nil {
		cfg.Accounts = map[string]Account{}
	}
	if err := validateRoutes(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func write(cfg *Config) error {
	return writeWithRename(cfg, replacePrivateStoreFile)
}

// writeWithRename exposes the commit boundary to tests without replacing a
// process-global filesystem operation. Readers see either complete version.
func writeWithRename(cfg *Config, rename func(string, string) error) error {
	if err := validateRoutes(cfg); err != nil {
		return err
	}
	p, err := configPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	create := os.CreateTemp
	if keepsPrivateFiles(filepath.Dir(p)) {
		create = createAccountProvisionPrivateTemp
	}
	_, err = replaceFile(p, ".config-*.tmp", append(b, '\n'), create, rename)
	return err
}

// replaceFile writes and flushes a temporary file beside path, then renames it
// over path. refused means that the temporary file could not be created or
// renamed, as opposed to a failure to write, flush or close it.
func replaceFile(path, pattern string, raw []byte, create func(string, string) (*os.File, error), rename func(string, string) error) (refused bool, err error) {
	tmp, err := create(filepath.Dir(path), pattern)
	if err != nil {
		return true, err
	}
	defer func() {
		if err != nil {
			_ = os.Truncate(tmp.Name(), 0) // The folder can forbid the removal.
		}
		_ = os.Remove(tmp.Name())
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	err = rename(tmp.Name(), path)
	return err != nil, err
}

// writeTokenFile replaces path. Where the folder is closed or the file is a
// mount of its own, it writes into the file, but never after another failure:
// on a full disk that would lose the old token as well.
func writeTokenFile(path, token string, create func(string, string) (*os.File, error), rename func(string, string) error) error {
	raw := []byte(token + "\n")
	refused, err := replaceFile(path, ".account-token-*.tmp", raw, create, rename)
	if refused {
		if info, statErr := os.Lstat(path); statErr == nil && info.Mode().IsRegular() {
			err = overwriteFile(path, raw)
		}
	}
	return err
}

func overwriteFile(path string, raw []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if _, err = file.Write(raw); err == nil {
		err = file.Truncate(int64(len(raw)))
	}
	return finishTokenFile(file, err)
}

// ErrTokenNotFlushed means that the file holds the whole token. To show the
// token as well would only make a second copy.
var ErrTokenNotFlushed = errors.New("the file holds the token, but the disk has not confirmed it")

// Variables, so that a test can let a flush fail, and can see which function
// made a temporary file: only on Windows does the file itself show that.
var (
	syncTokenFile          = (*os.File).Sync
	syncTokenFolder        = syncAccountProvisionJournalDirectory
	createPrivateTokenTemp = createAccountProvisionPrivateTemp
)

// finishTokenFile flushes a regular file, unless writing it failed, and closes
// it. Some file systems cannot flush and say so, and a network file system can
// say only here that a write did not fit.
func finishTokenFile(file *os.File, err error) error {
	var flushErr error
	if info, statErr := file.Stat(); err == nil && statErr == nil && info.Mode().IsRegular() {
		flushErr = syncTokenFile(file)
	}
	err = errors.Join(err, file.Close())
	if err != nil || flushErr == nil || errors.Is(flushErr, os.ErrPermission) ||
		errors.Is(flushErr, errors.ErrUnsupported) || errors.Is(flushErr, syscall.EINVAL) {
		return err
	}
	if didNotFit(flushErr) {
		return flushErr
	}
	return fmt.Errorf("%w: %w", ErrTokenNotFlushed, flushErr)
}

// didNotFit reports whether a flush failed because the disk or the quota is
// full. Windows has its own numbers: handle 39, disk 112, quota 1295.
func didNotFit(err error) bool {
	var number syscall.Errno
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) ||
		runtime.GOOS == "windows" && errors.As(err, &number) && (number == 39 || number == 112 || number == 1295)
}

// WriteTokenFile writes a one-time token as os.WriteFile does, and flushes it.
// The file that is there stays: others can hold it open or have it mounted, and
// it has its own owner, access list and links. Without "create", Linux would
// not apply fs.protected_regular in a folder such as /tmp. An error of the
// folder is not reported, because the file holds the token by then.
func WriteTokenFile(path, token string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(token + "\n")
	err = finishTokenFile(file, err)
	if resolved, linkErr := filepath.EvalSymlinks(path); linkErr == nil {
		path = resolved
	}
	_ = syncTokenFolder(filepath.Dir(path))
	return err
}

// writeOwnerToken replaces a regular file, and on purpose also one of mode
// 0400: the folder is the program's own, and the old token is revoked. It
// writes through a link or a pipe, which stay. It also flushes the folders that
// MkdirAll may have just made, up to the parent of the state folder. An error of
// that is not reported: everybody reads the new token by then.
func writeOwnerToken(path, token string) error {
	dir := filepath.Dir(path)
	if err := makeTokenFolders(dir); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err == nil && !info.Mode().IsRegular() {
		return WriteTokenFile(path, token)
	}
	// On Windows a file of os.CreateTemp takes over what its folder lets others
	// read. It never replaces a file that can have rights of its own.
	create := os.CreateTemp
	if err == nil || keepsPrivateFiles(dir) {
		create = createPrivateTokenTemp
	}
	// The new file also belongs to the owner of the old one. Root can run this
	// for a person, for example in a container.
	err = writeTokenFile(path, token, func(dir, pattern string) (*os.File, error) {
		tmp, err := create(dir, pattern)
		if err == nil && info != nil {
			keepFileOwner(tmp, info)
		}
		return tmp, err
	}, os.Rename)
	if err != nil {
		return err
	}
	for range 5 { // the account's folder, accounts, tokens, the state folder and its parent
		_ = syncTokenFolder(dir)
		dir = filepath.Dir(dir)
	}
	return nil
}

func validateLocalName(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("invalid local account name %q (lowercase letters, digits, hyphens)", name)
	}
	return nil
}

// Available returns an error if the name is invalid or already taken.
func Available(name string) error {
	if err := validateLocalName(name); err != nil {
		return err
	}
	return checkNameFree(name)
}

func checkNameFree(name string) error {
	cfg, err := Load()
	if err != nil {
		return err
	}
	if _, ok := cfg.Accounts[name]; ok {
		return fmt.Errorf("%w: %q — pass --name to pick another", ErrNameTaken, name)
	}
	tp, err := TokenPath(name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(tp); err == nil {
		return fmt.Errorf("%w: token file %s", ErrNameTaken, tp)
	}
	if lp, err := legacyTokenPath(name); err == nil {
		if _, err := os.Stat(lp); err == nil {
			return fmt.Errorf("%w: token file %s", ErrNameTaken, lp)
		}
	}
	return nil
}

// Save records a new named account: token first (the secret), then the binding.
func Save(name string, acct Account, operatorToken string) error {
	if acct.Route != nil {
		if err := acct.Route.Validate(); err != nil {
			return err
		}
	}
	if err := validateLocalName(name); err != nil {
		return err
	}
	defer lockConfig(true)()
	if err := checkNameFree(name); err != nil {
		return err
	}
	tp, err := TokenPath(name)
	if err != nil {
		return err
	}
	// A token that only the disk has not confirmed gets its binding as well.
	tokenErr := writeOwnerToken(tp, operatorToken)
	if tokenErr != nil && !errors.Is(tokenErr, ErrTokenNotFlushed) {
		return tokenErr
	}
	cfg, err := Load()
	if err != nil {
		return err
	}
	cfg.Accounts[name] = acct
	if err := write(cfg); err != nil {
		return err
	}
	if home, err := root(); err == nil {
		_ = syncTokenFolder(home)
	}
	return tokenErr
}

// RefreshHostedToken replaces the stored token for an EXISTING binding — the
// recovery write path. Save refuses taken names; this is its counterpart.
// The caller's requests take time, so it refuses a name that now has a local
// route or binds another account: the stored token belongs to someone else.
func RefreshHostedToken(name, accountID, operatorToken string) error {
	defer lockConfig(false)()
	cfg, err := Load()
	if err != nil {
		return err
	}
	acct, ok := cfg.Accounts[name]
	if !ok {
		return fmt.Errorf("no local account named %q", name)
	}
	if acct.Route != nil || acct.ID != accountID {
		return fmt.Errorf("local account %q changed meanwhile and keeps its token", name)
	}
	tp, err := TokenPath(name)
	if err != nil {
		return err
	}
	if err := writeOwnerToken(tp, operatorToken); err != nil {
		return err
	}
	// A legacy flat file would now be stale; reads prefer the new path, but
	// clean it up anyway.
	if lp, err := legacyTokenPath(name); err == nil {
		_ = os.Remove(lp)
	}
	return nil
}

// SetEmail updates an existing binding's contact email — the local mirror of
// a server-side email change.
func SetEmail(name, email string) error {
	defer lockConfig(false)()
	cfg, err := Load()
	if err != nil {
		return err
	}
	a, ok := cfg.Accounts[name]
	if !ok {
		return fmt.Errorf("no local account named %q", name)
	}
	a.Email = email
	cfg.Accounts[name] = a
	return write(cfg)
}

// CheckDelete runs the local checks before an irreversible account close.
// Delete checks again under the lock after the request.
func CheckDelete(name string) error {
	return deleteWithWrite(name, nil, nil)
}

// Delete drops the binding before removing agent and operator credentials.
func Delete(name string) error {
	return DeleteIf(name, nil)
}

// ErrBindingChanged means the current binding did not match the caller's check.
var ErrBindingChanged = errors.New("local account binding changed")

// ErrPartialDeletion means the settings were saved but token cleanup failed.
var ErrPartialDeletion = errors.New("the binding was removed but token files may remain")

// DeleteIf requires the observed binding to still exist and match under
// the settings lock. Only a nil check allows unconditional cleanup.
// The check must not acquire locks or modify the account.
func DeleteIf(name string, same func(Account) bool) error {
	return deleteWithWrite(name, func(current Account, bound bool) bool {
		return same == nil || bound && same(current)
	}, write)
}

// A nil writer stops at the first change. Never hold the lock across a request.
func deleteWithWrite(name string, same func(Account, bool) bool, save func(*Config) error) error {
	if !ValidName(name) {
		return ErrAccountProvisionJournalInvalid
	}
	home, err := root()
	if err != nil {
		return err
	}
	unlock, err := requireConfigLock(true)
	if err != nil {
		return err
	}
	defer unlock()
	cfg, err := Load()
	if err != nil {
		return err
	}
	for other := range cfg.Accounts {
		if other != name && strings.EqualFold(name, other) {
			return fmt.Errorf("the settings bind %q, which differs only in case from the requested name; nothing was deleted. When no witself command is running, forget or rename the other spelling first, then try again", other)
		}
	}
	if current, bound := cfg.Accounts[name]; same != nil && !same(current, bound) {
		return ErrBindingChanged
	}
	files, err := accountTokenFiles(home, name, cfg)
	if err != nil || save == nil {
		return err
	}
	delete(cfg.Accounts, name)
	if err := save(cfg); err != nil {
		return err
	}

	// Token creation does not take the config lock. Pick up late publications
	// without rechecking neighbours or losing the original operator paths.
	late, err := accountTokenFiles(home, name, nil)
	if errors.Is(err, ErrTokenFolderUnsafe) {
		return fmt.Errorf("%w: the token folder contains a link", ErrPartialDeletion)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPartialDeletion, err)
	}
	var failures []error
	tried := make(map[string]bool)
	for _, path := range append(files.paths, late.paths...) {
		if tried[path] {
			continue
		}
		tried[path] = true
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, err)
		}
	}
	for _, dir := range append(late.dirs, files.dirs...) {
		_ = os.Remove(dir)
	}
	if err := errors.Join(failures...); err != nil {
		return fmt.Errorf("%w: %w", ErrPartialDeletion, err)
	}
	return nil
}

// ErrNoAccounts matches the ResolveAccount error of a computer without any
// local account. Its text says how to sign up and holds nothing private.
var ErrNoAccounts = errors.New("no local accounts")

type noAccountsError struct{ name, nameFlag string }

func (e *noAccountsError) Error() string {
	return fmt.Sprintf("no local account named %q (create one with `witself account create%s --email YOU@EXAMPLE.COM --accept-terms`; the terms are at https://self.witwave.ai/legal; or pass --endpoint/--token-file)", e.name, e.nameFlag)
}

func (*noAccountsError) Is(target error) bool { return target == ErrNoAccounts }

// ResolveAccount picks a named account — explicit flag, then WITSELF_ACCOUNT,
// then "default" — and returns its non-secret binding.
func ResolveAccount(explicit string) (name string, acct Account, err error) {
	name = explicit
	if name == "" {
		name = strings.TrimSpace(os.Getenv("WITSELF_ACCOUNT"))
	}
	if name == "" {
		name = "default"
	}
	cfg, err := Load()
	if err != nil {
		return "", Account{}, err
	}
	a, ok := cfg.Accounts[name]
	if !ok {
		// Someone who has an account under another name must not be told to
		// create a second one.
		if len(cfg.Accounts) > 0 {
			return "", Account{}, fmt.Errorf("no local account named %q (`witself account list` shows your accounts; choose one with --account NAME, or pass --endpoint/--token-file)", name)
		}
		nameFlag := ""
		if name != "default" {
			nameFlag = " --name " + name
		}
		return "", Account{}, &noAccountsError{name: name, nameFlag: nameFlag}
	}
	return name, a, nil
}

// Resolve returns a named account binding plus its owner/operator token.
func Resolve(explicit string) (name string, acct Account, operatorToken string, err error) {
	name, a, err := ResolveAccount(explicit)
	if err != nil {
		return "", Account{}, "", err
	}
	raw, tp, err := readTokenFile(name)
	if err != nil {
		return "", Account{}, "", fmt.Errorf("account %q token: %w", name, err)
	}
	tok := strings.TrimSpace(raw)
	if tok == "" {
		return "", Account{}, "", fmt.Errorf("account %q token file %s is empty", name, tp)
	}
	return name, a, tok, nil
}
