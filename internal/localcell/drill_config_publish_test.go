//go:build linux || windows

package localcell

import (
	"context"
	"errors"
	"maps"
	"math"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func drillPublishTestSource(ctx context.Context, t *testing.T, given *[]*drillCountingListener) func(context.Context) (net.Listener, error) {
	t.Helper()
	return func(got context.Context) (net.Listener, error) {
		drillAssert(t, got == ctx, "publication did not use the operation context")
		l, err := listenDrillCandidate(got)
		drillAssert(t, err == nil, "publication fixture could not bind IPv4 loopback")
		candidate := &drillCountingListener{Listener: l}
		*given = append(*given, candidate)
		t.Cleanup(func() {
			if candidate.closes == 0 {
				_ = l.Close()
			}
		})
		return candidate, nil
	}
}

func drillPublishFixture(t *testing.T) (*drillReserveRun, *os.Root) {
	t.Helper()
	return drillPublishFixtureAt(t, nil)
}

func drillPublishFixtureAt(t *testing.T, plant func(*Cell)) (*drillReserveRun, *os.Root) {
	t.Helper()
	r, recovery := drillStartupFixture(t, plant, nil)
	root, err := recovery.OpenRoot(drillSequenceID)
	drillAssert(t, err == nil, "publication fixture could not hold the drill")
	t.Cleanup(func() { _ = root.Close() })
	write, sync, closeFile := drillConfigWrite, drillConfigSync, drillConfigClose
	rename, reopen, rootSync := drillConfigRenameFault, drillConfigReopenFault, drillRootSync
	t.Cleanup(func() {
		drillConfigWrite, drillConfigSync, drillConfigClose = write, sync, closeFile
		drillConfigRenameFault, drillConfigReopenFault, drillRootSync = rename, reopen, rootSync
	})
	return r, root
}

func drillPublishRecordUnchanged(t *testing.T, root *os.Root, prior []byte) {
	t.Helper()
	after := drillCopyFixtureBytes(t, root, drillRootRecordName)
	beforeRecord, beforeErr := drillParseRecord(prior)
	afterRecord, afterErr := drillParseRecord(after)
	beforeNext, beforeResumeErr := drillResume(beforeRecord, beforeRecord.OperationID)
	afterNext, afterResumeErr := drillResume(afterRecord, beforeRecord.OperationID)
	drillAssert(t, slices.Equal(prior, after) && beforeErr == nil && afterErr == nil &&
		beforeResumeErr == nil && afterResumeErr == nil && beforeNext == afterNext && beforeNext == "continue",
		"publication changed the verified record or its resume answer")
}

func testDrillPublish(t *testing.T) {
	t.Run("guard_census", testDrillPublishGuard)
	t.Run("before_first_create", func(t *testing.T) {
		testDrillPublishBeforeCreate(t, true)
		testDrillPublishBeforeCreatePlatform(t)
	})
	t.Run("footprint", func(t *testing.T) {
		testDrillPublishFootprint(t)
		t.Run("path_helper", testDrillPublishPathHelper)
	})
	t.Run("port_extremes", testDrillPublishPortExtremes)
	t.Run("record_unchanged", testDrillPublishRecordUnchanged)
	t.Run("stage_name", testDrillPublishStageName)
	t.Run("close_errors", testDrillPublishCloseErrors)
	t.Run("handoff_close", testDrillPublishClose)
	t.Run("write_bound", testDrillPublishWriteBound)
	t.Run("read_bounds", testDrillPublishReadBounds)
	t.Run("profile_private", testDrillPublishPrivate)
	t.Run("profile_fresh", testDrillPublishFresh)
	t.Run("profile_checkpoint_unchanged", func(t *testing.T) { testDrillPublishUnchanged(t, false) })
	t.Run("profile_clone_unchanged", func(t *testing.T) { testDrillPublishUnchanged(t, true) })
	t.Run("preexisting_stage", func(t *testing.T) { testDrillPublishExisting(t, drillLaunchHBA, drillLaunchIdent, drillLaunchPending) })
	t.Run("preexisting_final", func(t *testing.T) { testDrillPublishExisting(t, drillLaunchConfig) })
	t.Run("late_final", testDrillPublishLateFinal)
	t.Run("stage_swap", testDrillPublishStageSwap)
	t.Run("stage_links", testDrillPublishStageLinks)
	t.Run("profile_same_size_bytes", testDrillPublishSameSizeBytes)
	for _, kind := range []string{"record_moved", "record_changed", "clone_moved", "sibling_moved"} {
		t.Run(kind, func(t *testing.T) { testDrillPublishRebind(t, kind) })
	}
	for _, kind := range []string{"rename_error", "published_reopen", "published_swap", "published_links"} {
		t.Run(kind, func(t *testing.T) { testDrillPublishCommitEffects(t, kind) })
	}
	for _, when := range []string{"before_write", "after_write", "after_rename"} {
		t.Run("operation_cut_"+when, func(t *testing.T) {
			testDrillPublishCuts(t, when)
			if when == "after_write" {
				t.Run("each_file", testDrillPublishCutEachWrite)
			}
		})
	}
	t.Run("operation_cut_last", func(t *testing.T) {
		t.Run("publisher", func(t *testing.T) {
			testDrillPublishCuts(t, "last")
			t.Run("cut_in_first_root_sync", testDrillPublishCutInFirstRootSync)
			t.Run("cut_in_rename_seam", testDrillPublishCutInRename)
			t.Run("seam_roots", testDrillPublishSeamRoots)
		})
		t.Run("entry", func(t *testing.T) {
			testDrillPublishEntryCut(t)
			t.Run("cancelled_step", testDrillPublishCancelledStep)
		})
	})
	t.Run("verified_resume", testDrillPublishVerifiedResume)
	t.Run("resume_complete", func(t *testing.T) { testDrillPublishResume(t, "complete") })
	t.Run("resume_partial", func(t *testing.T) { testDrillPublishResume(t, "partial") })
	t.Run("exact_discard", testDrillPublishDiscard)
}

func testDrillPublishGuard(t *testing.T) {
	testDrillPublishBeforeCreate(t, false)
	for _, row := range []struct {
		name, refusal, expected string
		calls                   int
	}{
		{"admission", "lock_required", "", 0},
		{"before_first_create", "target_exists", drillLaunchConfig, 1},
		{"create", "profile_io", drillLaunchHBA + " " + drillLaunchIdent, 1},
		{"sync", "profile_io", drillLaunchHBA, 1},
		{"precommit", "profile_io", drillLaunchPending + " " + drillLaunchHBA + " " + drillLaunchIdent, 1},
		{"rename", "profile_io", drillLaunchPending + " " + drillLaunchHBA + " " + drillLaunchIdent, 1},
		{"reopen", "profile_io", drillLaunchConfig + " " + drillLaunchHBA + " " + drillLaunchIdent, 1},
		{"after_commit", "profile_io", drillLaunchConfig + " " + drillLaunchHBA + " " + drillLaunchIdent, 2},
		{"step_cut", "", drillLaunchConfig + " " + drillLaunchHBA + " " + drillLaunchIdent, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, root := drillPublishFixture(t)
			before := checkpointTreeState(t, r.c)
			record := drillCopyFixtureBytes(t, root, drillRootRecordName)
			step, lock := r.ctx, r.lock
			var given []*drillCountingListener
			source := drillPublishTestSource(r.ctx, t, &given)
			calls := 0
			fault := errors.New("fixture operation failed")
			collisionBytes := []byte("existing private stage bytes")
			switch row.name {
			case "admission":
				lock = nil
			case "before_first_create":
				makeCandidate := source
				source = func(ctx context.Context) (net.Listener, error) {
					calls++
					file := drillCopyFixtureCreate(t, root, drillLaunchConfig)
					drillCopyFixtureWrite(t, file, []byte("fixture final file"))
					drillAssert(t, file.Close() == nil, "publication fixture could not close the collision")
					before = checkpointTreeState(t, r.c)
					return makeCandidate(ctx)
				}
			case "create":
				drillConfigSync = func(f *os.File) error {
					if calls == 0 {
						drillPublishPlant(t, root, drillLaunchIdent, collisionBytes)
					}
					calls++
					return f.Sync()
				}
			case "sync":
				drillConfigSync = func(*os.File) error { calls++; return fault }
			case "precommit", "after_commit":
				sync := drillRootSync
				drillRootSync = func(root *os.Root) error {
					calls++
					if calls == map[string]int{"precommit": 1, "after_commit": 2}[row.name] {
						return fault
					}
					return sync(root)
				}
			case "rename":
				drillConfigRenameFault = func(*os.Root) error { calls++; return fault }
			case "reopen":
				drillConfigReopenFault = func(*os.Root) error { calls++; return fault }
			case "step_cut":
				short, cut := context.WithCancel(r.ctx)
				step = withBindOperation(short, r.ctx)
				cut()
			}
			h, err := drillPublishPrepare(step, t, r, lock, source)
			if row.name == "create" {
				drillAssert(t, calls == 1 && h == nil && err == (drillStartupError{reason: "profile_io"}) &&
					slices.Equal(collisionBytes, drillCopyFixtureBytes(t, root, drillLaunchIdent)),
					"publication crossed a colliding private stage writer")
			}
			if row.refusal == "" {
				drillAssert(t, err == nil && h != nil && h.ctx == r.ctx && h.lock == lock && len(given) == 1 && given[0].closes == 0, "publication did not transfer the live guard and lock")
			}
			names, listErr := drillRootNames(root)
			want := append([]string{drillReserveAllowance, drillReserveClone, drillRootRecordName}, strings.Fields(row.expected)...)
			slices.Sort(names)
			slices.Sort(want)
			drillAssert(t, listErr == nil && slices.Equal(names, want), "publication left a different footprint")
			drillPublishRecordUnchanged(t, root, record)
			switch row.name {
			case "admission", "before_first_create":
				checkpointUnchanged(t, r.c, before)
			}
			switch row.refusal {
			case "":
				drillAssert(t, h.close() == nil && given[0].closes == 1, "publication handoff did not close its sole guard")
			default:
				drillAssert(t, h == nil && err == (drillStartupError{reason: row.refusal}), "publication returned a capability or the wrong refusal")
				if lock == nil {
					drillAssert(t, len(given) == 0, "publication asked for a candidate before admission")
				} else {
					drillAssert(t, len(given) == 1 && given[0].closes == 1, "refused publication did not close the guard exactly once")
				}
			}
			drillAssert(t, calls == row.calls, "publication missed the injected boundary")
		})
	}
}

