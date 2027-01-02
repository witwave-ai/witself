//go:build unix

package trust

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

const (
	managedTestGeneration = "stable-1-0123456789abcdef"
	managedTestPrevious   = "{\"revision\":1}\n"
	managedTestNext       = "{\"revision\":2}\n"
	managedTestProgress   = "{\"revision\":3}\n"
	managedTestConflict   = "{\"revision\":4}\n"
	managedTestAbandoned  = "abandoned bytes\n"
)

type managedTestDestination struct {
	label, dir, name, pending string
	record                    managedRecord
}

var managedTestDestinations = []managedTestDestination{
	{"trust", "trust", "trust-state.json", ".trust-state.json.pending", managedTrustState},
	{"channel", "channel", "receipt.json", ".receipt.json.pending", managedChannelReceipt},
	{"journal", "payload", "handoff.json", ".handoff.json.pending", managedHandoff},
	{"generation", "payload/" + managedTestGeneration, "generation.json", ".generation.json.pending", managedGeneration},
}

var managedTestEvidence = []string{
	"trust/.trust-state.lock", "channel/.channel-receipt.lock", "payload/.handoff.lock", "evidence",
}

func managedTestOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func managedTestRoot(t *testing.T) string {
	t.Helper()
	temp, err := filepath.EvalSymlinks(t.TempDir())
	managedTestOK(t, err)
	root := filepath.Join(temp, "root")
	managedTestOK(t, os.Mkdir(root, 0700))
	return root
}

func managedTestWrite(t *testing.T, path, body string) {
	t.Helper()
	managedTestOK(t, os.WriteFile(path, []byte(body), 0600))
}

func managedTestStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	managedTestOK(t, err)
	return info
}

func managedTestMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("expected absence")
	}
}

