//go:build linux || windows

package localcell

import (
	"context"
	"errors"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func drillPublishFixedSource(listener *drillCountingListener) func(context.Context) (net.Listener, error) {
	return func(context.Context) (net.Listener, error) { return listener, nil }
}

func testDrillPublishFresh(t *testing.T) {
	var markers []drillMarker
	for range 2 {
		r, root := drillPublishFixture(t)
		record := drillCopyFixtureBytes(t, root, drillRootRecordName)
		listener := drillFixtureListener(65535)
		h, err := drillPublishPrepare(r.ctx, t, r, r.lock, drillPublishFixedSource(listener))
		drillAssert(t, err == nil && h != nil && h.guard != nil && h.guard.listener == listener &&
			listener.closes == 0, "fresh publication lacked the selected live guard")
		main := drillCopyFixtureBytes(t, root, drillLaunchConfig)
		lines := strings.Split(string(main), "\n")
		var marker drillMarker
		valid := false
		for _, line := range lines {
			value, ok := strings.CutPrefix(line, "cluster_name='")
			if ok && strings.HasSuffix(value, "'") {
				marker, valid = parseDrillMarker(strings.TrimSuffix(value, "'"))
			}
		}
		drillAssert(t, valid && slices.Contains(lines, "port=65535") && slices.Equal(main, h.profile.main),
			"fresh publication did not persist its rendered marker and selected port")
		markers = append(markers, marker)
		drillPublishNames(t, root, drillReserveAllowance, drillReserveClone, drillRootRecordName, drillLaunchConfig, drillLaunchHBA, drillLaunchIdent)
		drillAssert(t, h.close() == nil && listener.closes == 1, "fresh publication did not close its candidate once")
		drillPublishRecordUnchanged(t, root, record)
	}
	drillAssert(t, len(markers) == 2 && markers[0] != markers[1], "fresh drills repeated the same published marker")
}

func testDrillPublishUnchanged(t *testing.T, clone bool) {
	r, root := drillPublishFixture(t)
	record := drillCopyFixtureBytes(t, root, drillRootRecordName)
	before := checkpointTreeState(t, r.c)
	listener := drillFixtureListener(65535)
	h, err := drillPublishPrepare(r.ctx, t, r, r.lock, drillPublishFixedSource(listener))
	after := checkpointTreeState(t, r.c)
	drillPrefix := "recovery/" + drillSequenceID + "/"
	for _, tree := range []map[string]retainedEntry{before, after} {
		maps.DeleteFunc(tree, func(name string, _ retainedEntry) bool {
			if clone {
				clonePrefix := drillPrefix + drillReserveClone
				return name != clonePrefix && !strings.HasPrefix(name, clonePrefix+"/")
			}
			return strings.HasPrefix(name, drillPrefix)
		})
	}
	failure := "publication did not preserve the source and kept checkpoint while publishing all files"
	if clone {
		failure = "publication did not preserve the clone while publishing all files"
	}
	drillAssert(t, h != nil && err == nil && maps.Equal(before, after), failure)
	drillPublishNames(t, root, drillReserveAllowance, drillReserveClone, drillRootRecordName, drillLaunchConfig, drillLaunchHBA, drillLaunchIdent)
	drillAssert(t, h.close() == nil && listener.closes == 1, "invariance row did not close its candidate once")
	drillPublishRecordUnchanged(t, root, record)
}

func testDrillPublishExisting(t *testing.T, names ...string) {
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			r, root := drillPublishFixture(t)
			record := drillCopyFixtureBytes(t, root, drillRootRecordName)
			foreign := []byte("existing private profile bytes")
			drillPublishPlant(t, root, name, foreign)
			before := checkpointTreeState(t, r.c)
			calls := 0
			listener := drillFixtureListener(65535)
			source := func(context.Context) (net.Listener, error) {
				calls++
				return listener, nil
			}
			h, err := drillPublishPrepare(r.ctx, t, r, r.lock, source)
			if calls != 0 || h != nil || err != (drillStartupError{reason: "target_exists"}) ||
				!maps.Equal(before, checkpointTreeState(t, r.c)) || !slices.Equal(foreign, drillCopyFixtureBytes(t, root, name)) {
				t.Fatalf("publication crossed the admission boundary for existing %s", name)
			}
			drillPublishRecordUnchanged(t, root, record)
		})
	}
}

