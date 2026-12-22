//go:build windows

package dashboard

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/windows"
)

func TestRegistryClaimLockPreventsPathReplacementOnWindows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.lock")
	unlock, err := lockRegistryClaim(path)
	if err != nil {
		t.Fatalf("lock: %v", err)
	}
	defer unlock()

	if err := os.Rename(path, path+".moved"); err == nil {
		t.Fatal("locked registry path was renameable despite stable-handle contract")
	}
}

func TestPIDRunningRecognizesExitedProcessOnWindows(t *testing.T) {
	shell := os.Getenv("ComSpec")
	if shell == "" {
		shell = "cmd.exe"
	}
	command := exec.Command(shell, "/d", "/c", "exit", "0")
	if err := command.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	pid := command.Process.Pid
	if err := command.Wait(); err != nil {
		t.Fatalf("wait child: %v", err)
	}
	if running, known := pidRunning(pid); running || !known {
		t.Fatalf("exited pid %d: running=%v known=%v, want false true", pid, running, known)
	}
}

func TestReleaseRegistryInstanceWindowsReader(t *testing.T) {
	writeInstance := func(t *testing.T) (RegistryEntry, string) {
		t.Helper()
		t.Setenv("WITSELF_HOME", t.TempDir())
		entry := registryInstanceFixture()
		if err := WriteRegistryEntry(entry); err != nil {
			t.Fatal("could not write registry instance")
		}
		path, err := RegistryPath(entry.AgentID)
		if err != nil {
			t.Fatal("could not resolve registry path")
		}
		current, err := ReadRegistryInstance(entry.AgentID)
		if err != nil || !SameRegistryInstance(current, entry) {
			t.Fatal("written registry instance did not match")
		}
		return entry, path
	}
	checkReleased := func(t *testing.T, ctx context.Context, entry RegistryEntry, path string) {
		t.Helper()
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("registry record was not absent after release")
		}
		if matched, err := ReleaseRegistryInstance(ctx, entry); err != nil || matched {
			t.Fatal("second release did not report an absent instance")
		}
	}

	t.Run("Control", func(t *testing.T) {
		entry, path := writeInstance(t)
		if matched, err := ReleaseRegistryInstance(t.Context(), entry); err != nil || !matched {
			t.Fatal("uncontended release failed")
		}
		checkReleased(t, t.Context(), entry, path)
	})

	t.Run("Close", func(t *testing.T) {
		entry, path := writeInstance(t)
		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("could not read original registry bytes")
		}
		unchanged := func() bool {
			raw, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(raw, original) {
				return false
			}
			current, err := ReadRegistryInstance(entry.AgentID)
			return err == nil && SameRegistryInstance(current, entry)
		}
		sharingViolation := func(err error) bool {
			var pe *os.PathError
			return errors.As(err, &pe) && pe.Op == "remove" && pe.Path == path &&
				errors.Is(pe.Err, windows.ERROR_SHARING_VIOLATION)
		}

		synctest.Test(t, func(t *testing.T) {
			// Hold the record itself, independently of the claim lock.
			reader, err := os.Open(path)
			if err != nil {
				t.Fatal("could not open independent registry reader")
			}
			closeReader := sync.OnceFunc(func() {
				if err := reader.Close(); err != nil {
					t.Error("could not close independent registry reader")
				}
			})
			defer closeReader()
			if !unchanged() {
				t.Fatal("could not reread the exact instance with reader held")
			}
			if err := os.Remove(path); err == nil {
				t.Fatal("remove probe deleted the record with reader held")
			} else if !sharingViolation(err) {
				t.Fatal("remove probe did not encounter the expected sharing violation")
			}
			if !unchanged() {
				t.Fatal("registry bytes or owner changed after remove probe")
			}

			const budget = 2 * time.Second
			start := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), budget)
			defer cancel()
			type result struct {
				matched bool
				err     error
			}
			done := make(chan result, 1)
			go func() {
				matched, err := ReleaseRegistryInstance(ctx, entry)
				done <- result{matched, err}
			}()

			// Observe completion or a blocked retry before virtual time advances.
			synctest.Wait()
			select {
			case got := <-done:
				if time.Since(start) != 0 {
					t.Fatal("release returned after virtual time advanced with reader held")
				}
				if !got.matched {
					t.Fatal("release lost the exact owner with reader held")
				}
				if got.err == nil {
					t.Fatal("release reported success with reader held")
				}
				if !sharingViolation(got.err) {
					t.Fatal("release returned an unexpected result with reader held")
				}
				if _, err := reader.Stat(); err != nil {
					t.Fatal("independent reader was unavailable at premature return")
				}
				if !unchanged() {
					t.Fatal("registry bytes or owner changed during premature release")
				}
				t.Fatal("release returned sharing violation while reader held")
			default:
			}

			closeReader()
			select {
			case got := <-done:
				if ctx.Err() != nil || time.Since(start) >= budget {
					t.Fatal("release completed outside its original budget")
				}
				if got.err != nil || !got.matched {
					t.Fatal("release failed after closing the reader")
				}
			case <-ctx.Done():
				t.Fatal("release did not finish before its deadline")
			}
			checkReleased(t, ctx, entry, path)
		})
	})
}

