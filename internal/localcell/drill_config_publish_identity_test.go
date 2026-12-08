//go:build linux || windows

package localcell

import (
	"errors"
	"os"
	"slices"
	"testing"
)

// Keep the directory's name set unchanged after the swap. The old handle
// remains live, so it cannot accidentally prove the replacement's identity.
func drillPublishReplaceName(t *testing.T, root *os.Root, name string, data []byte) {
	t.Helper()
	const replacement = "fixture.replacement"
	drillPublishPlant(t, root, replacement, data)
	drillAssert(t, root.Rename(replacement, name) == nil, "publication fixture could not replace the held name")
}

func testDrillPublishFinalLink(t *testing.T) {
	r, root := drillPublishFixture(t)
	s := drillPublishAdmitted(t, r)
	var writers []*os.File
	reopens := 0
	drillConfigWrite = func(f *os.File, data []byte) (int, error) {
		writers = append(writers, f)
		return f.Write(data)
	}
	drillConfigReopenFault = func(*os.Root) error {
		reopens++
		drillPublishLink(t, r, drillLaunchConfig)
		drillAssert(t, len(writers) == 3, "final-link fixture did not stage all three writers")
		drillAssert(t, drillCopySingleLink(writers[0]) && drillCopySingleLink(writers[1]),
			"final-link fixture changed the HBA or ident link count")
		final, err := drillCopyOpen(r.ctx, root, drillLaunchConfig, false)
		drillAssert(t, err == nil, "final-link fixture could not read the final file")
		notSingle := !drillCopySingleLink(final)
		drillAssert(t, final.Close() == nil && notSingle, "final-link fixture did not add a second final link")
		return nil
	}
	err := r.c.publishDrillConfig(r.ctx, s, testRenderDrillProfile(t))
	drillAssert(t, reopens == 1, "final-link fixture did not reach the reopen seam once")
	assertDrillRefusal(t, err, "profile_rebound", "publication accepted a second link to the final file")
}

func testDrillPublishFinalIdentity(t *testing.T) {
	r, root := drillPublishFixture(t)
	s := drillPublishAdmitted(t, r)
	profile := testRenderDrillProfile(t)
	reopens := 0
	drillConfigReopenFault = func(*os.Root) error {
		reopens++
		old, err := root.Stat(drillLaunchConfig)
		drillAssert(t, err == nil, "final identity fixture did not observe the renamed file")
		drillPublishReplaceName(t, root, drillLaunchConfig, profile.main)
		replacement, err := drillCopyOpen(r.ctx, root, drillLaunchConfig, false)
		drillAssert(t, err == nil, "final identity fixture could not open the replacement")
		t.Cleanup(func() { _ = replacement.Close() })
		info, err := replacement.Stat()
		drillAssert(t, err == nil && info.Mode().IsRegular() && !os.SameFile(old, info) &&
			drillCopySingleLink(replacement) && drillProfileBytesMatch(r.ctx, replacement, profile.main),
			"final identity fixture did not plant identical bytes in a single-link replacement")
		drillAssert(t, replacement.Close() == nil, "final identity fixture could not close the replacement")
		return nil
	}
	err := r.c.publishDrillConfig(r.ctx, s, profile)
	drillAssert(t, reopens == 1, "final identity fixture did not reach the reopen seam once")
	assertDrillRefusal(t, err, "profile_rebound", "publication accepted a different final file with identical bytes")
}

func testDrillPublishFinalReopenRefusal(t *testing.T) {
	r, root := drillPublishFixture(t)
	s := drillPublishAdmitted(t, r)
	reopens := 0
	drillConfigReopenFault = func(dir *os.Root) error {
		reopens++
		drillAssert(t, dir.Remove(drillLaunchConfig) == nil, "final reopen fixture could not remove the published name")
		_, err := root.Lstat(drillLaunchConfig)
		drillAssert(t, errors.Is(err, os.ErrNotExist), "final reopen fixture left the published name available")
		return nil
	}
	err := r.c.publishDrillConfig(r.ctx, s, testRenderDrillProfile(t))
	drillAssert(t, reopens == 1, "final reopen fixture did not reach the reopen seam once")
	assertDrillRefusal(t, err, "profile_rebound", "missing final name did not report a reopen rebound")
}