func testDrillPublishClose(t *testing.T) {
	t.Run("lock_lent", testDrillPublishLentLock)
	t.Run("clears_all_fields", testDrillPublishClearsHandoff)
	var absent *drillStartupHandoff
	drillAssert(t, absent.close() == (drillStartupError{reason: "profile_io"}), "nil handoff close was not refused")
	drillAssert(t, (&drillStartupHandoff{}).close() == (drillStartupError{reason: "profile_io"}), "empty handoff close was not refused")
	r, _ := drillPublishFixture(t)
	listener := drillFixtureListener(65535)
	listener.fail = true
	h, err := r.c.prepareDrillStartupWithSource(r.ctx, r.lock, drillSequenceID, r.id, r.operation, r.allowance,
		func(context.Context) (net.Listener, error) { return listener, nil })
	drillAssert(t, err == nil && h != nil, "publication close fixture has no handoff")
	state := h.state
	drillAssert(t, h.close() == (drillStartupError{reason: "endpoint_unproved"}), "handoff did not retain the listener close failure")
	_, fileErr := state.recordFile.Stat()
	_, rootErr := state.clone.Stat(".")
	drillAssert(t, fileErr != nil && rootErr != nil && len(r.lock.files) != 0, "handoff did not close its state and keep the lent lock held after listener failure")
	drillAssert(t, h.close() == (drillStartupError{reason: "profile_io"}) && listener.closes == 1, "second handoff close was not refused")
}

