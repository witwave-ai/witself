package local

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/witwave-ai/witself/internal/token"
)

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
	files, err := accountTokenFiles(home, name, nil)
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
	defer lockConfig(false)()
	if err := freeSignIn(home, name); err != nil {
		return err
	}
	dir := filepath.Join(home, "tokens", "accounts", name)
	agents := filepath.Join(dir, "realms", "default", "agents")
	var created []string
	published := make(map[string]os.FileInfo, 2)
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
		for path, original := range published {
			if info, err := os.Lstat(path); err == nil && os.SameFile(original, info) {
				_ = removeAccountProvisionPrivateFile(path, original)
			}
		}
		for _, path := range created {
			if info, err := os.Lstat(path); err == nil && info.IsDir() {
				_ = os.Remove(path)
			}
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
		info, err := publishPrivateProvisionFileNoReplace(file.path, raw, func(dir string) error {
			if err := step(file.stage + "-sync"); err != nil {
				return err
			}
			return syncAccountProvisionJournalDirectory(dir)
		})
		clear(raw)
		// Publication precedes validation and directory sync.
		if info != nil {
			published[file.path] = info
		}
		if err == nil {
			err = step(file.stage + "-linked")
		}
		if errors.Is(err, ErrNameTaken) {
			return err
		}
		if err != nil {
			return ErrAccountProvisionJournalStorage
		}
	}
	if step("config") != nil {
		return ErrAccountProvisionJournalStorage
	}
	// The config lock is best effort. Recheck for changes during publication.
	cfg, _, err := readProvisionConfig(home)
	if err != nil || validateRoutes(cfg) != nil {
		return ErrAccountProvisionJournalInvalid
	}
	if _, bound := cfg.Accounts[name]; bound {
		return ErrNameTaken
	}
	for path, original := range published {
		info, err := os.Lstat(path)
		if err != nil || !os.SameFile(original, info) {
			return ErrAccountProvisionJournalStorage
		}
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

// ErrTokenFolderUnsafe prevents deletion through an ambiguous token directory.
var ErrTokenFolderUnsafe = errors.New("the token folder of this account contains a link or is shared with another account; nothing was deleted. If another account uses these files, first replace its link with a real copy of them, because this command deletes them. Remove any other link, then run the command again. Do not delete the files behind a link by hand")

// ErrTokenFolderUnchecked means a possible neighbour could not be examined.
var ErrTokenFolderUnchecked = errors.New("could not be checked; nothing was deleted")

// os.CreateTemp inserts digits, and the private Windows files use rand.Text.
var tokenTempName = regexp.MustCompile(`^\.account-token-([0-9]+|[A-Z2-7]{26})\.tmp$`)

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
	return checkDirectoryMode(path, info.Mode())
}

func checkDirectoryMode(path string, mode os.FileMode) (bool, error) {
	if mode&os.ModeSymlink != 0 {
		return false, ErrTokenFolderUnsafe
	}
	if mode.IsDir() {
		return true, nil
	}
	// Windows junctions can have neither the directory nor the symlink bit.
	target, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || target.IsDir() {
		return false, ErrTokenFolderUnsafe
	}
	return false, nil
}

func (files *tokenFiles) collectAgents(dir string) error {
	ok, err := realDirectory(dir)
	if err != nil || !ok {
		return err
	}
	files.dirs = append(files.dirs, dir)
	return files.list(dir, true)
}

func (files *tokenFiles) list(dir string, agents bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		known := agents && strings.HasSuffix(name, ".token")
		if strings.HasPrefix(name, ".account-token-") {
			known = tokenTempName.MatchString(name)
		}
		if !entry.IsDir() && known {
			files.paths = append(files.paths, filepath.Join(dir, name))
		}
	}
	return nil
}

func scanAgentDirectories(dir string, files *tokenFiles) error {
	realms := filepath.Join(dir, "realms")
	ok, err := realDirectory(realms)
	if err != nil {
		return err
	}
	if ok {
		files.dirs = append(files.dirs, realms)
		entries, err := os.ReadDir(realms)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			realm := filepath.Join(realms, entry.Name())
			ok, err := realDirectory(realm)
			if err != nil {
				return err
			}
			if ok {
				files.dirs = append(files.dirs, realm)
				if err := files.collectAgents(filepath.Join(realm, "agents")); err != nil {
					return err
				}
			}
		}
	}
	return files.collectAgents(filepath.Join(dir, "agents"))
}

// Follow the paths a neighbour uses for reads, including any links below its
// directory. Only readable file identities can establish a match.
func sharesAccountTokens(dir string, planned []os.FileInfo, account bool) (bool, error) {
	shared := func(path string) bool {
		info, err := os.Stat(path)
		if err != nil {
			return false
		}
		for _, original := range planned {
			if os.SameFile(original, info) {
				return true
			}
		}
		return false
	}
	if shared(dir+".token") || shared(filepath.Join(dir, "owner.token")) {
		return true, nil
	}
	list := func(rel string) ([]os.DirEntry, error) {
		path := filepath.Join(dir, rel)
		entries, err := os.ReadDir(path)
		if err != nil && account && !errors.Is(err, os.ErrNotExist) {
			// A lookup by name can still reach a token when listing is
			// denied. Keep the trailing dot to test search permission.
			if _, searchErr := os.Stat(path + string(os.PathSeparator) + "."); searchErr == nil {
				return nil, fmt.Errorf("token folder %q %w. Restore list permission on that folder (for example, chmod u+r on Unix), then try again", filepath.Join(filepath.Base(dir), rel), ErrTokenFolderUnchecked)
			}
		}
		return entries, nil
	}
	realms, err := list("realms")
	if err != nil {
		return false, err
	}
	dirs := []string{"operators", "agents"}
	for _, realm := range realms {
		dirs = append(dirs, filepath.Join("realms", realm.Name(), "agents"))
	}
	for _, rel := range dirs {
		entries, err := list(rel)
		if err != nil {
			return false, err
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".token") && shared(filepath.Join(dir, rel, entry.Name())) {
				return true, nil
			}
		}
	}
	return false, nil
}