func testDrillPublishOwnNameReason(t *testing.T) {
	r, root := drillPublishFixture(t)
	s := drillPublishAdmitted(t, r)
	data := []byte("same staged bytes")
	swaps := 0
	drillConfigSync = func(f *os.File) error {
		if err := f.Sync(); err != nil {
			return err
		}
		swaps++
		drillPublishReplaceName(t, root, drillLaunchHBA, data)
		return nil
	}
	writer, err := r.c.stageDrillConfig(r.ctx, s, drillLaunchHBA, data)
	if writer != nil {
		_ = writer.Close()
	}
	drillAssert(t, swaps == 1, "stage name fixture did not replace the name in its own sync")
	assertDrillRefusal(t, err, "profile_rebound", "staged name replacement did not report a name rebound")
	drillAssert(t, writer == nil, "staged name replacement returned its original writer")
}

func testDrillPublishActualRenameError(t *testing.T) {
	r, root := drillPublishFixture(t)
	s := drillPublishAdmitted(t, r)
	renames := 0
	drillConfigRenameFault = func(dir *os.Root) error {
		renames++
		drillAssert(t, dir.Remove(drillLaunchPending) == nil, "actual rename fixture could not remove the pending name")
		return nil
	}
	err := r.c.publishDrillConfig(r.ctx, s, testRenderDrillProfile(t))
	drillAssert(t, renames == 1, "actual rename fixture did not reach the rename seam once")
	assertDrillRefusal(t, err, "profile_io", "failed filesystem rename did not report profile I/O")
	_, err = root.Lstat(drillLaunchConfig)
	drillAssert(t, errors.Is(err, os.ErrNotExist), "failed filesystem rename left a final file")
}

func drillPublishPendingSync(plant func()) func(*os.File) error {
	calls := 0
	return func(f *os.File) error {
		calls++
		if err := f.Sync(); err != nil {
			return err
		}
		if calls == 3 {
			plant()
		}
		return nil
	}
}

func drillPublishPendingOnly(root *os.Root) bool {
	_, pendingErr := root.Lstat(drillLaunchPending)
	_, finalErr := root.Lstat(drillLaunchConfig)
	return pendingErr == nil && errors.Is(finalErr, os.ErrNotExist)
}

func testDrillPublishEarlierBeforeRename(t *testing.T) {
	for _, row := range []struct{ leaf, name, reason, effect string }{
		{"hba", drillLaunchHBA, "earlier HBA replacement did not report a pre-rename rebound", "earlier HBA replacement crossed the rename boundary"},
		{"ident", drillLaunchIdent, "earlier ident replacement did not report a pre-rename rebound", "earlier ident replacement crossed the rename boundary"},
	} {
		t.Run(row.leaf, func(t *testing.T) {
			r, root := drillPublishFixture(t)
			s := drillPublishAdmitted(t, r)
			swaps, renames := 0, 0
			drillConfigSync = drillPublishPendingSync(func() {
				drillPublishReplaceName(t, root, row.name, drillCopyFixtureBytes(t, root, row.name))
				drillPublishNames(t, root, drillLaunchPending, drillReserveAllowance, drillReserveClone,
					drillRootRecordName, drillLaunchHBA, drillLaunchIdent)
				swaps++
			})
			drillConfigRenameFault = func(*os.Root) error { renames++; return nil }
			err := r.c.publishDrillConfig(r.ctx, s, testRenderDrillProfile(t))
			drillAssert(t, swaps == 1, "earlier-file fixture did not swap one name in pending sync")
			drillAssert(t, renames == 0 && drillPublishPendingOnly(root), row.effect)
			assertDrillRefusal(t, err, "profile_rebound", row.reason)
		})
	}
}