func testDrillPublishLentLock(t *testing.T) {
	for _, row := range []struct {
		name string
		fail bool
	}{{"success", false}, {"listener_fails", true}} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := drillPublishFixture(t)
			files := slices.Clone(r.lock.files)
			held := func(stage string) {
				t.Helper()
				if !slices.Equal(r.lock.files, files) || !r.c.drillSourceLockHeld(r.lock) {
					t.Fatalf("handoff changed the lent lock files after %s", stage)
				}
			}
			listener := drillFixtureListener(65535)
			listener.fail = row.fail
			h, err := r.c.prepareDrillStartupWithSource(r.ctx, r.lock, drillSequenceID, r.id, r.operation, r.allowance,
				func(context.Context) (net.Listener, error) { return listener, nil })
			drillAssert(t, err == nil && h != nil && h.lock == r.lock, "lent lock fixture did not prepare the handoff")
			held("preparation")
			err = h.close()
			held("first close")
			if row.fail {
				drillAssert(t, err == (drillStartupError{reason: "endpoint_unproved"}), "lent lock fixture lost the listener close failure")
			} else {
				drillAssert(t, err == nil, "lent lock fixture could not close the handoff")
			}
			err = h.close()
			held("second close")
			drillAssert(t, err == (drillStartupError{reason: "profile_io"}) && listener.closes == 1, "lent lock fixture did not refuse a second close")
		})
	}
}

