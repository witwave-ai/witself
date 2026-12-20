package local

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/witwave-ai/witself/internal/token"
)

// ValidName reports whether name is a local account selector.
func ValidName(name string) bool { return namePattern.MatchString(name) }

// LocalSignInFree checks the complete destination before installation. In
// particular it must work without creating the CLI home or taking a lock.
//
//revive:disable-next-line:exported LocalSignInFree pairs with SaveLocalSignIn and distinguishes local from hosted sign-in.
func LocalSignInFree(name string) error {
	home, _, err := accountProvisionJournalLocation(name)
	if err != nil {
		return err
	}
	return freeSignIn(home, name)
}

func freeSignIn(home, name string) error {
	tokens := filepath.Join(home, "tokens")
	accounts := filepath.Join(tokens, "accounts")
	dir := filepath.Join(accounts, name)
	realms := filepath.Join(dir, "realms")
	realm := filepath.Join(realms, "default")
	for _, path := range []string{
		home, filepath.Join(home, "journal"), filepath.Join(home, "journal", "account-provision"),
		tokens, accounts, dir, realms, realm, filepath.Join(realm, "agents"),
	} {
		if err := validateAccountProvisionJournalDirectories(home, path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return ErrAccountProvisionJournalUnsafe
		}
	}
	cfg, _, err := readProvisionConfig(home)
	if err != nil || validateRoutes(cfg) != nil {
		return ErrAccountProvisionJournalInvalid
	}
	if _, bound := cfg.Accounts[name]; bound {
		return ErrNameTaken
	}
	// Check the exact publication paths too. Even an empty directory at
	// default.token would prevent the no-replace link after installation.
	for _, path := range []string{
		filepath.Join(accounts, name+".token"),
		filepath.Join(dir, "owner.token"),
		filepath.Join(realm, "agents", "default.token"),
	} {
		if _, err := os.Lstat(path); err == nil {
			return ErrNameTaken
		} else if !errors.Is(err, os.ErrNotExist) {
			return ErrAccountProvisionJournalStorage
		}
	}
	files, err := agentTokenFiles(dir)
	if err != nil {
		return ErrAccountProvisionJournalStorage
	}
	if len(files.paths) != 0 {
		return ErrNameTaken
	}
	return nil
}

// SaveLocalSignIn publishes both credentials before making the route visible.
func SaveLocalSignIn(name string, account Account, operatorToken, agentToken string) error {
	return saveLocalSignIn(name, account, operatorToken, agentToken, func(string) error { return nil })
}

func saveLocalSignIn(name string, account Account, operatorToken, agentToken string, step func(string) error) error {
	operator, _, opErr := token.Parse(operatorToken)
	agent, _, agentErr := token.Parse(agentToken)
	if opErr != nil || operator != token.KindOperator || agentErr != nil || agent != token.KindAgent ||
		strings.TrimSpace(operatorToken) != operatorToken || strings.TrimSpace(agentToken) != agentToken ||
		!accountProvisionAccountIDPattern.MatchString(account.ID) || account.Route == nil || account.Route.Validate() != nil {
		return ErrAccountProvisionJournalInvalid
	}
	home, journal, err := accountProvisionJournalLocation(name)
	if err != nil {
		return err
	}
	if err := ensureAccountProvisionJournalDirectories(home, filepath.Dir(journal)); err != nil {
		return err
	}
	lock, err := acquireAccountProvisionJournalLock(home, filepath.Dir(journal))
	if err != nil {
		return err
	}
	defer lock.release()
	if err := freeSignIn(home, name); err != nil {
		return err
	}
	dir := filepath.Join(home, "tokens", "accounts", name)
	agents := filepath.Join(dir, "realms", "default", "agents")
	var created, published []string
	for path := agents; path != filepath.Dir(dir); path = filepath.Dir(path) {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			created = append(created, path)
		}
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		for _, path := range published {
			if info, err := os.Lstat(path); err == nil {
				_ = removeAccountProvisionPrivateFile(path, info)
			}
		}
		for _, path := range created {
			_ = os.Remove(path)
		}
	}()
	if err := ensurePrivateProvisionDirectory(home, agents); err != nil {
		return err
	}
	for _, file := range []struct{ stage, path, value string }{
		{"agent", filepath.Join(agents, "default.token"), agentToken},
		{"operator", filepath.Join(dir, "owner.token"), operatorToken},
	} {
		if step(file.stage) != nil {
			return ErrAccountProvisionJournalStorage
		}
		raw := []byte(file.value + "\n")
		err := publishPrivateProvisionFileNoReplace(file.path, raw)
		clear(raw)
		if err == nil {
			err = step(file.stage + "-linked")
		}
		if errors.Is(err, ErrNameTaken) {
			return err
		}
		// A directory sync can fail after publication.
		published = append(published, file.path)
		if err != nil {
			return ErrAccountProvisionJournalStorage
		}
	}
	if step("config") != nil {
		return ErrAccountProvisionJournalStorage
	}
	// Other commands change the configuration without this lock. Read it only
	// now, so that what they wrote while the tokens were saved is kept.
	cfg, _, err := readProvisionConfig(home)
	if err != nil {
		return ErrAccountProvisionJournalStorage
	}
	if _, bound := cfg.Accounts[name]; bound {
		return ErrNameTaken
	}
	cfg.Accounts[name] = account
	if replaceProvisionConfig(home, cfg) != nil || step("renamed") != nil {
		// The rename, not its subsequent sync, commits the sign-in.
		current, _, err := readProvisionConfig(home)
		if err != nil || !reflect.DeepEqual(current.Accounts[name], account) {
			return ErrAccountProvisionJournalStorage
		}
	}
	committed = true
	return nil
}