func TestReleaseRegistryInstanceWindowsRetry(t *testing.T) {
	// Hold either the reader or the claim lock until the same absolute
	// limit. In the latter case removal would succeed if it skipped the lock.
	expiry := func(t *testing.T, busy bool) {
		for _, tc := range []struct {
			name  string
			limit time.Duration
		}{
			{"Caller", 35 * time.Millisecond},
			{"NoDeadline", 200 * time.Millisecond},
		} {
			t.Run(tc.name, func(t *testing.T) {
				testRegistryRetry(t, func(t *testing.T, r *registryRetryRecord) {
					ctx := context.Background()
					if tc.name == "Caller" {
						var cancel context.CancelFunc
						ctx, cancel = context.WithTimeout(ctx, tc.limit)
						defer cancel()
					}
					r.start(ctx, t)
					unlock := r.claim(t)
					if busy {
						defer unlock()
						r.closeReader()
					} else {
						unlock()
					}
					<-time.After(tc.limit - time.Millisecond)
					r.pending(t)
					err := r.finish(t, tc.limit, true)
					checkRegistrySharingError(t, err, "remove", r.path)
				})
			})
		}
	}
	t.Run("Expiry", func(t *testing.T) { expiry(t, false) })
	t.Run("Reacquire", func(t *testing.T) { expiry(t, true) })

	t.Run("DelayedTimer", func(t *testing.T) {
		for _, phase := range []string{"Wait", "Claim"} {
			t.Run(phase, func(t *testing.T) {
				testRegistryRetry(t, func(t *testing.T, r *registryRetryRecord) {
					// The caller's Done and Err lag its advertised deadline until
					// after the 20 ms retry boundary. At 20 ms either the tick or the
					// retry's own timer may win. Both must end without another remove.
					late, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
					defer cancel()
					const limit = 20 * time.Millisecond
					r.start(delayedRegistryDeadline{late, time.Now().Add(limit)}, t)
					if phase == "Claim" {
						// The 10 ms attempt can acquire at 20 ms. A late remove
						// would now succeed, so the in-lock check matters.
						unlock := r.claim(t)
						r.closeReader()
						<-time.After(15 * time.Millisecond)
						r.pending(t)
						unlock()
					} else {
						// A new attempt at 20 ms would observe a changed owner.
						<-time.After(15 * time.Millisecond)
						r.pending(t)
						unlock := r.claim(t)
						r.closeReader()
						r.entry.StartedAt = r.entry.StartedAt.Add(time.Second)
						r.publish(t)
						unlock()
					}
					checkRegistrySharingError(t, r.finish(t, limit, true), "remove", r.path)
				})
			})
		}
	})

	delayedClaim := func(t *testing.T, successor bool) {
		testRegistryRetry(t, func(t *testing.T, r *registryRetryRecord) {
			const limit = 20 * time.Millisecond
			late, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
			defer cancel()
			r.start(delayedRegistryDeadline{late, time.Now().Add(limit)}, t)
			unlock := r.claim(t)
			r.closeReader()

			<-time.After(limit - time.Millisecond)
			r.pending(t)
			<-time.After(time.Millisecond)
			synctest.Wait()
			// The worker buffers its result. Check it while still holding
			// the claim, but keep the same unlock time even on failure.
			if len(r.done) == 0 {
				t.Error("release still waiting for the claim at the caller deadline")
			}
			<-time.After(5 * time.Millisecond)
			r.check(t)
			if successor {
				r.entry.StartedAt = r.entry.StartedAt.Add(time.Second)
				r.publish(t)
			}
			unlock()
			checkRegistrySharingError(t, r.finish(t, limit, true), "remove", r.path)
		})
	}
	t.Run("DelayedClaim", func(t *testing.T) { delayedClaim(t, false) })
	t.Run("DelayedSuccessor", func(t *testing.T) { delayedClaim(t, true) })

	t.Run("Cancel", func(t *testing.T) {
		t.Run("Pre", func(t *testing.T) {
			testRegistryRetry(t, func(t *testing.T, r *registryRetryRecord) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				start := time.Now()
				matched, err := ReleaseRegistryInstance(ctx, r.entry)
				if matched || err != context.Canceled || time.Since(start) != 0 {
					t.Fatal("pre-canceled release did not refuse immediately")
				}
			})
		})
		t.Run("MidWait", func(t *testing.T) {
			testRegistryRetry(t, func(t *testing.T, r *registryRetryRecord) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				r.start(ctx, t)
				<-time.After(5 * time.Millisecond)
				r.pending(t)
				cancel()
				if r.finish(t, 5*time.Millisecond, true) != context.Canceled {
					t.Fatal("cancellation lost after a matched remove")
				}
			})
		})
	})

	t.Run("Successor", func(t *testing.T) {
		testRegistryRetry(t, func(t *testing.T, r *registryRetryRecord) {
			r.start(context.Background(), t)
			unlock := r.claim(t)
			r.closeReader()
			// Reuse both PID and port. Only the start identity changes.
			r.entry.StartedAt = r.entry.StartedAt.Add(time.Second)
			r.publish(t)
			unlock()
			if r.finish(t, 10*time.Millisecond, false) != nil {
				t.Fatal("release did not recognize a successor")
			}
		})
	})

	t.Run("Missing", func(t *testing.T) {
		testRegistryRetry(t, func(t *testing.T, r *registryRetryRecord) {
			r.start(context.Background(), t)
			unlock := r.claim(t)
			r.closeReader()
			err := os.Remove(r.path)
			unlock()
			if err != nil {
				t.Fatal("could not retire record between attempts")
			}
			r.raw = nil
			if r.finish(t, 10*time.Millisecond, false) != nil {
				t.Fatal("release did not recognize an absent record")
			}
		})
	})

	t.Run("PermanentError", func(t *testing.T) {
		t.Run("UnmatchedRead", func(t *testing.T) {
			testRegistryRetry(t, func(t *testing.T, r *registryRetryRecord) {
				// Share opens and deletion. Lock the first byte of the record
				// itself, independently of the claim on the separate lock file.
				name, err := windows.UTF16PtrFromString(r.path)
				if err != nil {
					t.Fatal("could not encode record path")
				}
				handle, err := windows.CreateFile(name, windows.GENERIC_READ,
					windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
					nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
				if err != nil {
					t.Fatal("could not open record for locking")
				}
				defer func() {
					if windows.CloseHandle(handle) != nil {
						t.Error("could not close record handle")
					}
				}()
				var offset windows.Overlapped
				if err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &offset); err != nil {
					t.Fatal("could not lock record byte")
				}
				defer func() {
					if windows.UnlockFileEx(handle, 0, 1, 0, &offset) != nil {
						t.Error("could not unlock record byte")
					}
				}()

				_, err = os.ReadFile(r.path)
				var pe *os.PathError
				if !errors.As(err, &pe) || pe.Op != "read" || pe.Path != r.path || !errors.Is(pe.Err, windows.ERROR_LOCK_VIOLATION) {
					t.Fatal("independent read did not hit the record lock")
				}
				// The strict reader normalizes the underlying read error.
				_, readErr := ReadRegistryInstance(r.entry.AgentID)
				if readErr == nil {
					t.Fatal("strict read succeeded through the record lock")
				}
				start := time.Now()
				matched, err := ReleaseRegistryInstance(context.Background(), r.entry)
				if matched || err == nil || err.Error() != readErr.Error() || time.Since(start) != 0 {
					t.Fatal("strict read failure changed, matched or retried")
				}
			})
		})

		// Inject only the remove result. The record, lock, reread and
		// comparison still take the production path on every attempt.
		for _, tc := range []struct {
			name   string
			op     string
			suffix string
			cause  error
		}{
			{"AccessDenied", "remove", "", windows.ERROR_ACCESS_DENIED},
			{"LockViolation", "remove", "", windows.ERROR_LOCK_VIOLATION},
			{"WrongOperation", "open", "", windows.ERROR_SHARING_VIOLATION},
			{"WrongPath", "remove", ".other", windows.ERROR_SHARING_VIOLATION},
			{"Plain", "remove", "", errors.New("ordinary failure")},
			{"Bare", "", "", windows.ERROR_SHARING_VIOLATION},
		} {
			t.Run(tc.name, func(t *testing.T) {
				testRegistryRetry(t, func(t *testing.T, r *registryRetryRecord) {
					want := tc.cause
					if tc.op != "" {
						want = &os.PathError{Op: tc.op, Path: r.path + tc.suffix, Err: tc.cause}
					}
					start := time.Now()
					calls := 0
					matched, err := releaseRegistryInstance(context.Background(), r.entry, func() error {
						calls++
						return want
					})
					if !matched || err != want || calls != 1 || time.Since(start) != 0 {
						t.Fatal("non-retryable remove error changed or retried")
					}
				})
			})
		}
	})

	t.Run("FirstError", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			calls   int
			elapsed time.Duration
		}{
			{"Caller", 3, 30 * time.Millisecond},
			{"NoDeadline", 20, 200 * time.Millisecond},
			{"Different", 2, 10 * time.Millisecond},
		} {
			t.Run(tc.name, func(t *testing.T) {
				testRegistryRetry(t, func(t *testing.T, r *registryRetryRecord) {
					ctx := context.Background()
					if tc.name == "Caller" {
						var cancel context.CancelFunc
						ctx, cancel = context.WithTimeout(ctx, tc.elapsed)
						defer cancel()
					}
					first := &os.PathError{Op: "remove", Path: r.path, Err: windows.ERROR_SHARING_VIOLATION}
					want := first
					if tc.name == "Different" {
						want = &os.PathError{Op: "remove", Path: r.path, Err: windows.ERROR_ACCESS_DENIED}
					}
					start := time.Now()
					calls := 0
					matched, err := releaseRegistryInstance(ctx, r.entry, func() error {
						if time.Since(start) != time.Duration(calls)*10*time.Millisecond {
							t.Fatal("unexpected spacing between remove attempts")
						}
						calls++
						if calls == 1 {
							return first
						}
						if tc.name == "Different" {
							return want
						}
						other := *first
						return &other
					})
					if !matched || err != want || calls != tc.calls || time.Since(start) != tc.elapsed {
						t.Fatalf("wrong error identity, match or budget after %d attempts at %v", calls, time.Since(start))
					}
				})
			})
		}
	})
}