func testDrillPublishWriteBound(t *testing.T) {
	t.Run("full_count_with_error", testDrillPublishFullCountError)
	for _, row := range []struct {
		name  string
		count func(int) int
	}{
		{"short", func(n int) int { return n - 1 }}, {"exact", func(n int) int { return n }},
		{"long", func(n int) int { return n + 1 }}, {"min", func(int) int { return math.MinInt }},
		{"max", func(int) int { return math.MaxInt }},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, root := drillPublishFixture(t)
			record := drillCopyFixtureBytes(t, root, drillRootRecordName)
			var given []*drillCountingListener
			calls := 0
			drillConfigWrite = func(f *os.File, data []byte) (int, error) {
				calls++
				n, err := f.Write(data)
				return row.count(n), err
			}
			h, err := r.c.prepareDrillStartupWithSource(r.ctx, r.lock, drillSequenceID, r.id, r.operation, r.allowance, drillPublishTestSource(r.ctx, t, &given))
			if row.name == "exact" {
				drillAssert(t, calls == 3 && h != nil && err == nil, "publication refused an exact write count")
				drillAssert(t, h.close() == nil, "publication could not close an exact write handoff")
			} else {
				drillAssert(t, calls == 1 && h == nil && err == (drillStartupError{reason: "profile_io"}), "publication accepted a false write count")
			}
			drillAssert(t, len(given) == 1 && given[0].closes == 1, "write boundary left a live guard")
			drillPublishRecordUnchanged(t, root, record)
		})
	}
}