func testDrillPublishLateFinal(t *testing.T) {
	r, root := drillPublishFixture(t)
	record := drillCopyFixtureBytes(t, root, drillRootRecordName)
	listener := drillFixtureListener(65535)
	foreign := []byte("late private profile bytes")
	planted := 0
	ctx := drillStartupProbe{r.ctx, func(stack string) {
		if planted == 0 && strings.HasPrefix(stack, "drillCopyContextResult|(*Cell).checkDrillProfileRecord|") {
			planted++
			drillPublishPlant(t, root, drillLaunchConfig, foreign)
		}
	}}
	h, err := drillPublishPrepare(ctx, t, r, r.lock, drillPublishFixedSource(listener))
	drillAssert(t, planted == 1 && h == nil && err == (drillStartupError{reason: "profile_rebound"}) &&
		slices.Equal(foreign, drillCopyFixtureBytes(t, root, drillLaunchConfig)), "publication crossed a final name planted after staging")
	drillPublishNames(t, root, drillReserveAllowance, drillReserveClone, drillRootRecordName, drillLaunchConfig, drillLaunchPending, drillLaunchHBA, drillLaunchIdent)
	drillAssert(t, listener.closes == 1, "late final refused without closing its candidate")
	drillPublishRecordUnchanged(t, root, record)
}

func testDrillPublishStageSwap(t *testing.T) {
	t.Run("final_identity_after_reopen", testDrillPublishFinalIdentity)
	t.Run("proof_reopen_refusal", func(t *testing.T) {
		t.Run("final", testDrillPublishFinalReopenRefusal)
		testDrillPublishStagedReopenPlatform(t)
	})
	t.Run("own_name_reason", testDrillPublishOwnNameReason)
	t.Run("actual_rename_error", testDrillPublishActualRenameError)
	t.Run("earlier_file_before_rename", testDrillPublishEarlierBeforeRename)
	t.Run("after_rename", testDrillPublishEarlierAfterRename)
	r, root := drillPublishFixture(t)
	record := drillCopyFixtureBytes(t, root, drillRootRecordName)
	s, err := drillStartupAdmit(r.ctx, r, r.lock)
	drillAssert(t, s != nil && err == nil, "stage swap fixture could not admit the verified clone")
	t.Cleanup(func() { _ = s.close() })
	const aside = "fixture.aside"
	data := []byte("same staged file bytes")
	swaps := 0
	proof := false
	ctx := drillStartupProbe{r.ctx, func(stack string) {
		proof = proof || strings.HasPrefix(stack, "drillCopySameName|(*Cell).stageDrillConfig|")
		if strings.HasPrefix(stack, "drillCopyOpen|(*Cell).stageDrillConfig|") {
			drillAssert(t, proof, "stage swap fixture had no prior name proof")
			swaps++
			drillAssert(t, root.Rename(drillLaunchHBA, aside) == nil, "stage swap fixture could not move the live writer")
			drillPublishPlant(t, root, drillLaunchHBA, data)
		}
	}}
	writer, err := r.c.stageDrillConfig(ctx, s, drillLaunchHBA, data)
	if writer != nil {
		_ = writer.Close()
	}
	drillAssert(t, swaps == 1 && writer == nil && err == (drillStartupError{reason: "profile_rebound"}),
		"stage proof accepted replacement identity with identical bytes")
	drillPublishNames(t, root, drillReserveAllowance, drillReserveClone, drillRootRecordName, drillLaunchHBA, aside)
	drillPublishRecordUnchanged(t, root, record)
}