type delayedRegistryDeadline struct {
	context.Context
	deadline time.Time
}

func (c delayedRegistryDeadline) Deadline() (time.Time, bool) { return c.deadline, true }

type registryRetryRecord struct {
	entry       RegistryEntry
	path        string
	raw         []byte
	closeReader func()
	done        chan registryRetryResult
}

type registryRetryResult struct {
	matched bool
	err     error
	elapsed time.Duration
}

func testRegistryRetry(t *testing.T, run func(*testing.T, *registryRetryRecord)) {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		entry := registryInstanceFixture()
		path, err := RegistryPath(entry.AgentID)
		if err != nil {
			t.Fatal("could not resolve record path")
		}
		r := &registryRetryRecord{entry: entry, path: path}
		r.publish(t)
		run(t, r)
		if r.closeReader != nil {
			r.closeReader()
		}
		r.check(t)
		// Release all blockers and advance beyond the entire budget. The
		// bubble also requires every goroutine to exit before it returns.
		<-time.After(250 * time.Millisecond)
		synctest.Wait()
		r.check(t)
	})
}

func (r *registryRetryRecord) publish(t *testing.T) {
	t.Helper()
	if WriteRegistryEntry(r.entry) != nil {
		t.Fatal("could not publish record")
	}
	raw, err := os.ReadFile(r.path)
	if err != nil || len(raw) == 0 {
		t.Fatal("could not snapshot record")
	}
	r.raw = raw
	r.check(t)
}