// tokenFiles records only known credential names and their real directories.
// Remove directories in reverse order so unknown files keep their parents.
type tokenFiles struct {
	paths, dirs []string
}

func realDirectory(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.IsDir() && info.Mode()&os.ModeSymlink == 0, nil
}

func (files *tokenFiles) collect(dir string, agents bool) error {
	ok, err := realDirectory(dir)
	if err != nil || !ok {
		return err
	}
	files.dirs = append(files.dirs, dir)
	return files.list(dir, agents)
}

func (files *tokenFiles) list(dir string, agents bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() && (strings.HasPrefix(name, ".account-token-") || agents && strings.HasSuffix(name, ".token")) {
			files.paths = append(files.paths, filepath.Join(dir, name))
		}
	}
	return nil
}

func agentTokenFiles(dir string) (tokenFiles, error) {
	var files tokenFiles
	realms := filepath.Join(dir, "realms")
	ok, err := realDirectory(realms)
	if err != nil {
		return files, err
	}
	if ok {
		files.dirs = append(files.dirs, realms)
		entries, err := os.ReadDir(realms)
		if err != nil {
			return files, err
		}
		for _, entry := range entries {
			realm := filepath.Join(realms, entry.Name())
			ok, err := realDirectory(realm)
			if err != nil {
				return files, err
			}
			if ok {
				files.dirs = append(files.dirs, realm)
				if err := files.collect(filepath.Join(realm, "agents"), true); err != nil {
					return files, err
				}
			}
		}
	}
	err = files.collect(filepath.Join(dir, "agents"), true)
	return files, err
}

func accountTokenFiles(name string, includeOwner bool) (tokenFiles, error) {
	var files tokenFiles
	home, err := root()
	if err != nil {
		return files, err
	}
	accounts := filepath.Join(home, "tokens", "accounts")
	dir := filepath.Join(accounts, name)
	// The account's directory, or one above it, may be a link: every command
	// uses the tokens through it. Links below it are not followed.
	info, err := os.Stat(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return files, err
	}
	if err == nil && info.IsDir() {
		files, err = agentTokenFiles(dir)
		if err != nil {
			return files, err
		}
		if includeOwner {
			slices.Reverse(files.dirs)
			if err := files.list(dir, false); err != nil {
				return files, err
			}
		}
	}
	if includeOwner {
		files.paths = append(files.paths, filepath.Join(dir, "owner.token"), filepath.Join(accounts, name+".token"))
		files.dirs = append(files.dirs, dir)
	}
	return files, nil
}

// AgentTokensLeft recognizes an interrupted save or deletion without a binding.
func AgentTokensLeft(name string) bool {
	if !ValidName(name) {
		return false
	}
	files, err := accountTokenFiles(name, false)
	return err == nil && len(files.paths) != 0
}