func testDrillPublishRebind(t *testing.T, kind string) {
	for _, where := range []string{"before_rename", "after_rename"} {
		t.Run(where, func(t *testing.T) {
			r, root := drillPublishFixture(t)
			original := drillCopyFixtureBytes(t, root, drillRootRecordName)
			expected := original
			listener := drillFixtureListener(65535)
			planted := 0
			displace := func(name string) {
				t.Helper()
				from := r.c.path("recovery", drillSequenceID, name)
				to := r.c.path("recovery", "fixture.aside")
				drillAssert(t, os.Rename(from, to) == nil, "rebind fixture could not move the held object")
			}
			plant := func() {
				planted++
				switch kind {
				case "record_moved":
					displace(drillRootRecordName)
					drillPublishPlant(t, root, drillRootRecordName, original)
				case "record_changed":
					changed, parseErr := drillParseRecord(original)
					drillAssert(t, parseErr == nil, "rebind fixture could not parse its original record")
					changed.OperationID += "_other"
					expected = drillJSON(t, changed)
					f, openErr := drillCopyOpen(r.ctx, root, drillRootRecordName, true)
					drillAssert(t, openErr == nil, "rebind fixture could not write the held record")
					drillAssert(t, f.Truncate(0) == nil, "rebind fixture could not truncate the held record")
					drillCopyFixtureWrite(t, f, expected)
					drillAssert(t, f.Close() == nil, "rebind fixture could not close its writer")
				case "sibling_moved":
					bytes := drillCopyFixtureBytes(t, root, drillLaunchHBA)
					displace(drillLaunchHBA)
					drillPublishPlant(t, root, drillLaunchHBA, bytes)
				case "clone_moved":
					displace(drillReserveClone)
					drillAssert(t, privateDir(filepath.Join(r.c.recoveryDir(), drillSequenceID, drillReserveClone), true) == nil,
						"rebind fixture could not plant a different private clone")
				}
			}
			if where == "before_rename" {
				syncs := 0
				drillConfigSync = func(f *os.File) error {
					syncs++
					if syncs == 3 {
						plant()
					}
					return f.Sync()
				}
			} else {
				drillConfigReopenFault = func(*os.Root) error { plant(); return nil }
			}
			h, err := drillPublishPrepare(r.ctx, t, r, r.lock, drillPublishFixedSource(listener))
			main := drillLaunchPending
			if where == "after_rename" {
				main = drillLaunchConfig
			}
			_, finalErr := root.Lstat(drillLaunchConfig)
			finalMatches := errors.Is(finalErr, os.ErrNotExist)
			if where == "after_rename" {
				finalMatches = finalErr == nil
			}
			if planted != 1 || h != nil || err != (drillStartupError{reason: "profile_rebound"}) || !finalMatches {
				t.Fatalf("publication accepted %s %s", kind, where)
			}
			drillPublishNames(t, root, drillReserveAllowance, drillReserveClone, drillRootRecordName, main, drillLaunchHBA, drillLaunchIdent)
			if kind == "record_moved" {
				moved, readErr := os.ReadFile(r.c.path("recovery", "fixture.aside"))
				drillAssert(t, readErr == nil && slices.Equal(moved, original), "record rebind changed the displaced file")
			}
			drillAssert(t, listener.closes == 1, "rebind refusal did not close its candidate once")
			drillPublishRecordUnchanged(t, root, expected)
		})
	}
}

func testDrillPublishCommitEffects(t *testing.T, kind string) {
	r, root := drillPublishFixture(t)
	record := drillCopyFixtureBytes(t, root, drillRootRecordName)
	listener := drillFixtureListener(65535)
	faults, reopens := 0, 0
	const aside = "fixture.aside"
	var main []byte
	var syncs int
	dirSync := drillRootSync
	drillRootSync = func(dir *os.Root) error {
		syncs++
		return dirSync(dir)
	}
	drillConfigRenameFault = func(dir *os.Root) error {
		if kind == "rename_error" {
			faults++
			drillAssert(t, dir.Mkdir(drillLaunchConfig, 0o700) == nil, "rename fixture could not plant a directory at the destination")
		}
		return nil
	}
	drillConfigReopenFault = func(dir *os.Root) error {
		reopens++
		if kind == "rename_error" {
			return nil
		}
		faults++
		main = drillCopyFixtureBytes(t, dir, drillLaunchConfig)
		if kind == "published_links" {
			drillPublishLink(t, r, drillLaunchConfig)
			return nil
		}
		drillAssert(t, dir.Rename(drillLaunchConfig, aside) == nil, "reopen fixture could not move the published main")
		if kind == "published_swap" {
			drillPublishPlant(t, dir, drillLaunchConfig, main)
		}
		return nil
	}
	h, err := drillPublishPrepare(r.ctx, t, r, r.lock, drillPublishFixedSource(listener))
	want := []string{drillReserveAllowance, drillReserveClone, drillRootRecordName, drillLaunchHBA, drillLaunchIdent}
	switch kind {
	case "rename_error":
		drillAssert(t, faults == 1 && reopens == 0 && h == nil && err == (drillStartupError{reason: "profile_io"}),
			"publication continued after the physical rename failed")
		want = append(want, drillLaunchPending, drillLaunchConfig)
	case "published_links":
		drillAssert(t, faults == 1 && reopens == 1 && h == nil && err == (drillStartupError{reason: "profile_rebound"}),
			"publication accepted the published_links effect")
		drillAssert(t, slices.Equal(main, drillCopyFixtureBytes(t, root, drillLaunchConfig)), "linked final file lost its bytes")
		want = append(want, drillLaunchConfig)
	default:
		if faults != 1 || reopens != 1 || h != nil || err != (drillStartupError{reason: "profile_rebound"}) {
			t.Fatalf("publication accepted the %s effect", kind)
		}
		drillAssert(t, slices.Equal(main, drillCopyFixtureBytes(t, root, aside)), "reopen fixture did not retain the renamed bytes")
		want = append(want, aside)
		if kind == "published_swap" {
			drillAssert(t, slices.Equal(main, drillCopyFixtureBytes(t, root, drillLaunchConfig)), "reopen fixture did not plant identical bytes")
			want = append(want, drillLaunchConfig)
		}
	}
	drillAssert(t, syncs == 1 && listener.closes == 1, "failed publication passed final sync or left its guard live")
	drillPublishNames(t, root, want...)
	drillPublishRecordUnchanged(t, root, record)
}