func (r *registryRetryRecord) check(t *testing.T) {
	t.Helper()
	if r.raw == nil {
		if _, err := os.Lstat(r.path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("record did not remain absent")
		}
		return
	}
	got, err := os.ReadFile(r.path)
	if err != nil || !bytes.Equal(got, r.raw) {
		t.Fatal("registry bytes changed")
	}
	current, err := ReadRegistryInstance(r.entry.AgentID)
	if err != nil || !SameRegistryInstance(current, r.entry) {
		t.Fatal("registry ownership changed")
	}
}

func checkRegistrySharingError(t *testing.T, err error, op, path string) {
	t.Helper()
	var pe *os.PathError
	if !errors.As(err, &pe) || pe.Op != op || pe.Path != path || !errors.Is(pe.Err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatal("expected a sharing violation on the exact registry operation")
	}
}

func (r *registryRetryRecord) start(ctx context.Context, t *testing.T) {
	t.Helper()
	reader, err := os.Open(r.path)
	if err != nil {
		t.Fatal("could not open independent reader")
	}
	r.closeReader = sync.OnceFunc(func() {
		if reader.Close() != nil {
			t.Error("could not close independent reader")
		}
	})
	t.Cleanup(r.closeReader)
	checkRegistrySharingError(t, os.Remove(r.path), "remove", r.path)
	r.check(t)
	r.done = make(chan registryRetryResult, 1)
	start := time.Now()
	go func(entry RegistryEntry) {
		matched, err := ReleaseRegistryInstance(ctx, entry)
		r.done <- registryRetryResult{matched, err, time.Since(start)}
	}(r.entry)
	r.pending(t)
	if time.Since(start) != 0 {
		t.Fatal("time advanced before the first retry barrier")
	}
}

func (r *registryRetryRecord) pending(t *testing.T) {
	t.Helper()
	synctest.Wait()
	select {
	case <-r.done:
		t.Fatal("release completed prematurely")
	default:
	}
	r.check(t)
}

func (r *registryRetryRecord) claim(t *testing.T) func() {
	t.Helper()
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	unlock, err := lockRegistryClaimContext(ctx, r.path+".lock")
	if err != nil || time.Since(start) != 0 {
		t.Fatal("claim lock unavailable between attempts")
	}
	// A failed check must not leave the lock file open. It cannot be deleted then.
	unlock = sync.OnceFunc(unlock)
	t.Cleanup(unlock)
	return unlock
}

func (r *registryRetryRecord) finish(t *testing.T, elapsed time.Duration, matched bool) error {
	t.Helper()
	select {
	case got := <-r.done:
		if got.matched != matched || got.elapsed != elapsed {
			t.Fatalf("release matched=%t at %v, want %t at %v", got.matched, got.elapsed, matched, elapsed)
		}
		r.check(t)
		return got.err
	case <-time.After(250 * time.Millisecond):
		t.Fatal("release remained blocked")
		return nil
	}
}