// Include aliases and flat files for names no longer bound in config. The
// value marks a valid or bound name whose searchable folders must be listed.
func accountNeighbours(accounts string, cfg *Config) (map[string]bool, error) {
	entries, err := os.ReadDir(accounts)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("tokens/accounts %w", ErrTokenFolderUnchecked)
	}
	names := make(map[string]bool, len(entries))
	for _, entry := range entries {
		names[entry.Name()] = ValidName(entry.Name())
		// A flat file can have a nonstandard spelling. Never turn its
		// stem into a reference to this directory or its parent.
		if other, flat := strings.CutSuffix(entry.Name(), ".token"); flat && other != "." && filepath.IsLocal(other) {
			names[other] = ValidName(other)
		}
	}
	for other := range cfg.Accounts {
		if _, present := names[other]; present || ValidName(other) {
			names[other] = true
		}
	}
	return names, nil
}

func checkAccountDirectory(accounts, name string, info os.FileInfo, names map[string]bool, paths []string) error {
	var planned []os.FileInfo
	for _, path := range paths {
		if file, err := os.Stat(path); err == nil {
			planned = append(planned, file)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("token file %q %w", filepath.Base(path), ErrTokenFolderUnchecked)
		}
	}
	for other, account := range names {
		if other == name {
			continue
		}
		dir := filepath.Join(accounts, other)
		if strings.EqualFold(other, name) {
			own, ownErr := os.Lstat(filepath.Join(accounts, name))
			entry, entryErr := os.Lstat(dir)
			if ownErr == nil && entryErr == nil && os.SameFile(own, entry) {
				continue
			}
			// With no directory, a differently cased flat file may itself
			// be the selected file. Two distinct hard links would list both
			// spellings, even though SameFile would also match them.
			if _, exact := names[name+".token"]; !exact && errors.Is(entryErr, os.ErrNotExist) {
				if _, err := os.Lstat(filepath.Join(accounts, name+".token")); err == nil {
					continue
				}
			}
		}
		target, err := os.Stat(dir)
		if err == nil && target.IsDir() && account {
			// Looking up the entry itself need not require search permission
			// inside it. Keep the trailing dot for that check.
			_, err = os.Stat(dir + string(os.PathSeparator) + ".")
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("token folder entry %q %w", other, ErrTokenFolderUnchecked)
		}
		if err == nil && info != nil && os.SameFile(info, target) {
			return fmt.Errorf("token folder entry %q: %w", other, ErrTokenFolderUnsafe)
		}
		if len(planned) != 0 {
			shared, err := sharesAccountTokens(dir, planned, account)
			if err != nil {
				return err
			}
			if shared {
				return fmt.Errorf("token folder entry %q: %w", other, ErrTokenFolderUnsafe)
			}
		}
	}
	return nil
}

// A non-nil configuration requests the complete deletion plan.
func accountTokenFiles(home, name string, cfg *Config) (tokenFiles, error) {
	var files tokenFiles
	accounts := filepath.Join(home, "tokens", "accounts")
	var neighbours map[string]bool
	if cfg != nil {
		var err error
		neighbours, err = accountNeighbours(accounts, cfg)
		if err != nil {
			return files, err
		}
	}
	dir := filepath.Join(accounts, name)
	// The account's directory, or one above it, may be a link: every command
	// uses the tokens through it. Links below it are not followed.
	info, err := os.Stat(dir)
	if err == nil && info.Mode().IsRegular() {
		if entry, linkErr := os.Lstat(dir); linkErr == nil && entry.Mode().IsRegular() {
			err := fmt.Errorf("%s is a file, not a directory", dir)
			if cfg != nil {
				return files, fmt.Errorf("%w; nothing was deleted", err)
			}
			return files, err
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) || err == nil && !info.IsDir() {
		return files, ErrTokenFolderUnsafe
	}
	if err == nil {
		if err := scanAgentDirectories(dir, &files); err != nil {
			return files, err
		}
		if err := files.list(dir, false); err != nil {
			return files, err
		}
		slices.Reverse(files.dirs)
	}
	if cfg != nil {
		files.paths = append(files.paths, filepath.Join(dir, "owner.token"), filepath.Join(accounts, name+".token"))
		files.dirs = append(files.dirs, dir)
		return files, checkAccountDirectory(accounts, name, info, neighbours, files.paths)
	}
	return files, nil
}

// AgentTokensLeft recognizes an interrupted save or deletion without a binding.
func AgentTokensLeft(name string) bool {
	home, err := root()
	if err != nil || !ValidName(name) {
		return false
	}
	files, err := accountTokenFiles(home, name, nil)
	// Let Delete explain unsafe links even when no binding was published.
	return errors.Is(err, ErrTokenFolderUnsafe) || err == nil && len(files.paths) != 0
}