func managedTestFile(t *testing.T, path, body string, identity os.FileInfo) os.FileInfo {
	t.Helper()
	info := managedTestStat(t, path)
	if !managedPrivatePending(info) || (identity != nil && !os.SameFile(identity, info)) {
		t.Fatal("unexpected private file identity or metadata")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != body {
		t.Fatal("unexpected private file contents")
	}
	return info
}

type managedTestEvidenceFile struct {
	path     string
	body     string
	identity os.FileInfo
}

func managedTestFixture(t *testing.T, d managedTestDestination) (root string, verifyEvidence func()) {
	t.Helper()
	root = managedTestRoot(t)
	var evidence []managedTestEvidenceFile
	for _, record := range managedTestDestinations {
		managedTestOK(t, os.MkdirAll(filepath.Join(root, record.dir), 0700))
		path := filepath.Join(root, record.dir, record.name)
		managedTestWrite(t, path, managedTestPrevious)
		if record != d {
			evidence = append(evidence, managedTestEvidenceFile{path, managedTestPrevious, managedTestStat(t, path)})
		}
	}
	for _, name := range managedTestEvidence {
		path := filepath.Join(root, name)
		managedTestWrite(t, path, "stable evidence\n")
		evidence = append(evidence, managedTestEvidenceFile{path, "stable evidence\n", managedTestStat(t, path)})
	}
	return root, func() {
		t.Helper()
		for _, file := range evidence {
			managedTestFile(t, file.path, file.body, file.identity)
		}
	}
}

func (d managedTestDestination) open(t *testing.T, root string) *managedRecordTarget {
	t.Helper()
	handle, err := os.OpenRoot(root)
	managedTestOK(t, err)
	t.Cleanup(func() { managedTestOK(t, handle.Close()) })
	site := managedRecordSite{
		root: handle, directory: managedTestStat(t, filepath.Join(root, d.dir)), record: d.record,
	}
	if d.record == managedGeneration {
		site.generation = managedTestGeneration
	}
	target, err := site.open()
	managedTestOK(t, err)
	t.Cleanup(func() { managedTestOK(t, target.dir.Close()) })
	if target.relative != d.dir || target.name != d.name || target.pending != d.pending {
		t.Fatal("destination mapping differs from the reserved path")
	}
	return target
}

func managedTestChange() managedPublicationChange {
	return managedPublicationChange{
		previous: []byte(managedTestPrevious),
		next:     []byte(managedTestNext),
		classifyOther: func(current []byte) managedPublicationOutcome {
			switch string(current) {
			case managedTestProgress:
				return managedProgressed
			case managedTestConflict:
				return managedConflicting
			default:
				return managedInconclusive
			}
		},
	}
}

type managedTestForeignInfo struct {
	os.FileInfo
	stat syscall.Stat_t
}

func (i managedTestForeignInfo) Sys() any { return &i.stat }

func TestManagedPublicationRemnants(t *testing.T) {
	for _, d := range managedTestDestinations {
		t.Run(d.label, func(t *testing.T) {
			for _, scenario := range []string{
				"abandoned", "two-links", "symlink", "directory", "permissions", "wrong-owner-modeled",
				"failed-observation-modeled", "substitution", "file-after-absence", "symlink-after-absence",
				"source-substitution", "source-linked-after-sync", "prefix-lookalike", "scratch-random",
			} {
				t.Run(scenario, func(t *testing.T) {
					testManagedRemnant(t, d, scenario)
				})
			}
		})
	}
}

func testManagedRemnant(t *testing.T, d managedTestDestination, scenario string) {
	t.Helper()
	root, verifyEvidence := managedTestFixture(t, d)
	target := d.open(t, root)
	dir := filepath.Join(root, d.dir)
	named, pending := filepath.Join(dir, d.name), filepath.Join(dir, d.pending)
	prior := managedTestStat(t, named)
	var probe managedPublicationProbe
	var preserved string

	switch scenario {
	case "abandoned", "wrong-owner-modeled", "failed-observation-modeled", "substitution", "scratch-random":
		managedTestWrite(t, pending, managedTestAbandoned)
		preserved = pending
	case "two-links":
		managedTestWrite(t, pending, managedTestAbandoned)
		managedTestOK(t, os.Link(pending, pending+".other"))
		preserved = pending
	case "symlink":
		managedTestOK(t, os.Symlink(d.name, pending))
		preserved = pending
	case "directory":
		managedTestOK(t, os.Mkdir(pending, 0700))
		managedTestWrite(t, filepath.Join(pending, "member"), managedTestAbandoned)
		preserved = pending
	case "permissions":
		managedTestWrite(t, pending, managedTestAbandoned)
		managedTestOK(t, os.Chmod(pending, 0640))
		preserved = pending
	case "prefix-lookalike":
		preserved = pending + "-extra"
		managedTestWrite(t, preserved, managedTestAbandoned)
	}
	var old, displaced os.FileInfo
	if preserved != "" {
		old = managedTestStat(t, preserved)
	}

	switch scenario {
	case "abandoned":
		var created os.FileInfo
		probe.at = func(point managedPublicationPoint) error {
			if point == managedCreated {
				created = managedTestFile(t, pending, "", nil)
				if os.SameFile(created, old) {
					t.Fatal("abandoned object was adopted")
				}
				managedTestFile(t, named, managedTestPrevious, prior)
			}
			return nil
		}
		managedTestPublish(t, target, managedTestChange(), probe, managedPublished, nil)
		if created == nil {
			t.Fatal("creation was not observed")
		}
		managedTestFile(t, named, managedTestNext, created)
		managedTestMissing(t, pending)
		verifyEvidence()
		return
	case "wrong-owner-modeled":
		stat := *old.Sys().(*syscall.Stat_t)
		if !managedPrivatePending(managedTestForeignInfo{FileInfo: old, stat: stat}) {
			t.Fatal("owned pending wrapper was rejected")
		}
		stat.Uid++
		foreign := managedTestForeignInfo{FileInfo: old, stat: stat}
		if managedPrivatePending(foreign) {
			t.Fatal("wrong-owner pending wrapper was accepted")
		}
		probe.pendingStat = func(name string) (os.FileInfo, error) {
			if name != d.pending {
				t.Fatal("observation reached a different sibling")
			}
			return foreign, nil
		}
	case "failed-observation-modeled":
		probe.pendingStat = func(name string) (os.FileInfo, error) {
			if name != d.pending {
				t.Fatal("observation reached a different sibling")
			}
			return nil, io.ErrUnexpectedEOF
		}
	case "substitution":
		probe.at = func(point managedPublicationPoint) error {
			if point == managedPendingObserved {
				managedTestOK(t, os.Rename(pending, pending+".other"))
				managedTestWrite(t, pending, managedTestConflict)
				displaced, old = old, managedTestStat(t, pending)
			}
			return nil
		}
	case "file-after-absence", "symlink-after-absence":
		probe.at = func(point managedPublicationPoint) error {
			if point == managedPendingObserved {
				if scenario == "file-after-absence" {
					managedTestWrite(t, pending, managedTestAbandoned)
				} else {
					managedTestOK(t, os.Symlink("absent-referent", pending))
				}
				old, preserved = managedTestStat(t, pending), pending
			}
			return nil
		}
	case "source-substitution", "source-linked-after-sync":
		probe.at = func(point managedPublicationPoint) error {
			if point == managedSourceSynced {
				if scenario == "source-substitution" {
					managedTestOK(t, os.Rename(pending, pending+".other"))
					managedTestWrite(t, pending, managedTestNext)
				} else {
					managedTestOK(t, os.Link(pending, pending+".other"))
				}
				old, preserved = managedTestStat(t, pending), pending
			}
			return nil
		}
	case "prefix-lookalike":
		managedTestPublish(t, target, managedTestChange(), probe, managedPublished, nil)
		managedTestFile(t, named, managedTestNext, nil)
		managedTestFile(t, preserved, managedTestAbandoned, old)
		managedTestMissing(t, pending)
		verifyEvidence()
		return
	case "scratch-random":
		testManagedRandomScratch(t, d, dir, pending, old)
		managedTestFile(t, named, managedTestNext, nil)
		managedTestFile(t, pending, managedTestAbandoned, old)
		verifyEvidence()
		return
	}

	managedTestPublish(t, target, managedTestChange(), probe, managedUnchanged, ReasonStateIO)
	managedTestFile(t, named, managedTestPrevious, prior)
	if preserved == "" || old == nil {
		t.Fatal("missing preservation witness")
	}
	if now := managedTestStat(t, preserved); !os.SameFile(old, now) || now.Mode() != old.Mode() {
		t.Fatal("unexplained object changed")
	}
	switch scenario {
	case "substitution":
		managedTestFile(t, pending+".other", managedTestAbandoned, displaced)
		managedTestFile(t, pending, managedTestConflict, old)
	case "symlink", "symlink-after-absence":
		referent := d.name
		if scenario == "symlink-after-absence" {
			referent = "absent-referent"
			managedTestMissing(t, filepath.Join(dir, referent))
		}
		where, err := os.Readlink(pending)
		if err != nil || where != referent {
			t.Fatal("link changed")
		}
	case "directory":
		managedTestFile(t, filepath.Join(pending, "member"), managedTestAbandoned, nil)
	case "source-substitution":
		managedTestFile(t, pending, managedTestNext, old)
		if moved := managedTestFile(t, pending+".other", managedTestNext, nil); os.SameFile(old, moved) {
			t.Fatal("cleanup adopted the substituted source")
		}
	default:
		want := managedTestAbandoned
		if scenario == "source-linked-after-sync" {
			want = managedTestNext
		}
		data, err := os.ReadFile(pending)
		if err != nil || string(data) != want {
			t.Fatal("preserved bytes changed")
		}
		if scenario == "two-links" || scenario == "source-linked-after-sync" {
			if sibling := managedTestStat(t, pending+".other"); !os.SameFile(old, sibling) || sibling.Sys().(*syscall.Stat_t).Nlink != 2 {
				t.Fatal("hard-link pair changed")
			}
		}
	}
	verifyEvidence()
}

func testManagedRandomScratch(t *testing.T, d managedTestDestination, dir, pending string, old os.FileInfo) {
	t.Helper()
	before, err := os.ReadDir(dir)
	managedTestOK(t, err)
	ops, err := newPrivateRecordOps(dir, true)
	managedTestOK(t, err)
	defer func() { managedTestOK(t, ops.close()) }()
	prefix := ".handoff-tmp-"
	if d.record == managedTrustState {
		prefix = ".trust-state-"
	}
	var temporary string
	managedTestOK(t, writePrivateRecord(ops, d.name, prefix, []byte(managedTestNext), func() error {
		entries, err := os.ReadDir(dir)
		managedTestOK(t, err)
		for _, entry := range entries {
			if slices.ContainsFunc(before, func(old os.DirEntry) bool { return old.Name() == entry.Name() }) {
				continue
			}
			if temporary != "" || !strings.HasPrefix(entry.Name(), prefix) || len(entry.Name()) == len(prefix) {
				t.Fatal("unexpected scratch temporary")
			}
			temporary = entry.Name()
		}
		if temporary == "" {
			t.Fatal("scratch writer created no random sibling")
		}
		managedTestFile(t, filepath.Join(dir, temporary), managedTestNext, nil)
		managedTestFile(t, pending, managedTestAbandoned, old)
		return nil
	}))
	managedTestMissing(t, filepath.Join(dir, temporary))
}

func managedTestPublish(t *testing.T, target *managedRecordTarget, change managedPublicationChange, probe managedPublicationProbe, want managedPublicationOutcome, wantErr error) {
	t.Helper()
	got, _, err := target.publish(change, probe, false)
	if got != want || err != wantErr {
		t.Fatalf("publication outcome/error = %d/%v, want %d/%v", got, err, want, wantErr)
	}
}

func TestManagedPublicationLegacyStages(t *testing.T) {
	destination := managedTestDestinations[2]
	for _, row := range []struct {
		name string
		stop managedPublicationPoint
		want UpdatePublicationStages
	}{
		{"no_write", managedCreated, UpdatePublicationStages{
			Attempted: true, Check: UpdatePublicationOld, Reopened: true,
		}},
		{"source_synced", managedSourceSynced, UpdatePublicationStages{
			Attempted: true, FullWrite: true, FileSynced: true, Check: UpdatePublicationOld, Reopened: true,
		}},
		{"renamed", managedRenamed, UpdatePublicationStages{
			Attempted: true, FullWrite: true, FileSynced: true, Renamed: true, Check: UpdatePublicationNew,
		}},
		{"complete", 0, UpdatePublicationStages{
			Attempted: true, FullWrite: true, FileSynced: true, Closed: true, Renamed: true, ParentOpened: true, ParentSynced: true,
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, verifyEvidence := managedTestFixture(t, destination)
			target := destination.open(t, root)
			points := []managedPublicationPoint{
				managedPendingObserved, managedCreated, managedSourceSynced, managedBeforeRename, managedRenameReady,
				managedRenamed, managedDirectorySynced,
			}
			cut := errors.New("modeled cut")
			var seen []managedPublicationPoint
			probe := managedPublicationProbe{at: func(point managedPublicationPoint) error {
				seen = append(seen, point)
				if point == row.stop {
					return cut
				}
				return nil
			}}
			_, stages, err := target.publish(managedTestChange(), probe, false)
			if row.stop != 0 {
				points = points[:slices.Index(points, row.stop)+1]
				if err != cut {
					t.Fatal("legacy call lost its first error")
				}
			} else {
				managedTestOK(t, err)
			}
			if !slices.Equal(seen, points) {
				t.Fatalf("legacy cut points = %v, want %v", seen, points)
			}
			if stages != row.want {
				t.Fatalf("legacy stages = %+v, want %+v", stages, row.want)
			}
			verifyEvidence()
		})
	}
}

func TestManagedPublicationFinalCheck(t *testing.T) {
	destination := managedTestDestinations[2]
	refused := errors.New("final check refused")
	for _, row := range []struct {
		name string
		err  error
	}{{"rename", nil}, {"refuse", refused}} {
		t.Run(row.name, func(t *testing.T) {
			root, verifyEvidence := managedTestFixture(t, destination)
			named := filepath.Join(root, destination.dir, destination.name)
			prior := managedTestStat(t, named)
			info, err := unixPrivateRecordInfo(prior)
			managedTestOK(t, err)
			identity := [2]uint64(info.identity[:2])
			var full, heldAfterFull, finalAccepted, renamed bool
			var finalCalls int
			var publishedIdentity UpdateFileIdentity
			var publishedPin *os.File
			probe := managedPublicationProbe{
				priorIdentity:     &identity,
				publishedIdentity: &publishedIdentity,
				publishedPin:      &publishedPin,
				at: func(managedPublicationPoint) error {
					if finalAccepted && !renamed {
						t.Fatal("publication hook ran between the final check and rename")
					}
					return nil
				},
				beforeRename: func() error {
					full = true
					return nil
				},
				checkHolds: func() error {
					if finalAccepted && !renamed {
						t.Fatal("holds were checked between the final check and rename")
					}
					heldAfterFull = full
					return nil
				},
				finalCheck: func() error {
					finalCalls++
					if !heldAfterFull {
						t.Fatal("final check preceded the full check or its hold recheck")
					}
					finalAccepted = row.err == nil
					return row.err
				},
				rename: func(dir *os.Root, pending, name string) error {
					if !finalAccepted {
						t.Fatal("rename preceded an accepted final check")
					}
					renamed = true
					return dir.Rename(pending, name)
				},
			}
			target := destination.open(t, root)
			outcome, stages, err := target.publish(managedTestChange(), probe, true)
			if publishedPin != nil {
				t.Cleanup(func() { _ = publishedPin.Close() })
			}
			if finalCalls != 1 || err != row.err {
				t.Fatalf("final check calls = %d, error = %v", finalCalls, err)
			}
			if row.err == nil {
				if !renamed || outcome != managedPublished || !stages.Renamed || !stages.RenameTried {
					t.Fatal("accepted final check lost replacement evidence")
				}
				published := managedTestFile(t, named, managedTestNext, nil)
				info, err := unixPrivateRecordInfo(published)
				managedTestOK(t, err)
				if publishedIdentity != (UpdateFileIdentity{Device: info.identity[0], Inode: info.identity[1]}) {
					t.Fatal("publication evidence did not identify the written inode")
				}
				if publishedPin == nil {
					t.Fatal("publication did not transfer its inode pin")
				}
				pinInfo, err := publishedPin.Stat()
				if err != nil || !os.SameFile(pinInfo, published) {
					t.Fatal("publication transferred a closed or unrelated inode pin")
				}
			} else {
				if publishedPin != nil || renamed || outcome != managedUnchanged || stages.Renamed || stages.RenameTried || stages.Check != UpdatePublicationOld {
					t.Fatal("refused final check lost old-image evidence")
				}
				managedTestFile(t, named, managedTestPrevious, prior)
			}
			verifyEvidence()
		})
	}
}

func TestManagedPublicationRechecksPendingAfterFullRound(t *testing.T) {
	d := managedTestDestinations[2]
	for _, row := range []struct {
		name string
		edit func(*testing.T, string)
	}{
		{"same_bytes_new_inode", func(t *testing.T, pending string) {
			managedTestOK(t, os.Rename(pending, pending+".saved"))
			managedTestWrite(t, pending, managedTestNext)
		}},
		{"different_bytes_same_inode", func(t *testing.T, pending string) {
			info := managedTestStat(t, pending)
			managedTestWrite(t, pending, managedTestConflict)
			managedTestFile(t, pending, managedTestConflict, info)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, verifyEvidence := managedTestFixture(t, d)
			dir := filepath.Join(root, d.dir)
			named, pending := filepath.Join(dir, d.name), filepath.Join(dir, d.pending)
			prior := managedTestStat(t, named)
			info, err := unixPrivateRecordInfo(prior)
			managedTestOK(t, err)
			priorIdentity := [2]uint64(info.identity[:2])
			var round, final bool
			probe := managedPublicationProbe{
				priorIdentity: &priorIdentity,
				beforeRename: func() error {
					round = true
					managedTestFile(t, pending, managedTestNext, nil)
					row.edit(t, pending)
					return nil
				},
				finalCheck: func() error {
					final = true
					return nil
				},
			}
			target := d.open(t, root)
			outcome, stages, err := target.publish(managedTestChange(), probe, true)
			if !round || final || stages.RenameTried || stages.Renamed {
				t.Fatal("changed pending source reached the final check or rename")
			}
			if err != ReasonStateIO || outcome != managedUnchanged || stages.Check != UpdatePublicationOld {
				t.Fatal("pending refusal did not retain evidence of the old record")
			}
			managedTestFile(t, named, managedTestPrevious, prior)
			verifyEvidence()
		})
	}
}

func TestManagedPublicationHoldLoss(t *testing.T) {
	d := managedTestDestinations[2]
	lost := errors.New("modeled exclusion loss")
	interrupted := errors.New("modeled publication failure")
	for _, row := range []struct {
		name, pendingBody string
		point             managedPublicationPoint
		remnant           bool
		keepPending       bool
		stages            UpdatePublicationStages
	}{
		{"remove-remnant", managedTestAbandoned, managedPendingObserved, true, true, UpdatePublicationStages{
			Attempted: true, Check: UpdatePublicationOld, Reopened: true,
		}},
		{"create-after-removal", "", managedPendingObserved, true, false, UpdatePublicationStages{
			Attempted: true, Check: UpdatePublicationOld, Reopened: true,
		}},
		{"write", "", managedCreated, false, true, UpdatePublicationStages{
			Attempted: true, Check: UpdatePublicationOld, Reopened: true,
		}},
		{"file-sync", managedTestNext, managedWritten, false, true, UpdatePublicationStages{
			Attempted: true, FullWrite: true, Check: UpdatePublicationOld, Reopened: true,
		}},
		{"rename", managedTestNext, managedRenameReady, false, true, UpdatePublicationStages{
			Attempted: true, FullWrite: true, FileSynced: true, Closed: true, Check: UpdatePublicationOld, Reopened: true,
		}},
		{"directory-sync", "", managedDirectoryOpened, false, false, UpdatePublicationStages{
			Attempted: true, FullWrite: true, FileSynced: true, Closed: true, RenameTried: true, Renamed: true,
			ParentOpened: true, Check: UpdatePublicationNew,
		}},
		{"cleanup", managedTestNext, managedSourceSynced, false, true, UpdatePublicationStages{
			Attempted: true, FullWrite: true, FileSynced: true, Check: UpdatePublicationOld, Reopened: true,
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, verifyEvidence := managedTestFixture(t, d)
			dir := filepath.Join(root, d.dir)
			named, pending := filepath.Join(dir, d.name), filepath.Join(dir, d.pending)
			wantNames := managedPublicationNames(t, dir)
			prior := managedTestStat(t, named)
			var remnant os.FileInfo
			if row.remnant {
				managedTestWrite(t, pending, managedTestAbandoned)
				remnant = managedTestStat(t, pending)
			}
			var reached managedPublicationPoint
			probe := managedPublicationProbe{
				at: func(point managedPublicationPoint) error {
					reached = point
					if row.name == "cleanup" && point == row.point {
						return interrupted
					}
					return nil
				},
				checkHolds: func() error {
					if reached != row.point {
						return nil
					}
					if row.remnant {
						_, err := os.Lstat(pending)
						if err != nil && !errors.Is(err, os.ErrNotExist) {
							t.Fatal(err)
						}
						// Removing the old inode and creating the new one have
						// separate checks after the same observation checkpoint.
						if (err == nil) != row.keepPending {
							return nil
						}
					}
					return lost
				},
			}
			target := d.open(t, root)
			outcome, stages, err := target.publish(managedTestChange(), probe, true)
			wantErr, wantOutcome, wantBody := error(lost), managedUnchanged, managedTestPrevious
			if row.name == "cleanup" {
				wantErr = interrupted
			}
			if row.stages.Renamed {
				wantOutcome, wantBody, prior = managedPublishedWithError, managedTestNext, nil
			}
			if err != wantErr || outcome != wantOutcome || stages != row.stages {
				t.Fatalf("publication crossed the lost hold: outcome %d, stages %+v, error %v", outcome, stages, err)
			}
			managedTestFile(t, named, wantBody, prior)
			if row.keepPending {
				wantNames = append(wantNames, d.pending)
				slices.Sort(wantNames)
			}
			if got := managedPublicationNames(t, dir); !slices.Equal(got, wantNames) {
				t.Fatalf("names after hold loss = %v, want %v", got, wantNames)
			}
			if row.keepPending {
				managedTestFile(t, pending, row.pendingBody, remnant)
			}
			verifyEvidence()
		})
	}
}

func TestManagedPublicationCleanupAfterRefusal(t *testing.T) {
	d := managedTestDestinations[2]
	root, verifyEvidence := managedTestFixture(t, d)
	dir := filepath.Join(root, d.dir)
	named, pending := filepath.Join(dir, d.name), filepath.Join(dir, d.pending)
	managedTestWrite(t, pending, managedTestNext)
	identity, prior := managedTestStat(t, pending), managedTestStat(t, named)
	wantNames := managedPublicationNames(t, dir)
	probe := managedPublicationProbe{
		holdErr:    errors.New("modeled exclusion loss"),
		checkHolds: func() error { return nil },
	}
	stages := UpdatePublicationStages{Attempted: true, FullWrite: true}
	d.open(t, root).afterFailure(managedTestChange(), &stages, identity, &probe)
	if got := managedPublicationNames(t, dir); !slices.Equal(got, wantNames) {
		t.Fatalf("cleanup resumed after a refused effect: names = %v, want %v", got, wantNames)
	}
	managedTestFile(t, named, managedTestPrevious, prior)
	managedTestFile(t, pending, managedTestNext, identity)
	verifyEvidence()
}

func managedPublicationNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	managedTestOK(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func TestManagedPublicationOutcomes(t *testing.T) {
	for _, d := range managedTestDestinations {
		t.Run(d.label, func(t *testing.T) {
			for _, scenario := range []string{
				"absent-initial", "exact-result", "equal-satisfies", "equal-requires-write",
				"invalid-even-when-result-matches", "pre-rename-original-error", "post-rename-original-error",
				"post-sync-reply-error", "cleanup-original-error", "greater-progress", "conflict",
				"unreadable-initial", "unreadable-after-rename", "invalid-current", "same-bytes-substitution",
				"root-substitution", "directory-substitution",
			} {
				t.Run(scenario, func(t *testing.T) {
					testManagedOutcome(t, d, scenario)
				})
			}
		})
	}
}

func testManagedOutcome(t *testing.T, d managedTestDestination, scenario string) {
	t.Helper()
	root, verifyEvidence := managedTestFixture(t, d)
	target := d.open(t, root)
	dir := filepath.Join(root, d.dir)
	named, pending := filepath.Join(dir, d.name), filepath.Join(dir, d.pending)
	prior := managedTestStat(t, named)
	change := managedTestChange()
	original := errors.New("original modeled completion error")
	var probe managedPublicationProbe
	want, wantErr := managedPublished, error(nil)
	wantBody, wantIdentity := managedTestNext, os.FileInfo(nil)
	var expectedPending, currentDirectory string
	var unreadable, prohibitWrite bool

	switch scenario {
	case "absent-initial":
		managedTestOK(t, os.Remove(named))
		change.previous = nil
	case "exact-result":
		managedTestWrite(t, named, managedTestNext)
		managedTestWrite(t, pending, managedTestAbandoned)
		expectedPending, prohibitWrite = managedTestAbandoned, true
		wantIdentity = prior
	case "equal-satisfies":
		change.next, change.allowSatisfied = change.previous, true
		want, wantBody, wantIdentity, prohibitWrite = managedSatisfied, managedTestPrevious, prior, true
	case "equal-requires-write":
		change.next = change.previous
		wantBody = managedTestPrevious
	case "invalid-even-when-result-matches":
		managedTestWrite(t, named, managedTestNext)
		change.previous = make([]byte, maxStateBytes+1)
		want, wantErr, wantIdentity, prohibitWrite = managedInconclusive, ReasonStateInvalid, prior, true
	case "pre-rename-original-error", "post-rename-original-error", "post-sync-reply-error":
		point := managedBeforeRename
		want, wantErr, wantBody, wantIdentity = managedUnchanged, original, managedTestPrevious, prior
		if scenario != "pre-rename-original-error" {
			point = managedRenamed
			if scenario == "post-sync-reply-error" {
				point = managedDirectorySynced
			}
			want, wantBody, wantIdentity = managedPublishedWithError, managedTestNext, nil
		}
		probe.at = func(at managedPublicationPoint) error {
			if at == point {
				return original
			}
			return nil
		}
	case "cleanup-original-error":
		want, wantErr, wantBody, wantIdentity = managedUnchanged, original, managedTestPrevious, prior
		expectedPending = managedTestConflict
		probe.at = func(at managedPublicationPoint) error {
			if at == managedSourceSynced {
				managedTestOK(t, os.Rename(pending, pending+".other"))
				managedTestWrite(t, pending, expectedPending)
				return original
			}
			return nil
		}
	case "greater-progress", "conflict", "unreadable-after-rename", "invalid-current", "same-bytes-substitution":
		point := managedBeforeRename
		want, wantErr, wantBody = managedConflicting, ReasonStateIO, managedTestConflict
		expectedPending = managedTestNext
		switch scenario {
		case "greater-progress":
			want, wantBody = managedProgressed, managedTestProgress
		case "unreadable-after-rename":
			point = managedRenamed
			want, wantErr, expectedPending, unreadable = managedInconclusive, original, "", true
		case "invalid-current":
			want, wantBody = managedInconclusive, "malformed"
		case "same-bytes-substitution":
			want, wantBody, expectedPending = managedUnchanged, managedTestPrevious, ""
		}
		probe.at = func(at managedPublicationPoint) error {
			if at != point {
				return nil
			}
			managedTestOK(t, os.Rename(named, named+".other"))
			if unreadable {
				managedTestOK(t, os.Mkdir(named, 0700))
				return original
			}
			managedTestWrite(t, named, wantBody)
			return nil
		}
	case "unreadable-initial":
		managedTestOK(t, os.Rename(named, named+".other"))
		managedTestOK(t, os.Mkdir(named, 0700))
		change.previous = nil
		want, wantErr, unreadable, prohibitWrite = managedInconclusive, ReasonStateIO, true, true
	case "root-substitution", "directory-substitution":
		currentDirectory = dir
		if scenario == "root-substitution" {
			currentDirectory = root
		}
		want, wantErr, wantBody, wantIdentity = managedInconclusive, ReasonStateIO, managedTestPrevious, prior
		expectedPending = managedTestNext
		probe.at = func(at managedPublicationPoint) error {
			if at == managedBeforeRename {
				saved := filepath.Join(filepath.Dir(currentDirectory), "original")
				managedTestOK(t, os.Rename(currentDirectory, saved))
				managedTestOK(t, os.Mkdir(currentDirectory, 0700))
				t.Cleanup(func() {
					if _, err := os.Lstat(saved); err == nil {
						_ = os.RemoveAll(currentDirectory)
						_ = os.Rename(saved, currentDirectory)
					}
				})
			}
			return nil
		}
	}
	if prohibitWrite {
		probe.at = func(managedPublicationPoint) error {
			t.Fatal("publication reached its temporary path")
			return nil
		}
	}
	managedTestPublish(t, target, change, probe, want, wantErr)
	if currentDirectory != "" {
		entries, err := os.ReadDir(currentDirectory)
		if err != nil || len(entries) != 0 {
			t.Fatal("substituted directory was touched")
		}
		managedTestOK(t, os.Remove(currentDirectory))
		managedTestOK(t, os.Rename(filepath.Join(filepath.Dir(currentDirectory), "original"), currentDirectory))
	}
	if unreadable {
		if !managedTestStat(t, named).IsDir() {
			t.Fatal("unreadable record was replaced")
		}
		saved := managedTestPrevious
		if scenario == "unreadable-after-rename" {
			saved = managedTestNext
		}
		managedTestFile(t, named+".other", saved, nil)
	} else {
		info := managedTestFile(t, named, wantBody, wantIdentity)
		if (scenario == "equal-requires-write" || scenario == "same-bytes-substitution") && os.SameFile(info, prior) {
			t.Fatal("current record retained the old inode")
		}
	}
	if expectedPending == "" {
		managedTestMissing(t, pending)
	} else {
		managedTestFile(t, pending, expectedPending, nil)
	}
	if scenario == "cleanup-original-error" {
		managedTestFile(t, pending+".other", managedTestNext, nil)
	}
	verifyEvidence()
}

func TestManagedPublicationCapacity(t *testing.T) {
	t.Run("exact-journal-sibling", func(t *testing.T) {
		root, g, _ := payloadFixture(t)
		payload := filepath.Join(root, "payload")
		handle, err := os.OpenRoot(root)
		managedTestOK(t, err)
		t.Cleanup(func() { managedTestOK(t, handle.Close()) })
		bound := managedTestStat(t, payload)
		next := Generation{Name: "stable-2-0123456789abcdef", InventoryBytes: g.InventoryBytes}
		if next.Name == g.Name {
			t.Fatal("capacity fixture reused a generation name")
		}
		managedTestOK(t, generationCapacity(root, next, 2*g.InventoryBytes))
		if err := generationCapacity(root, next, 2*g.InventoryBytes-1); err != ReasonPayloadBudget {
			t.Fatal("ordinary generation bytes were not charged")
		}
		journal := filepath.Join(payload, "handoff.json")
		journalBytes, err := os.ReadFile(journal)
		managedTestOK(t, err)
		journalIdentity := managedTestStat(t, journal)
		lock := filepath.Join(payload, ".handoff.lock")
		managedTestStat(t, lock)
		const lockBody = "stable capacity lock\n"
		managedTestWrite(t, lock, lockBody)
		lockIdentity := managedTestFile(t, lock, lockBody, nil)
		pendingName := ".handoff.json.pending"
		path := filepath.Join(payload, pendingName)
		unrelated := []string{
			pendingName + "-extra", ".other" + pendingName, ".trust-state.json.pending",
			".receipt.json.pending", ".generation.json.pending", g.Name + "/" + pendingName,
		}
		for _, name := range unrelated {
			got, err := managedCapacityJournalRemnant(handle, bound, name)
			if got || err != nil {
				t.Fatal("non-journal name received capacity relief")
			}
		}
		if got, err := managedCapacityJournalRemnant(handle, bound, pendingName); got || err != ReasonStateIO {
			t.Fatal("missing listed journal sibling was accepted")
		}

		body := strings.Repeat("x", int(2*g.InventoryBytes+1))
		managedTestWrite(t, path, body)
		identity := managedTestStat(t, path)
		if got, err := managedCapacityJournalRemnant(handle, bound, pendingName); !got || err != nil {
			t.Fatal("private journal sibling did not receive zero count and zero bytes")
		}
		managedTestFile(t, path, body, identity)
		if got, err := managedCapacityJournalRemnant(handle, managedTestStat(t, root), pendingName); got || err != ReasonStateIO {
			t.Fatal("journal sibling was accepted with the wrong payload directory binding")
		}
		if err := generationCapacity(root, next, 2*g.InventoryBytes); err != ReasonGenerationInvalid {
			t.Fatal("the dormant classifier changed the current capacity scan")
		}
		managedTestOK(t, os.Link(path, path+".other"))
		if got, err := managedCapacityJournalRemnant(handle, bound, pendingName); got || err != ReasonStateIO {
			t.Fatal("valid journal explained a linked sibling")
		}
		if now := managedTestStat(t, path); !os.SameFile(identity, now) || now.Sys().(*syscall.Stat_t).Nlink != 2 {
			t.Fatal("capacity observation changed the unexplained sibling")
		}
		managedTestFile(t, journal, string(journalBytes), journalIdentity)
		managedTestFile(t, lock, lockBody, lockIdentity)
	})

	t.Run("sealed-generation-members", func(t *testing.T) {
		root, g, _ := payloadFixture(t)
		managedTestOK(t, RecheckGeneration(root, g))
		dir := filepath.Join(root, "payload", g.Name)
		pending := filepath.Join(dir, ".generation.json.pending")
		managedTestOK(t, os.Chmod(dir, 0700))
		managedTestWrite(t, pending, managedTestAbandoned)
		identity := managedTestStat(t, pending)
		managedTestOK(t, os.Chmod(dir, 0500))
		if err := RecheckGeneration(root, g); err != ExtractUndeclared {
			t.Fatal("sealed generation admitted a metadata sibling")
		}
		managedTestFile(t, pending, managedTestAbandoned, identity)
	})

	t.Run("old-partial-is-not-staging", func(t *testing.T) {
		f := payloadInput(t)
		g := Generation{Name: "stable-1-" + digestBytes(f.set.Document)[:16]}
		dir := filepath.Join(f.root, "payload", g.Name)
		managedTestOK(t, os.MkdirAll(dir, 0700))
		pending := filepath.Join(dir, ".generation.json.pending")
		managedTestWrite(t, pending, managedTestAbandoned)
		dirIdentity, pendingIdentity := managedTestStat(t, dir), managedTestStat(t, pending)
		if _, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root); err != ReasonGenerationExists {
			t.Fatal("normal staging did not refuse the old partial generation")
		}
		if err := fixtureExtractGeneration(t.Context(), t, f.root, g, nil); err != ReasonGenerationExists {
			t.Fatal("exclusive generation creation did not refuse the old partial generation")
		}
		managedTestFile(t, pending, managedTestAbandoned, pendingIdentity)
		managedTestMissing(t, filepath.Join(dir, "generation.json"))
		if !os.SameFile(dirIdentity, managedTestStat(t, dir)) {
			t.Fatal("old generation directory changed")
		}
	})

	t.Run("ordinary-generation-error-cleans-owned-tree", func(t *testing.T) {
		root := managedTestRoot(t)
		payload := filepath.Join(root, "payload")
		createTestInstallation(t, root)
		evidence := filepath.Join(payload, ".handoff.lock")
		managedTestWrite(t, evidence, "stable evidence\n")
		identity := managedTestStat(t, evidence)
		dir := filepath.Join(payload, managedTestGeneration)
		observed := false
		ctx := managedTestGenerationContext{Context: t.Context(), beforeMetadata: func() {
			if !managedTestStat(t, dir).IsDir() {
				t.Fatal("exclusive generation creation was not observed")
			}
			managedTestOK(t, os.Mkdir(filepath.Join(dir, "generation.json"), 0700))
			observed = true
		}}
		if err := fixtureExtractGeneration(ctx, t, root, Generation{Name: managedTestGeneration}, nil); err != ReasonStateIO || !observed {
			t.Fatal("ordinary generation write did not report the induced filesystem refusal")
		}
		managedTestMissing(t, dir)
		managedTestFile(t, evidence, "stable evidence\n", identity)
	})

	for _, visible := range []bool{false, true} {
		name := "uncertain-journal-reload-keeps-tree"
		if visible {
			name = "visible-staged-entry-keeps-tree"
		}
		t.Run(name, func(t *testing.T) {
			testManagedStageHandoffFailure(t, visible)
		})
	}
}

type managedTestGenerationContext struct {
	context.Context
	beforeMetadata func()
}

func (c managedTestGenerationContext) Err() error {
	c.beforeMetadata()
	return c.Context.Err()
}

func testManagedStageHandoffFailure(t *testing.T, visible bool) {
	t.Helper()
	f := payloadInput(t)
	g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
	managedTestOK(t, err)
	root := managedTestRoot(t)
	t.Cleanup(func() {
		managedTestOK(t, filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return os.Chmod(path, 0700)
			}
			return nil
		}))
	})
	payload := filepath.Join(root, "payload")
	createTestInstallation(t, root)
	journal := filepath.Join(payload, "handoff.json")
	want := error(ReasonStateInvalid)
	if visible {
		j := funnelJournal(map[string]string{g.Name: "staged"})
		managedTestOK(t, fixtureSaveHandoff(t, root, &j))
		want = ReasonHandoffTransition
	} else {
		managedTestWrite(t, journal, "{")
	}
	prior, err := os.ReadFile(journal)
	managedTestOK(t, err)
	identity := managedTestStat(t, journal)
	before, err := loadHandoff(root)
	if visible {
		if err != nil || before.Generations[g.Name].State != "staged" {
			t.Fatal("staged journal witness was unavailable")
		}
	} else if err != want {
		t.Fatal("journal fixture was not unreadable")
	}
	if err := fixtureExtractGeneration(t.Context(), t, root, g, f.archives); err != want {
		t.Fatalf("unexpected staging error: %v", err)
	}
	managedTestOK(t, RecheckGeneration(root, g))
	managedTestFile(t, journal, string(prior), identity)
	after, err := loadHandoff(root)
	if visible {
		if err != nil || after.Generations[g.Name].State != "staged" {
			t.Fatal("staged journal witness changed")
		}
	} else if err != want {
		t.Fatal("uncertain journal witness changed")
	}
}

func fixtureExtractGeneration(ctx context.Context, t *testing.T, root string, g Generation, archives map[string]string) error {
	t.Helper()
	return withWriterSession(t.Context(), root, func(s *writerSession) error { return extractGeneration(ctx, s, g, archives) })
}