func testDrillPublishEarlierAfterRename(t *testing.T) {
	for _, row := range []struct{ leaf, name, failure string }{
		{"hba", drillLaunchHBA, "earlier HBA replacement did not report a post-rename rebound"},
		{"ident", drillLaunchIdent, "earlier ident replacement did not report a post-rename rebound"},
	} {
		t.Run(row.leaf, func(t *testing.T) {
			r, root := drillPublishFixture(t)
			s := drillPublishAdmitted(t, r)
			swaps := 0
			drillConfigReopenFault = func(*os.Root) error {
				drillPublishReplaceName(t, root, row.name, drillCopyFixtureBytes(t, root, row.name))
				swaps++
				return nil
			}
			err := r.c.publishDrillConfig(r.ctx, s, testRenderDrillProfile(t))
			drillAssert(t, swaps == 1, "post-rename earlier-file fixture did not swap one name")
			assertDrillRefusal(t, err, "profile_rebound", row.failure)
		})
	}
}

func testDrillPublishRecordBetweenProofs(t *testing.T) {
	t.Run("before_rename", func(t *testing.T) {
		testDrillPublishRecordReplacement(t, false, "pre-rename record replacement did not report a record rebound")
	})
	t.Run("after_rename", func(t *testing.T) {
		testDrillPublishRecordReplacement(t, true, "post-rename record replacement did not report a record rebound")
	})
}

func testDrillPublishRecordReplacement(t *testing.T, afterRename bool, failure string) {
	t.Helper()
	r, root := drillPublishFixture(t)
	s := drillPublishAdmitted(t, r)
	bytes := drillCopyFixtureBytes(t, root, drillRootRecordName)
	swaps, renames := 0, 0
	replace := func() {
		drillPublishReplaceName(t, root, drillRootRecordName, bytes)
		info, err := root.Stat(drillRootRecordName)
		held := make([]byte, len(bytes))
		n, heldErr := s.recordFile.ReadAt(held, 0)
		drillAssert(t, err == nil && !drillReserveSame(s.recordFile, info, err) &&
			heldErr == nil && n == len(held) && slices.Equal(held, bytes) &&
			slices.Equal(drillCopyFixtureBytes(t, root, drillRootRecordName), bytes),
			"record replacement fixture changed held contents or kept the old named identity")
		swaps++
	}
	drillConfigRenameFault = func(*os.Root) error { renames++; return nil }
	if afterRename {
		drillConfigReopenFault = func(*os.Root) error { replace(); return nil }
	} else {
		drillConfigSync = drillPublishPendingSync(replace)
	}
	err := r.c.publishDrillConfig(r.ctx, s, testRenderDrillProfile(t))
	drillAssert(t, swaps == 1, "record replacement fixture did not swap one name")
	if !afterRename {
		drillAssert(t, renames == 0 && drillPublishPendingOnly(root), "pre-rename record replacement crossed the rename boundary")
	}
	assertDrillRefusal(t, err, "profile_rebound", failure)
}

func testDrillPublishDecodedRecordDiffers(t *testing.T) {
	r, root := drillPublishFixture(t)
	s := drillPublishAdmitted(t, r)
	changed := s.record
	changed.CleanupDue = !changed.CleanupDue
	data := drillJSON(t, changed)
	decoded, err := drillParseRecord(data)
	drillAssert(t, err == nil && decoded == changed && decoded != s.record, "decoded record fixture did not build a different valid record")
	rewrites := 0
	drillConfigSync = drillPublishPendingSync(func() {
		f, err := drillCopyOpen(r.ctx, root, drillRootRecordName, true)
		drillAssert(t, err == nil, "decoded record fixture could not open the same record for writing")
		t.Cleanup(func() { _ = f.Close() })
		drillAssert(t, f.Truncate(0) == nil, "decoded record fixture could not truncate the record")
		drillCopyFixtureWrite(t, f, data)
		drillAssert(t, f.Close() == nil, "decoded record fixture could not close the writer")
		drillAssert(t, r.c.checkCopyRecord(r.ctx, s) == nil, "decoded record fixture did not preserve the record name and binding")
		got, err := drillReadHeldRecord(r.ctx, s.recordFile)
		drillAssert(t, err == nil && got == changed, "decoded record fixture did not change the retained file in place")
		rewrites++
	})
	err = r.c.publishDrillConfig(r.ctx, s, testRenderDrillProfile(t))
	drillAssert(t, rewrites == 1, "decoded record fixture did not rewrite the record during pending sync")
	assertDrillRefusal(t, err, "profile_rebound", "publication accepted a different decoded record under its original identity")
}