func testDrillPublishReadBounds(t *testing.T) {
	for _, where := range []string{"stage", "published", "record"} {
		t.Run(where, func(t *testing.T) {
			for _, tail := range []struct {
				name string
				n    int
			}{{"exact", 0}, {"one_more", 1}, {"far_more", drillMaxBytes * 4}} {
				t.Run(tail.name, func(t *testing.T) {
					r, root := drillPublishFixture(t)
					record := drillCopyFixtureBytes(t, root, drillRootRecordName)
					calls := 0
					if where == "record" {
						padding := []byte(strings.Repeat(" ", (16<<10)-len(record)+tail.n))
						padded := slices.Insert(slices.Clone(record), len(record)-1, padding...)
						drillAssert(t, root.WriteFile(drillRootRecordName, padded, 0o600) == nil, "publication could not pad the record fixture")
						f, opened := drillPlatformOpen(root, drillRootRecordName, false)
						drillAssert(t, opened == nil, "publication could not open the padded record")
						defer func() { _ = f.Close() }()
						parsed, err := drillReadHeldRecord(r.ctx, f)
						drillAssert(t, (err == nil) == (tail.n == 0) && (tail.n != 0 || parsed.State == "verified"), "publication misjudged the record read bound")
						return
					}
					if where == "stage" {
						drillConfigWrite = func(f *os.File, data []byte) (int, error) {
							calls++
							_, err := f.Write(append(slices.Clone(data), make([]byte, tail.n)...))
							return len(data), err
						}
					} else {
						drillConfigReopenFault = func(root *os.Root) error {
							calls++
							f, err := drillCopyOpen(r.ctx, root, drillLaunchConfig, true)
							drillAssert(t, err == nil, "publication could not hold the final fixture for padding")
							info, err := f.Stat()
							drillAssert(t, err == nil && f.Truncate(info.Size()+int64(tail.n)) == nil && f.Close() == nil, "publication could not pad the final fixture")
							return nil
						}
					}
					var given []*drillCountingListener
					h, err := r.c.prepareDrillStartupWithSource(r.ctx, r.lock, drillSequenceID, r.id, r.operation, r.allowance, drillPublishTestSource(r.ctx, t, &given))
					if tail.n == 0 {
						want := 1
						if where == "stage" {
							want = 3
						}
						drillAssert(t, calls == want && h != nil && err == nil, "publication rejected an exact profile read")
						drillAssert(t, h.close() == nil, "publication could not close an exact read handoff")
					} else {
						drillAssert(t, calls == 1 && h == nil && err == (drillStartupError{reason: "profile_rebound"}), "publication accepted trailing profile bytes")
					}
					drillAssert(t, len(given) == 1 && given[0].closes == 1, "read boundary left a live guard")
					drillPublishRecordUnchanged(t, root, record)
				})
			}
		})
	}
}

func testDrillPublishPrivate(t *testing.T) {
	r, root := drillPublishFixture(t)
	before := checkpointTreeState(t, r.c)
	record := drillCopyFixtureBytes(t, root, drillRootRecordName)
	h, err := r.c.prepareDrillStartupLocked(r.ctx, r.lock, drillSequenceID, r.id, r.operation, r.allowance)
	drillAssert(t, err == nil && h != nil, "publication did not build a private profile")
	for name, expected := range map[string][]byte{drillLaunchConfig: h.profile.main, drillLaunchHBA: h.profile.hba, drillLaunchIdent: h.profile.ident} {
		f, err := drillCopyOpen(r.ctx, root, name, false)
		drillAssert(t, err == nil, "profile did not reopen through the private file walk")
		info, err := f.Stat()
		drillAssert(t, err == nil && info.Mode().IsRegular() && (runtime.GOOS != "linux" || info.Mode().Perm() == 0o600) && drillCopySingleLink(f), "profile did not keep a single private regular file")
		drillAssert(t, f.Close() == nil && slices.Equal(drillCopyFixtureBytes(t, root, name), expected), "profile leaf did not match the live rendering")
	}
	profileDir := filepath.Join(r.c.recoveryDir(), drillSequenceID)
	drillAssert(t, slices.Equal(h.args, drillLaunchArgs(profileDir, filepath.Join(profileDir, drillReserveClone, "pg"))), "publication handed off different profile arguments")
	drillAssert(t, h.close() == nil, "private publication handoff did not close")
	after := checkpointTreeState(t, r.c)
	for _, name := range []string{drillLaunchConfig, drillLaunchHBA, drillLaunchIdent} {
		delete(after, filepath.ToSlash(filepath.Join("recovery", drillSequenceID, name)))
	}
	drillAssert(t, maps.Equal(before, after), "publication changed the kept source or clone")
	drillPublishRecordUnchanged(t, root, record)
}