func testDrillPublishCuts(t *testing.T, when string) {
	r, root := drillPublishFixture(t)
	record := drillCopyFixtureBytes(t, root, drillRootRecordName)
	operation, cancel := context.WithCancel(r.ctx)
	t.Cleanup(cancel)
	checks, writes, syncs, reopens, closes := 0, 0, 0, 0, 0
	ctx := drillStartupProbe{operation, func(stack string) {
		switch when {
		case "before_write":
			if strings.HasPrefix(stack, "drillCopyContextResult|(*Cell).stageDrillConfig|") {
				checks++
				if checks == 2 {
					cancel()
				}
			}
		case "after_rename":
			if strings.HasPrefix(stack, "drillCopyContextResult|(*Cell).publishDrillConfig|") {
				if _, statErr := root.Lstat(drillLaunchConfig); statErr == nil {
					checks++
					cancel()
				}
			}
		}
	}}
	drillConfigWrite = func(f *os.File, bytes []byte) (int, error) {
		writes++
		n, err := f.Write(bytes)
		if when == "after_write" {
			cancel()
		}
		return n, err
	}
	drillConfigSync = func(f *os.File) error {
		syncs++
		return f.Sync()
	}
	drillConfigReopenFault = func(*os.Root) error {
		reopens++
		return nil
	}
	drillConfigClose = func(f *os.File) error {
		closes++
		err := f.Close()
		if when == "last" && closes == 4 {
			cancel()
		}
		return err
	}
	want := []string{drillReserveAllowance, drillReserveClone, drillRootRecordName, drillLaunchHBA}
	var err error
	if when == "last" {
		// Observe the publisher directly. The entry checks cancellation again.
		s, admissionErr := drillStartupAdmit(r.ctx, r, r.lock)
		drillAssert(t, s != nil && admissionErr == nil, "last cut fixture could not admit the verified drill")
		t.Cleanup(func() { _ = s.close() })
		marker, valid := parseDrillMarker("drill-AAAAAAAAAAAAAAAAAAAAAAAAAA")
		profile, rendered := renderDrillProfile(65535, marker)
		drillAssert(t, valid && rendered, "last cut fixture could not render a profile")
		err = r.c.publishDrillConfig(ctx, s, profile)
	} else {
		listener := drillFixtureListener(65535)
		var h *drillStartupHandoff
		h, err = drillPublishPrepare(ctx, t, r, r.lock, drillPublishFixedSource(listener))
		if h != nil || listener.closes != 1 {
			t.Fatalf("publication retained a guard across the %s cut", when)
		}
	}
	var atCut bool
	switch when {
	case "before_write":
		atCut = checks == 2 && writes == 0 && syncs == 0 && reopens == 0 && closes == 1 &&
			len(drillCopyFixtureBytes(t, root, drillLaunchHBA)) == 0
	case "after_write":
		atCut = writes == 1 && syncs == 0 && reopens == 0 && closes == 1 &&
			len(drillCopyFixtureBytes(t, root, drillLaunchHBA)) != 0
	case "after_rename":
		atCut = checks == 1 && writes == 3 && syncs == 3 && reopens == 0 && closes == 3
		want = append(want, drillLaunchConfig, drillLaunchIdent)
	case "last":
		atCut = writes == 3 && syncs == 3 && reopens == 1 && closes == 4
		want = append(want, drillLaunchConfig, drillLaunchIdent)
	}
	if !errors.Is(err, context.Canceled) || !atCut {
		t.Fatalf("publication crossed the %s operation cut", when)
	}
	drillPublishNames(t, root, want...)
	drillPublishRecordUnchanged(t, root, record)
}

