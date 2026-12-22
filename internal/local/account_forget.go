package local

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
)

// PendingAccountSignup locates a record without opening it or creating a lock.
func PendingAccountSignup(name string) (string, error) {
	signup, err := pendingSignup(name)
	return signup.path, err
}

type signupLocation struct {
	home, path string
}

// A Windows extended path can hide an ordinary drive path accepted by
// sign-up. Report that record without bypassing the path policy to read it.
func pendingSignup(name string) (signupLocation, error) {
	home, path, err := accountProvisionJournalLocation(name)
	if runtime.GOOS == "windows" && errors.Is(err, ErrAccountProvisionJournalUnsafe) {
		home, _ = root()
		drive, extended := strings.CutPrefix(filepath.FromSlash(home), `\\?\`)
		if !extended || !filepath.IsAbs(drive) || len(filepath.VolumeName(drive)) != 2 {
			return signupLocation{}, nil
		}
		path = filepath.Join(drive, "journal", "account-provision", name+".json")
	} else if err != nil {
		return signupLocation{}, fmt.Errorf("cannot locate sign-up journal %s.json: %w", name, err)
	}
	if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
		return signupLocation{}, nil
	} else if statErr != nil {
		return signupLocation{}, fmt.Errorf("cannot check sign-up journal %s: %w", path, statErr)
	}
	if err != nil {
		return signupLocation{path: path}, fmt.Errorf("sign-up record at %s: %w. Use the drive-letter path for the settings folder", path, err)
	}
	return signupLocation{home: home, path: path}, nil
}

func (s signupLocation) lockPath() string {
	return filepath.Join(filepath.Dir(s.path), accountProvisionJournalLockFile)
}

// A restored record can lack its lock. Leave it absent until all
// preconditions for the change have passed.
func (s signupLocation) existingLock() (*accountProvisionJournalLock, error) {
	if _, err := os.Lstat(s.lockPath()); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return openAccountProvisionJournalLock(s.home, filepath.Dir(s.path), journalLockOptions{})
}

func (s signupLocation) restoreLock() (*accountProvisionJournalLock, error) {
	return openAccountProvisionJournalLock(s.home, filepath.Dir(s.path), journalLockOptions{
		create: true, restoredRecord: s.path,
	})
}

func (s signupLocation) lockError(err error) error {
	return fmt.Errorf("cannot lock sign-up journal %s using %s: %w. Run `witself account forget` again when no witself command is running", s.path, s.lockPath(), err)
}

func (s signupLocation) removeLocked(accountID string) error {
	record, err := readAccountProvisionJournalLocked(s.home, s.path)
	if errors.Is(err, ErrAccountProvisionJournalUnavailable) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot read sign-up journal %s: %w. Check that file before trying again", s.path, err)
	}
	defer clearAccountProvisionJournal(&record)
	if record.OperatorToken == "" || record.AccountID != accountID {
		return nil
	}
	if err := removeAccountProvisionJournalLocked(s.home, s.path, record); err != nil {
		return fmt.Errorf("cannot delete sign-up journal %s: %w", s.path, err)
	}
	return nil
}

// RemoveClosedAccountJournal uses the server-confirmed ID even if the
// binding changed during the request.
func RemoveClosedAccountJournal(name, accountID string) error {
	signup, err := pendingSignup(name)
	if err != nil || signup.path == "" {
		return err
	}
	lock, err := signup.existingLock()
	if err == nil && lock == nil {
		lock, err = signup.restoreLock()
	}
	if err != nil {
		return signup.lockError(err)
	}
	defer lock.release()
	return signup.removeLocked(accountID)
}

// ForgetAccount removes a matching sign-up record before dropping the
// binding. A nil expected binding permits only stranded file cleanup.
// A returned path identifies a sign-up that still needs to be finished.
func ForgetAccount(name string, expected *Account) (string, error) {
	return forgetWithWrite(name, expected, write)
}

func forgetWithWrite(name string, expected *Account, save func(*Config) error) (string, error) {
	signup, err := pendingSignup(name)
	if err != nil {
		if expected == nil {
			return signup.path, err
		}
		return "", err
	}
	// Take an existing journal lock before settings. Defer publication of
	// a missing lock until the binding and all token checks have passed.
	var lock *accountProvisionJournalLock
	if expected != nil && signup.path != "" {
		lock, err = signup.existingLock()
		if err != nil {
			return "", signup.lockError(err)
		}
		defer func() { lock.release() }()
	}
	var pending string
	err = deleteWithWrite(name, func(current Account, bound bool) bool {
		if expected == nil {
			return !bound
		}
		return bound && reflect.DeepEqual(current, *expected)
	}, func(cfg *Config) error {
		// This runs after every deletion check, with the old config still
		// on disk. A matching owner file alone can be a half-saved sign-up.
		if expected == nil {
			// No binding to write. Preserve any existing private config.
			var err error
			pending, err = PendingAccountSignup(name)
			return err
		}
		if signup.path != "" {
			if lock == nil {
				lock, err = signup.restoreLock()
				if err != nil {
					return signup.lockError(err)
				}
			}
			if err := signup.removeLocked(expected.ID); err != nil {
				return err
			}
		} else if current, err := PendingAccountSignup(name); err != nil {
			return err
		} else if current != "" {
			// A record appeared before we took the settings lock. Retry
			// from the outside rather than invert the lock order.
			return fmt.Errorf("sign-up record appeared at %s; run account forget again", current)
		}
		return save(cfg)
	})
	return pending, err
}