func testDrillPublishResume(t *testing.T, kind string) {
	r, root := drillPublishFixture(t)
	record := drillCopyFixtureBytes(t, root, drillRootRecordName)
	first := drillFixtureListener(65535)
	faults := 0
	if kind == "partial" {
		drillConfigSync = func(*os.File) error {
			faults++
			return errors.New("resume fixture stage sync failed")
		}
	}
	h, err := drillPublishPrepare(r.ctx, t, r, r.lock, drillPublishFixedSource(first))
	if kind == "partial" {
		drillAssert(t, faults == 1 && h == nil && err == (drillStartupError{reason: "profile_io"}), "resume fixture did not leave a partial profile")
	} else {
		drillAssert(t, h != nil && err == nil && h.close() == nil, "resume fixture did not leave a complete profile")
	}
	drillAssert(t, first.closes == 1, "resume fixture kept its first candidate live")
	drillPublishRecordUnchanged(t, root, record)
	before := checkpointTreeState(t, r.c)
	calls := 0
	next := func(context.Context) (net.Listener, error) {
		calls++
		return drillFixtureListener(65535), nil
	}
	nextCtx, cancel := context.WithCancel(r.ctx)
	t.Cleanup(cancel)
	h, err = drillPublishPrepare(nextCtx, t, r, r.lock, next)
	if h != nil || err != (drillStartupError{reason: "target_exists"}) || calls != 0 ||
		!maps.Equal(before, checkpointTreeState(t, r.c)) || kind == "partial" && faults != 1 {
		t.Fatalf("publication treated %s verified residue as authority to resume", kind)
	}
	drillPublishRecordUnchanged(t, root, record)
}

func testDrillPublishVerifiedResume(t *testing.T) {
	r, root := drillPublishFixture(t)
	record := drillCopyFixtureBytes(t, root, drillRootRecordName)
	drillPublishRecordUnchanged(t, root, record)
	listener := drillFixtureListener(65535)
	h, err := drillPublishPrepare(r.ctx, t, r, r.lock, drillPublishFixedSource(listener))
	// A bare verified checkpoint can prepare a fresh profile. It cannot use
	// that verified state to acquire a second capability over existing files.
	drillAssert(t, h != nil && err == nil && listener.closes == 0 && h.close() == nil,
		"bare verified record could not prepare exactly one live profile")
	drillPublishRecordUnchanged(t, root, record)
	h, err = drillPublishPrepare(r.ctx, t, r, r.lock, func(context.Context) (net.Listener, error) {
		t.Fatal("verified resume asked for another candidate")
		return nil, errors.New("unexpected candidate request")
	})
	drillAssert(t, h == nil && err == (drillStartupError{reason: "target_exists"}),
		"verified resume returned a second capability over a published profile")
	drillPublishRecordUnchanged(t, root, record)
}

func testDrillPublishDiscard(t *testing.T) {
	r, root := drillPublishFixture(t)
	original := drillCopyFixtureBytes(t, root, drillRootRecordName)
	listener := drillFixtureListener(65535)
	h, err := drillPublishPrepare(r.ctx, t, r, r.lock, drillPublishFixedSource(listener))
	drillAssert(t, h != nil && err == nil && h.close() == nil && listener.closes == 1,
		"discard fixture could not leave a closed profile")
	drillPublishRecordUnchanged(t, root, original)
	record, parseErr := drillParseRecord(original)
	drillAssert(t, parseErr == nil, "discard fixture did not have a valid verified record")
	other := record
	other.DrillID = "drill_bbbbbbbbbbbbbbbb"
	otherDir := drillRootPlant(t, r.c, other.DrillID, other)
	before := checkpointTreeState(t, r.c)
	drillAssert(t, root.Close() == nil, "discard fixture could not close the drill root")
	err = r.c.deleteDrillLocked(drillSequenceID)
	after := checkpointTreeState(t, r.c)
	for name := range before {
		prefix := "recovery/" + drillSequenceID
		if name == prefix || strings.HasPrefix(name, prefix+"/") {
			delete(before, name)
		}
	}
	drillAssert(t, err == nil && drillRootGone(r.c, drillSequenceID) && drillRootKept(t, otherDir, other) && maps.Equal(before, after),
		"exact profile discard changed an unrelated entry or kept its own drill")
}

func testDrillPublishEntryCut(t *testing.T) {
	r, root := drillPublishFixture(t)
	record := drillCopyFixtureBytes(t, root, drillRootRecordName)
	listener := drillFixtureListener(65535)
	operation, cancel := context.WithCancel(r.ctx)
	t.Cleanup(cancel)
	checks := 0
	ctx := drillStartupProbe{operation, func(stack string) {
		if strings.HasPrefix(stack, "drillCopyContextResult|(*Cell).prepareDrillStartupWithSource|") {
			checks++
			if checks == 2 {
				cancel()
			}
		}
	}}
	h, err := drillPublishPrepare(ctx, t, r, r.lock, drillPublishFixedSource(listener))
	if checks != 2 || h != nil || !errors.Is(err, context.Canceled) || listener.closes != 1 {
		t.Fatal("publication returned a capability across the final entry cut")
	}
	drillPublishNames(t, root, drillReserveAllowance, drillReserveClone, drillRootRecordName, drillLaunchConfig, drillLaunchHBA, drillLaunchIdent)
	drillPublishRecordUnchanged(t, root, record)
}

func testDrillPublishStageLinks(t *testing.T) {
	t.Run("final_extra_link", testDrillPublishFinalLink)
	r, root := drillPublishFixture(t)
	record := drillCopyFixtureBytes(t, root, drillRootRecordName)
	listener := drillFixtureListener(65535)
	calls := 0
	drillConfigSync = func(f *os.File) error {
		calls++
		if calls == 1 {
			drillPublishLink(t, r, drillLaunchHBA)
		}
		return f.Sync()
	}
	h, err := drillPublishPrepare(r.ctx, t, r, r.lock, drillPublishFixedSource(listener))
	drillAssert(t, h == nil && err == (drillStartupError{reason: "profile_rebound"}) && calls == 1,
		"stage proof accepted a second hard link to its writer")
	drillPublishNames(t, root, drillReserveAllowance, drillReserveClone, drillRootRecordName, drillLaunchHBA)
	drillAssert(t, listener.closes == 1, "stage link refusal did not close its candidate once")
	drillPublishRecordUnchanged(t, root, record)
}

func drillPublishLink(t *testing.T, r *drillReserveRun, name string) {
	t.Helper()
	from := r.c.path("recovery", drillSequenceID, name)
	to := r.c.path("recovery", "fixture.link")
	drillAssert(t, os.Link(from, to) == nil, "publication fixture could not create a second hard link")
}

func testDrillPublishSameSizeBytes(t *testing.T) {
	r, root := drillPublishFixture(t)
	record := drillCopyFixtureBytes(t, root, drillRootRecordName)
	listener := drillFixtureListener(65535)
	call := 0
	drillConfigWrite = func(f *os.File, data []byte) (int, error) {
		call++
		if call != 1 {
			return f.Write(data)
		}
		drillAssert(t, len(data) != 0, "profile fixture did not render any bytes")
		changed := slices.Clone(data)
		changed[0] ^= 1
		return f.Write(changed)
	}
	h, err := drillPublishPrepare(r.ctx, t, r, r.lock, drillPublishFixedSource(listener))
	drillAssert(t, h == nil && err == (drillStartupError{reason: "profile_rebound"}) && call == 1,
		"profile read accepted different bytes of the expected length")
	drillPublishNames(t, root, drillReserveAllowance, drillReserveClone, drillRootRecordName, drillLaunchHBA)
	drillAssert(t, listener.closes == 1, "byte refusal did not close its candidate once")
	drillPublishRecordUnchanged(t, root, record)
}
