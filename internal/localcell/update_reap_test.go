//go:build linux

package localcell

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

func TestUpdatePublicationTemporariesInRemovalInventory(t *testing.T) {
	for _, row := range []struct {
		name string
		root bool
	}{
		{"manifest_temporary", true},
		{"reference_temporary", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			c := s.cell
			dir := c.cfg.Root
			if !row.root {
				dir = c.path("journal", "updates")
				updateHoldCheck(t, os.Mkdir(dir, 0o700))
			}
			raw := []byte("{")
			path := filepath.Join(dir, ".pending-1")
			updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
			before := updateHoldTree(t, c)
			removal, err := trust.OpenRemoval(c.cfg.Root)
			updateHoldCheck(t, err)
			t.Cleanup(func() { updateHoldCheck(t, removal.Close()) })
			if err := removal.Check(); err != nil {
				t.Fatal("removal inventory refused a private publication temporary")
			}
			updateHoldUnchanged(t, c, before)
		})
	}
}

func TestUpdateTxnSwitchRenameError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("installation records require a non-root user")
	}
	t.Setenv("WITSELF_HOME", t.TempDir())
	const installation = "lc_abcdefghijklmnop"
	cell, err := New(Config{Root: filepath.Join(testPrivateRoot(t), "cell")})
	updateHoldCheck(t, err)
	root := cell.cfg.Root
	updateHoldCheck(t, trust.CreateInstallation(t.Context(), root, installation))
	clock := trust.Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
	source, target := stageUpdateSwitchGenerations(t, root, clock)
	updateHoldCheck(t, os.Mkdir(cell.path("run"), 0700))
	updateHoldCheck(t, os.WriteFile(cell.path(updateHoldOwnerFile), nil, 0600))
	updateHoldCheck(t, os.WriteFile(cell.path(updateHoldRunFile), nil, 0600))
	hold, err := cell.HoldUpdate(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, hold.Close()) })
	marker, err := trust.HoldInstallation(t.Context(), root)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, marker.Close()) })

	updateHoldCheck(t, trust.WithUpdateSession(t.Context(), marker, hold, installation, func(session trust.UpdateSession, _ trust.TrustState) error {
		before, err := session.Observe()
		updateHoldCheck(t, err)
		predecessor := trust.HandoffPredecessor{Generation: source, Revision: before.Journal.Generations[source].Revision}
		binding := update.Digest([]byte("switch binding"))
		accept := func() error { return nil }
		intent := session.PublishActivationIntent(before, predecessor, target, binding, update.NewSwitchProof(binding, update.SwitchIntent, accept, accept))
		if intent.Outcome != trust.UpdateSwitchReplaced {
			t.Fatal("fixture did not publish the activating journal")
		}
		path := cell.path("payload", "handoff.json")
		old, err := os.ReadFile(path)
		updateHoldCheck(t, err)
		failed := session.PublishActivationCommit(intent.After, predecessor, target, binding, update.NewSwitchProof(binding, update.SwitchCommit, accept, func() error {
			// The old journal stays named while the rename loses its source.
			updateHoldCheck(t, os.Remove(cell.path("payload", ".handoff.json.pending")))
			return nil
		}))
		evidence := failed.Publication
		if failed.Outcome != trust.UpdateSwitchUnproved || evidence.FirstError == nil || !evidence.Holds ||
			!evidence.Stages.RenameTried || evidence.Stages.Renamed || !evidence.Stages.Reopened || evidence.Stages.Check != trust.UpdatePublicationOld {
			t.Fatal("fixture did not produce an uncertain rename with a successful read of the old journal")
		}
		after, err := os.ReadFile(path)
		updateHoldCheck(t, err)
		if !bytes.Equal(old, after) {
			t.Fatal("failed rename changed the old journal bytes")
		}
		cut, _, _ := updateTxnPublicationFixture(updateTxnPublishCommitEvidence)
		origin, observed := updateTxnTrustPublicationObservation(cut, evidence.UpdatePublicationEvidence, evidence.UpdatePublicationEvidence)
		updateTxnWantPublication(t, updateTxnClassifyPublication(cut, origin, observed, updateTxnReplaceFailed), updateTxnInconclusive, updateTxnReplaceFailed)
		return nil
	}))
}

func stageUpdateSwitchGenerations(t *testing.T, root string, clock trust.Clock) (source, target string) {
	t.Helper()
	return stageSignedUpdateSwitch(t, root, clock, newSignedUpdateSwitchFixture(t), true)
}

type signedUpdateSwitchFixture struct {
	roots                      []trust.PublicKey
	delegation, source, target trust.VerifiedSet
	archives                   map[string]string
}

func newSignedUpdateSwitchFixture(t *testing.T) signedUpdateSwitchFixture {
	t.Helper()
	signer := func() (*rsa.PrivateKey, trust.PublicKey) {
		key, err := rsa.GenerateKey(rand.Reader, 3072)
		updateHoldCheck(t, err)
		public, err := trust.PublicKeyFromRSA(&key.PublicKey)
		updateHoldCheck(t, err)
		return key, public
	}
	authority, public := signer()
	release, delegated := signer()
	sign := func(key *rsa.PrivateKey, value any, kind string) trust.VerifiedSet {
		data, err := json.Marshal(value)
		updateHoldCheck(t, err)
		envelope, err := trust.SignDocument(data, kind, key)
		updateHoldCheck(t, err)
		return trust.VerifiedSet{Document: data, Envelope: envelope}
	}
	delegation := sign(authority, trust.Delegation{
		FormatVersion: 1, Kind: "delegation", Critical: []string{}, RootSequence: 1, DelegationSequence: 1,
		IssuedAt: "2026-01-01T00:00:00Z", ExpiresAt: "2030-01-01T00:00:00Z",
		Keys: []trust.PublicKey{delegated}, RevokedKeyIDs: []string{},
	}, "delegation")
	template, err := os.ReadFile(filepath.Join("trust", "testdata", "vectors", "positive-built-dist.json"))
	updateHoldCheck(t, err)
	set, err := trust.ParseComponentSet(template)
	updateHoldCheck(t, err)
	archives := make(map[string]string)
	dir := t.TempDir()
	for _, component := range set.Platforms[0].Components {
		path := filepath.Join(dir, component.Archive.Name)
		writeUpdateSwitchArchive(t, path, component.Inventory[0].Path)
		archives[component.Role] = path
	}
	source := sign(release, set, "component_set")
	set.ReleaseSequence++
	set.ReleaseTag = "v1.2.4"
	return signedUpdateSwitchFixture{
		roots: []trust.PublicKey{public}, delegation: delegation, source: source,
		target: sign(release, set, "component_set"), archives: archives,
	}
}

func stageSignedUpdateSwitch(t *testing.T, root string, clock trust.Clock, input signedUpdateSwitchFixture, includeTarget bool) (source, target string) {
	t.Helper()
	ctx := t.Context()
	state := trust.NewMemoryState()
	verifier := trust.NewVerifier(trust.Options{Roots: input.roots, State: state, Clock: clock, OS: "linux", Arch: "amd64"})
	if out := verifier.VerifyDelegation(input.delegation.Document, input.delegation.Envelope); !out.Accepted {
		t.Fatalf("fixture delegation refused: %s", out.Reason)
	}
	stage := func(set trust.VerifiedSet) string {
		parsed, err := trust.ParseComponentSet(set.Document)
		updateHoldCheck(t, err)
		components := parsed.Platforms[0].Components
		if out := verifier.AcceptSet(set.Document, set.Envelope, components); !out.Accepted {
			t.Fatalf("fixture set refused: %s", out.Reason)
		}
		g, err := trust.StageGeneration(ctx, verifier, state, set, components, input.archives, root)
		updateHoldCheck(t, err)
		t.Cleanup(func() {
			updateHoldCheck(t, filepath.WalkDir(filepath.Join(root, "payload", g.Name), func(path string, entry fs.DirEntry, err error) error {
				if err == nil && entry.IsDir() {
					return os.Chmod(path, 0700)
				}
				return err
			}))
		})
		return g.Name
	}
	source = stage(input.source)
	_, _, err := trust.Activate(ctx, root, source, clock)
	updateHoldCheck(t, err)
	if includeTarget {
		target = stage(input.target)
	}
	return source, target
}

func writeSignedUpdateTarget(t *testing.T, input signedUpdateSwitchFixture) string {
	t.Helper()
	dir := t.TempDir()
	writePair := func(name string, set trust.VerifiedSet) {
		updateHoldCheck(t, os.WriteFile(filepath.Join(dir, name), set.Document, 0o600))
		updateHoldCheck(t, os.WriteFile(filepath.Join(dir, name+".sig.json"), set.Envelope, 0o600))
	}
	writePair("component-set.json", input.target)
	writePair("delegation.json", input.delegation)
	for _, archive := range input.archives {
		data, err := os.ReadFile(archive)
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.WriteFile(filepath.Join(dir, filepath.Base(archive)), data, 0o600))
	}
	return dir
}

// Recreate the small deterministic archives declared by the component-set vector.
func writeUpdateSwitchArchive(t *testing.T, path, member string) {
	t.Helper()
	archive, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	updateHoldCheck(t, err)
	compressed, err := gzip.NewWriterLevel(archive, gzip.NoCompression)
	updateHoldCheck(t, err)
	compressed.ModTime = time.Unix(0, 0).UTC()
	writer := tar.NewWriter(compressed)
	const content = "data"
	updateHoldCheck(t, writer.WriteHeader(&tar.Header{Name: member, Mode: 0755, Size: int64(len(content)), Typeflag: tar.TypeReg, Format: tar.FormatUSTAR, ModTime: time.Unix(0, 0).UTC()}))
	_, err = writer.Write([]byte(content))
	updateHoldCheck(t, err)
	updateHoldCheck(t, errors.Join(writer.Close(), compressed.Close(), archive.Close()))
}

func updateReapAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("expected the reaped name to be absent")
	}
}

func updateReapFileUnchanged(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	if !bytes.Equal(got, want) {
		t.Fatal("reap changed retained file content")
	}
}

func updateReapPublishedFixture(t *testing.T, s *updateStore) (updatePreparation, string, []byte) {
	t.Helper()
	p := updateStorePreparationFixture(t, s)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), p))
	dir := s.cell.path("journal", "updates", p.OperationID)
	raw, err := os.ReadFile(filepath.Join(dir, "preparation.json"))
	updateHoldCheck(t, err)
	return p.updatePreparation, dir, raw
}

func updateReapResume(t *testing.T, s updateStore) updateStore {
	t.Helper()
	updateHoldCheck(t, s.hold.Close())
	return openUpdateStoreFixture(t, s.cell)
}

func seedUpdateReapIdleJournal(t *testing.T, s updateStore) {
	t.Helper()
	repairSeed(t, s.cell, journalUpdateTestLine("stop", "operation", "started", "")+
		journalUpdateTestLine("stop", "operation", "done", ""))
}

func TestUpdateReapWriterCuts(t *testing.T) {
	for index, name := range updatePreparationNames {
		for cut, step := range []string{"no_record", "temp_create", "partial_write", "full_write", "temp_sync", "temp_close", "rename", "directory_sync", "zero_filled_write"} {
			if step == "zero_filled_write" {
				if index == 0 {
					continue // No prior record identifies the pending journal image.
				}
				cut = 2
			}
			t.Run(name+"/"+step, func(t *testing.T) {
				s := newUpdateStoreFixture(t)
				seedUpdateReapIdleJournal(t, s)
				p := updateStorePreparationFixture(t, &s)
				records, err := s.updatePreparationRecords(p.updatePreparation, p.plan, p.journal)
				updateHoldCheck(t, err)
				dir := s.cell.path("journal", "updates", p.OperationID)
				updateHoldCheck(t, os.Mkdir(dir, 0o700))
				for i, raw := range records[:index] {
					updateHoldCheck(t, os.WriteFile(filepath.Join(dir, updatePreparationNames[i]), raw, 0o600))
				}
				// Death leaves the same file bytes as these successive cut images.
				if cut >= 1 {
					pending, err := createPrivateTemp(dir)
					updateHoldCheck(t, err)
					if cut >= 2 {
						raw := records[index]
						if step == "zero_filled_write" {
							padded := make([]byte, len(raw))
							copy(padded, raw[:len(raw)/2])
							raw = padded
						} else if cut == 2 {
							raw = raw[:len(raw)/2]
						}
						_, err := pending.Write(raw)
						updateHoldCheck(t, err)
					}
					if cut >= 4 {
						updateHoldCheck(t, pending.Sync())
					}
					updateHoldCheck(t, pending.Close())
					if cut >= 6 {
						updateHoldCheck(t, publishPrivateFile(pending.Name(), filepath.Join(dir, name)))
					}
					if cut >= 7 {
						updateHoldCheck(t, syncDirectory(dir))
					}
				}
				fresh := updateReapResume(t, s)
				updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
				updateReapAbsent(t, dir)
				fresh = updateReapResume(t, fresh)
				updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
				assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
				next, err := fresh.spendUpdateGeneration(t.Context(), p.Initial.Counter)
				updateHoldCheck(t, err)
				if next != p.Initial.Counter+1 {
					t.Fatal("reap reused the abandoned preparation's spent counter")
				}
			})
		}
	}
}

func TestUpdateReapCounterWriterCuts(t *testing.T) {
	pendingCuts := []string{"temp_create", "full_write", "temp_sync", "temp_close"}
	publishedCuts := []string{"rename", "directory_sync", "readback"}
	for _, image := range []string{"first", "later"} {
		var cuts []string
		if image == "first" {
			cuts = []string{"updates_mkdir", "journal_sync"}
		}
		cuts = append(append(cuts, pendingCuts...), publishedCuts...)
		for _, cut := range cuts {
			t.Run(image+"/"+cut, func(t *testing.T) {
				s := newUpdateStoreFixture(t)
				seedUpdateReapIdleJournal(t, s)
				wantRetained := 0
				if image == "later" {
					spent, err := s.spendUpdateGeneration(t.Context(), 0)
					updateHoldCheck(t, err)
					if spent != 2 {
						t.Fatal("fixture did not spend the first generation")
					}
					wantRetained = 2
				}
				updateHoldCheck(t, s.hold.Close())
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestUpdateReapCounterCutHelper$", "--", "update-reap-counter-cut", image, cut, s.cell.cfg.Root)
				cmd.Env = []string{"GORACE=atexit_sleep_ms=0", "TMPDIR=" + t.TempDir()}
				out, err := cmd.CombinedOutput()
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 73 {
					t.Fatalf("counter writer did not stop at the selected cut: %v\n%s", err, out)
				}

				dir := s.cell.path("journal", "updates")
				entries, err := os.ReadDir(dir)
				updateHoldCheck(t, err)
				var pending string
				for _, entry := range entries {
					if entry.Name() == "high-water.json" {
						continue
					}
					if pending != "" || !privateTempName(entry.Name()) {
						t.Fatal("counter writer left an unexpected private artifact")
					}
					pending = filepath.Join(dir, entry.Name())
				}
				if (pending != "") != slices.Contains(pendingCuts, cut) {
					t.Fatal("counter writer left the wrong pending image for the cut")
				}
				if slices.Contains(publishedCuts, cut) {
					wantRetained++
				}

				fresh := openUpdateStoreFixture(t, s.cell)
				updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
				if pending != "" {
					updateReapAbsent(t, pending)
				}
				if wantRetained == 0 {
					updateReapAbsent(t, filepath.Join(dir, "high-water.json"))
				} else {
					assertUpdateStoreGeneration(t, fresh, wantRetained)
				}
				fresh = updateReapResume(t, fresh)
				next, err := fresh.spendUpdateGeneration(t.Context(), wantRetained)
				updateHoldCheck(t, err)
				if next != max(2, wantRetained+1) {
					t.Fatal("counter reap reused a spent value or skipped an unspent value")
				}
				assertUpdateStoreGeneration(t, fresh, next)
			})
		}
	}
}

func TestUpdateReapCounterCutHelper(t *testing.T) {
	args := os.Args
	if len(args) < 6 || args[len(args)-5] != "--" || args[len(args)-4] != "update-reap-counter-cut" {
		return
	}
	image, cut, root := args[len(args)-3], args[len(args)-2], args[len(args)-1]
	t.Setenv("WITSELF_HOME", t.TempDir())
	cell, err := New(Config{Root: root})
	updateHoldCheck(t, err)
	s := openUpdateStoreFixture(t, cell)
	old := syncFile
	t.Cleanup(func() { syncFile = old })
	synced := false
	syncFile = func(f *os.File) error {
		err := old(f)
		synced = err == nil
		if synced && cut == "temp_sync" {
			os.Exit(73)
		}
		return err
	}
	next := 1
	if image == "later" {
		next = 3
	}
	empty, published := 0, 0
	guard := func(context.Context, string) error {
		entries, err := os.ReadDir(cell.path("journal", "updates"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		updateHoldCheck(t, err)
		if len(entries) == 0 {
			empty++
			if cut == "updates_mkdir" && empty == 1 || cut == "journal_sync" && empty == 2 {
				os.Exit(73)
			}
			return nil
		}
		for _, entry := range entries {
			if !privateTempName(entry.Name()) {
				continue
			}
			info, err := entry.Info()
			updateHoldCheck(t, err)
			if cut == "temp_create" && info.Size() == 0 ||
				cut == "full_write" && info.Size() > 0 && !synced ||
				cut == "temp_close" && synced {
				os.Exit(73)
			}
			return nil
		}
		raw, err := os.ReadFile(cell.path("journal", "updates", "high-water.json"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		updateHoldCheck(t, err)
		var retained updateCounter
		updateHoldCheck(t, json.Unmarshal(raw, &retained))
		if retained.Value == next {
			// The first guard precedes the directory sync, the next is the
			// cleanup guard and the last follows independent readback.
			published++
			if cut == "rename" && published == 1 || cut == "directory_sync" && published == 2 || cut == "readback" && published == 3 {
				os.Exit(73)
			}
		}
		return nil
	}
	s, err = s.underUpdateColdSource(updateColdSource{cell: cell, hold: s.hold, installationID: s.scope.InstallationID, hostSession: updateColdTestHost(guard)})
	updateHoldCheck(t, err)
	_, err = s.spendUpdateGeneration(t.Context(), 0)
	updateHoldCheck(t, err)
	t.Fatal("counter writer passed the selected cut")
}

func TestUpdateReapCounterPendingRefusesAmbiguity(t *testing.T) {
	for _, name := range []string{
		"second_pending", "foreign_name", "noncanonical_name", "out_of_range_name",
		"public_file", "symlink", "hard_link", "directory",
		"no_counter_extra", "no_counter_closed_update", "no_counter_standalone_intent",
		"open_update", "torn_journal", "competing_operation",
	} {
		t.Run(name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			seedUpdateReapIdleJournal(t, s)
			dir := s.cell.path("journal", "updates")
			withoutCounter := strings.HasPrefix(name, "no_counter_")
			if withoutCounter {
				updateHoldCheck(t, os.Mkdir(dir, 0o700))
			} else {
				seedUpdateStoreCounter(t, s, updateCounter{s.scope, 2})
			}
			path := filepath.Join(dir, ".pending-1234")
			switch name {
			case "foreign_name":
				path = filepath.Join(dir, ".pending-other")
			case "noncanonical_name":
				path = filepath.Join(dir, ".pending-01234")
			case "out_of_range_name":
				path = filepath.Join(dir, ".pending-4294967296")
			case "symlink":
				target := s.cell.path("journal", "source")
				updateHoldCheck(t, os.WriteFile(target, nil, 0o600))
				updateHoldCheck(t, os.Symlink(target, path))
			case "directory":
				updateHoldCheck(t, os.Mkdir(path, 0o700))
			}
			if name != "symlink" && name != "directory" {
				updateHoldCheck(t, os.WriteFile(path, []byte("{"), 0o600))
			}
			switch name {
			case "second_pending":
				updateHoldCheck(t, os.WriteFile(filepath.Join(dir, ".pending-4321"), nil, 0o600))
			case "public_file":
				updateHoldCheck(t, os.Chmod(path, 0o644))
			case "hard_link":
				updateHoldCheck(t, os.Link(path, s.cell.path("journal", "link")))
			case "no_counter_extra":
				updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "current.json"), nil, 0o600))
			case "no_counter_closed_update":
				repairSeed(t, s.cell, journalUpdateTestClosed())
			case "no_counter_standalone_intent":
				updateHoldCheck(t, os.WriteFile(s.cell.path("journal", "update-earlier.intent.json"), nil, 0o600))
			case "open_update":
				repairSeed(t, s.cell, journalUpdateTestOpen(journalUpdateTestID))
			case "torn_journal":
				repairSeed(t, s.cell, `{"operation":"update"`)
			case "competing_operation":
				repairSeed(t, s.cell, journalUpdateTestLine("stop", "operation", "started", ""))
			}
			fresh := updateReapResume(t, s)
			preserveUpdateReapHooks(t)
			removeUpdateReap = func(string) error {
				t.Fatal("ambiguous counter residue reached removal")
				return nil
			}
			if err := fresh.reapUpdatePreparations(t.Context()); err == nil {
				t.Fatal("reap accepted ambiguous counter residue")
			}
			if _, err := os.Lstat(path); err != nil {
				t.Fatal("reap removed ambiguous counter residue")
			}
			if withoutCounter {
				if _, err := fresh.spendUpdateGeneration(t.Context(), 0); err != errUpdateHistoryMissing {
					t.Fatal("counter initialization accepted ambiguous residue")
				}
				updateReapAbsent(t, filepath.Join(dir, "high-water.json"))
			} else {
				assertUpdateStoreGeneration(t, fresh, 2)
			}
		})
	}
}

type updateReapForeignFileInfo struct {
	os.FileInfo
	stat syscall.Stat_t
}

func (info updateReapForeignFileInfo) Sys() any { return &info.stat }

func TestUpdateReapCounterPendingRejectsForeignUID(t *testing.T) {
	pending, err := createPrivateTemp(t.TempDir())
	updateHoldCheck(t, err)
	info, err := pending.Stat()
	updateHoldCheck(t, err)
	updateHoldCheck(t, pending.Close())
	if !privateUpdateLockFile(info) {
		t.Fatal("private pending file was not admitted for its owner")
	}
	stat := *info.Sys().(*syscall.Stat_t)
	stat.Uid ^= 1
	if privateUpdateLockFile(updateReapForeignFileInfo{info, stat}) {
		t.Fatal("counter pending file with a foreign UID was admitted")
	}
}

func TestUpdateReapCounterPendingRechecksBeforeRemoval(t *testing.T) {
	for _, name := range []string{"file_exchange", "lost_hold", "lost_hold_at_remove", "lost_hold_after_remove"} {
		t.Run(name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			seedUpdateReapIdleJournal(t, s)
			seedUpdateStoreCounter(t, s, updateCounter{s.scope, 2})
			path := s.cell.path("journal", "updates", ".pending-1234")
			raw := []byte("{")
			updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
			fresh := updateReapResume(t, s)
			restore := preserveUpdateReapHooks(t)
			old := s.cell.path("journal", "saved-pending")
			lock := s.cell.path(updateHoldOwnerFile)
			savedLock := s.cell.path("journal", "saved-lock")
			beforeUpdateReapRemove = func(string) {
				switch name {
				case "file_exchange":
					updateHoldCheck(t, os.Rename(path, old))
					updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
				case "lost_hold":
					updateHoldCheck(t, os.Rename(lock, savedLock))
				case "lost_hold_at_remove":
					checks := 0
					fresh.cell.observeRootWalk = func(before bool) {
						if before {
							checks++
							if checks == 3 {
								updateHoldCheck(t, os.Rename(lock, savedLock))
							}
						}
					}
				}
			}
			removeUpdateReap = func(path string) error {
				if name != "lost_hold_after_remove" {
					t.Fatal("changed counter residue or lost hold reached removal")
				}
				updateHoldCheck(t, os.Remove(path))
				updateHoldCheck(t, os.Rename(lock, savedLock))
				return nil
			}
			syncUpdateReap = func(string) error {
				t.Fatal("lost hold reached a counter removal sync")
				return nil
			}
			if err := fresh.reapUpdatePreparations(t.Context()); err == nil {
				t.Fatal("reap accepted changed counter residue or a lost hold")
			}
			restore()
			fresh.cell.observeRootWalk = nil
			if name == "file_exchange" {
				updateReapFileUnchanged(t, old, raw)
				updateReapFileUnchanged(t, path, raw)
			} else {
				updateHoldCheck(t, os.Rename(savedLock, lock))
			}
			fresh = updateReapResume(t, fresh)
			updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
			updateReapAbsent(t, path)
			assertUpdateStoreGeneration(t, fresh, 2)
		})
	}
}

func TestUpdateReapCounterPendingSettlesAbsence(t *testing.T) {
	for _, step := range []string{"removal_cut", "sync_cut", "reappearance", "different_pending"} {
		t.Run(step, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			seedUpdateReapIdleJournal(t, s)
			dir := s.cell.path("journal", "updates")
			path := filepath.Join(dir, ".pending-1234")
			wantNext := 2
			if step == "reappearance" {
				updateReapPublishedFixture(t, &s)
				wantNext = 3
			} else {
				updateHoldCheck(t, os.Mkdir(dir, 0o700))
			}
			updateHoldCheck(t, os.WriteFile(path, []byte("{"), 0o600))
			fresh := updateReapResume(t, s)
			restore := preserveUpdateReapHooks(t)
			cut := errors.New("interrupted counter reap")
			removed, synced := false, false
			removeUpdateReap = func(got string) error {
				if got != path {
					t.Fatal("reap began another removal before proving counter residue was absent")
				}
				updateHoldCheck(t, os.Remove(got))
				removed = true
				if step == "removal_cut" {
					return cut
				}
				return nil
			}
			syncUpdateReap = func(path string) error {
				if path != dir || !removed {
					t.Fatal("counter reap synced the wrong parent or synced before removal")
				}
				updateHoldCheck(t, syncDirectory(path))
				synced = true
				if step == "sync_cut" {
					return cut
				}
				if step == "different_pending" {
					return os.WriteFile(filepath.Join(dir, ".pending-4321"), nil, 0o600)
				}
				return os.WriteFile(filepath.Join(dir, ".pending-1234"), nil, 0o600)
			}
			if err := fresh.reapUpdatePreparations(t.Context()); err == nil || !removed || synced != (step != "removal_cut") {
				t.Fatal("counter reap did not stop at the interrupted absence")
			}
			restore()
			fresh = updateReapResume(t, fresh)
			resynced := false
			syncUpdateReap = func(path string) error {
				resynced = path == dir
				return syncDirectory(path)
			}
			updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
			if !resynced {
				t.Fatal("fresh holder did not sync the surviving counter directory")
			}
			updateReapAbsent(t, path)
			updateReapAbsent(t, filepath.Join(dir, ".pending-4321"))
			want, err := fresh.spendUpdateGeneration(t.Context(), 0)
			updateHoldCheck(t, err)
			if want != wantNext {
				t.Fatal("interrupted counter reap changed the next counter")
			}
		})
	}
}

func TestUpdateReapPreservesClosedHistory(t *testing.T) {
	s := newUpdateStoreFixture(t)
	closed, keep, contents := updateReapPublishedFixture(t, &s)
	later, laterDir, _ := updateReapPublishedFixture(t, &s)
	_, remove, _ := updateReapPublishedFixture(t, &s)
	end := journalUpdateTestStep("operation", "done")
	journal := journalUpdateTestOpen(closed.OperationID) + end +
		journalUpdateTestOpen(later.OperationID) + end +
		journalUpdateTestLine("stop", "operation", "started", "") +
		journalUpdateTestLine("stop", "operation", "done", "")
	repairSeed(t, s.cell, journal)
	pending := s.cell.path("journal", "updates", ".pending-1234")
	updateHoldCheck(t, os.WriteFile(pending, nil, 0o600))
	event := filepath.Join(laterDir, "events.jsonl")
	updateHoldCheck(t, os.WriteFile(event, []byte("retained"), 0o600))
	claims := filepath.Join(laterDir, "claims")
	updateHoldCheck(t, os.Mkdir(claims, 0o700))
	claim := filepath.Join(claims, "introduced.json")
	updateHoldCheck(t, os.WriteFile(claim, []byte("retained claim"), 0o600))
	tickets := s.cell.path("journal", "updates", "tickets")
	updateHoldCheck(t, os.Mkdir(tickets, 0o700))
	ticket := filepath.Join(tickets, "retained-ticket")
	updateHoldCheck(t, os.WriteFile(ticket, []byte("retained ticket"), 0o600))
	root := s.cell.path("reap-sentinel")
	updateHoldCheck(t, os.Mkdir(root, 0o700))
	outside := filepath.Join(root, "retained")
	updateHoldCheck(t, os.WriteFile(outside, []byte("retained"), 0o600))

	fresh := updateReapResume(t, s)
	updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
	if _, err := os.Lstat(keep); err != nil {
		t.Fatal("reap removed the preparation of an earlier closed operation")
	}
	updateReapFileUnchanged(t, filepath.Join(keep, "preparation.json"), contents)
	updateReapFileUnchanged(t, event, []byte("retained"))
	updateReapFileUnchanged(t, claim, []byte("retained claim"))
	updateReapFileUnchanged(t, ticket, []byte("retained ticket"))
	updateReapFileUnchanged(t, s.cell.path(repairLog), []byte(journal))
	updateReapFileUnchanged(t, outside, []byte("retained"))
	updateReapAbsent(t, remove)
	updateReapAbsent(t, pending)
	assertUpdateStoreGeneration(t, fresh, closed.Initial.Counter+2)
}

func TestUpdateReapSeparatesHistoryFromObligations(t *testing.T) {
	s := newUpdateStoreFixture(t)
	seedUpdateStoreCounter(t, s, updateCounter{Scope: s.scope, Value: 301})
	var journal strings.Builder
	operations := make([]string, 300)
	root := s.cell.path("journal", "updates")
	for i := range operations {
		op := fmt.Sprintf("update_aaaaaaaaaaaaaa%c%c", 'a'+i/26, 'a'+i%26)
		operations[i] = op
		updateHoldCheck(t, os.Mkdir(filepath.Join(root, op), 0o700))
		journal.WriteString(journalUpdateTestOpen(op) + journalUpdateTestStep("operation", "done"))
	}
	repairSeed(t, s.cell, journal.String())
	claim := func(op string, maintenance int) {
		document := update.Digest([]byte("reaper history fixture"))
		record := update.StageClaim{
			Installation: s.scope.InstallationID, Operation: op, Maintenance: uint64(maintenance),
			Generation: "stable-2-" + document[:16], Document: document, Location: update.StageBuilder,
		}
		file := s.updateStageClaimPath(record)
		updateHoldCheck(t, os.Mkdir(filepath.Dir(file), 0o700))
		stageClaimTestWriteJSON(t, file, record)
	}
	claim(operations[299], 301)
	if view, err := s.readUpdateReapInventory(t.Context()); err != nil || len(view.folders) != len(operations) {
		t.Fatal("reaper counted finished operations as open obligations or lost part of history")
	}
	updateHoldCheck(t, s.reapUpdatePreparations(t.Context()))
	for i, op := range operations[:255] {
		claim(op, i+2)
	}
	if _, err := s.readUpdateReapInventory(t.Context()); err != nil {
		t.Fatal("reaper refused exactly 256 open claims")
	}
	pending := filepath.Join(root, operations[0], "claims", ".pending-1234")
	partial := []byte(`{"Installation":"`)
	updateHoldCheck(t, os.WriteFile(pending, partial, 0o600))
	if _, err := s.readUpdateReapInventory(t.Context()); err != nil {
		t.Fatal("reaper counted an attributable pending publication as an open claim")
	}
	if members, err := s.readUpdateStageClaims(t.Context()); err != nil || !members[pending].Temporary || members[pending].Invalid {
		t.Fatal("claim census did not preserve the attributable pending publication at capacity")
	}
	updateHoldCheck(t, s.reapUpdatePreparations(t.Context()))
	updateReapFileUnchanged(t, pending, partial)
	claim(operations[255], 257)
	if _, err := s.readUpdateReapInventory(t.Context()); !errors.Is(err, errUpdateStoreRecord) {
		t.Fatal("reaper accepted 257 open claims")
	}
}

func TestUpdateReapHistoryListingLimit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "history")
	updateHoldCheck(t, os.Mkdir(dir, 0o700))
	for i := range 65_536 {
		updateHoldCheck(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%04x", i)), nil, 0o600))
	}
	info, err := updateLockDirectory(dir)
	updateHoldCheck(t, err)
	names, err := readUpdateHistoryNames(t.Context(), dir, info)
	if err != nil || len(names) != 65_536 {
		t.Fatal("history reader refused or truncated a listing at its high bound")
	}
	updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "overflow"), nil, 0o600))
	if names, err := readUpdateHistoryNames(t.Context(), dir, info); !errors.Is(err, errUpdateStoreRecord) || names != nil {
		t.Fatal("history reader accepted or returned an incomplete listing above its high bound")
	}
}

func TestUpdateReapStopsOnUnsettledLog(t *testing.T) {
	s := newUpdateStoreFixture(t)
	p, dir, raw := updateReapPublishedFixture(t, &s)
	log := journalUpdateTestOpen("earlier-update") + journalUpdateTestStep("operation", "done")
	repairSeed(t, s.cell, log)
	fresh := updateReapResume(t, s)
	original := syncUpdateJournalDirectory
	t.Cleanup(func() { syncUpdateJournalDirectory = original })
	reached := false
	syncUpdateJournalDirectory = func(string) error {
		reached = true
		return errors.New("interrupted log settlement")
	}
	if err := fresh.reapUpdatePreparations(t.Context()); !reached || err == nil {
		t.Fatal("reap authorized removal without settling the complete journal")
	}
	updateReapFileUnchanged(t, filepath.Join(dir, "preparation.json"), raw)
	updateReapFileUnchanged(t, s.cell.path(repairLog), []byte(log))
	syncUpdateJournalDirectory = original
	fresh = updateReapResume(t, fresh)
	updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
	updateReapAbsent(t, dir)
	assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
}

func TestUpdateReapTicketsHold(t *testing.T) {
	for _, kind := range []string{"public_directory", "regular_file", "symlink", "exchanged_directory", "changed_during_inventory"} {
		t.Run(kind, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			seedUpdateReapIdleJournal(t, s)
			_, dir, raw := updateReapPublishedFixture(t, &s)
			tickets := s.cell.path("journal", "updates", "tickets")
			changed := false
			switch kind {
			case "public_directory":
				updateHoldCheck(t, os.Mkdir(tickets, 0o700))
				updateHoldCheck(t, os.Chmod(tickets, 0o755))
			case "regular_file":
				updateHoldCheck(t, os.WriteFile(tickets, nil, 0o600))
			case "symlink":
				updateHoldCheck(t, os.Symlink(t.TempDir(), tickets))
			case "exchanged_directory":
				updateHoldCheck(t, os.Mkdir(tickets, 0o700))
				saved := s.cell.path("journal", "saved-tickets")
				preserveUpdateReapHooks(t)
				beforeUpdateReapRemove = func(string) {
					if !changed {
						updateHoldCheck(t, os.Rename(tickets, saved))
						updateHoldCheck(t, os.Mkdir(tickets, 0o700))
						changed = true
					}
				}
			case "changed_during_inventory":
				updateHoldCheck(t, os.Mkdir(tickets, 0o700))
			}
			fresh := updateReapResume(t, s)
			if kind == "changed_during_inventory" {
				checks := 0
				fresh.cell.observeRootWalk = func(before bool) {
					if before {
						checks++
						if checks == 2 {
							updateHoldCheck(t, os.Chmod(tickets, 0o755))
							changed = true
						}
					}
				}
				_, err := fresh.readUpdateReapInventory(t.Context())
				fresh.cell.observeRootWalk = nil
				if !changed || err == nil {
					t.Fatal("inventory missed a tickets directory changed during revalidation")
				}
			}
			if err := fresh.reapUpdatePreparations(t.Context()); err == nil {
				t.Fatal("reap accepted unverified tickets directory")
			}
			updateReapFileUnchanged(t, filepath.Join(dir, updatePreparationName), raw)
			if _, err := os.Lstat(tickets); err != nil {
				t.Fatal("reap removed unverified tickets directory")
			}
		})
	}
}

func TestUpdateReapJournalRefusals(t *testing.T) {
	for _, row := range []struct {
		name    string
		journal func(string) string
	}{
		{"pending_update", journalUpdateTestOpen},
		{"pending_other_update", func(string) string { return journalUpdateTestOpen("other-update") }},
		{"competing_operation", func(string) string { return journalUpdateTestLine("stop", "operation", "started", "") }},
		{"torn_opener", func(id string) string { return strings.TrimSuffix(journalUpdateTestOpen(id), "\n") }},
		{"unreadable_history", func(string) string { return "{,}\n" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			p, dir, raw := updateReapPublishedFixture(t, &s)
			repairSeed(t, s.cell, row.journal(p.OperationID))
			fresh := updateReapResume(t, s)
			view, err := fresh.readUpdateReapInventory(t.Context())
			if row.name == "pending_update" {
				if err != nil || len(view.folders) != 1 || !view.folders[0].opened {
					t.Fatal("inventory did not recognize the pending operation's opener")
				}
			} else if err == nil {
				t.Fatal("inventory classified an unopened folder without an idle, complete journal")
			}
			if err := fresh.reapUpdatePreparations(t.Context()); err == nil {
				t.Fatal("reap authorized a counter advance without an idle, complete journal")
			}
			updateReapFileUnchanged(t, filepath.Join(dir, "preparation.json"), raw)
			assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
		})
	}
}

func TestUpdateReapUnknownRefusesAll(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*testing.T, updatePreparation, string)
	}{
		{"foreign_name", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Remove(filepath.Join(dir, "preparation.json")))
			updateHoldCheck(t, os.Rename(dir, dir+".foreign"))
		}},
		{"extra_event", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), nil, 0o600))
		}},
		{"extra_proof", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "proof.json"), nil, 0o600))
		}},
		{"extra_pending", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, ".pending-1"), nil, 0o600))
		}},
		{"plan_without_journal", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Remove(filepath.Join(dir, updateOldJournalName)))
			updateHoldCheck(t, os.Remove(filepath.Join(dir, updatePreparationName)))
		}},
		{"preparation_without_plan", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Remove(filepath.Join(dir, updatePlanName)))
		}},
		{"empty_journal", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Remove(filepath.Join(dir, updatePlanName)))
			updateHoldCheck(t, os.Remove(filepath.Join(dir, updatePreparationName)))
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, updateOldJournalName), nil, 0o600))
		}},
		{"foreign_journal", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Remove(filepath.Join(dir, updatePreparationName)))
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, updateOldJournalName), []byte("foreign journal"), 0o600))
		}},
		{"foreign_operation_plan", func(t *testing.T, p updatePreparation, dir string) {
			updateReapReplacePlanOperation(t, p, dir, false)
		}},
		{"foreign_operation_pending_plan", func(t *testing.T, p updatePreparation, dir string) {
			updateReapReplacePlanOperation(t, p, dir, true)
		}},
		{"foreign_plan_commitment", func(t *testing.T, p updatePreparation, dir string) {
			p.BindingPlan = strings.Repeat("e", 64)
			writeUpdateReapFixture(t, dir, p)
		}},
		{"plan_disagrees_with_preparation", func(t *testing.T, p updatePreparation, dir string) {
			p.Generation = "foreign-generation"
			writeUpdateReapFixture(t, dir, p)
		}},
		{"foreign_pending_plan", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Remove(filepath.Join(dir, updatePlanName)))
			updateHoldCheck(t, os.Remove(filepath.Join(dir, updatePreparationName)))
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, ".pending-1"), []byte(`{"version":1,"journal_digest":"foreign`), 0o600))
		}},
		{"foreign_pending_preparation", func(t *testing.T, p updatePreparation, dir string) {
			p.Initial.Scope.InstallationID = "foreign-installation"
			writeUpdateReapPendingPreparation(t, dir, p)
		}},
		{"foreign_pending_preparation_operation", func(t *testing.T, p updatePreparation, dir string) {
			p.OperationID = "update_xxxxxxxxxxxxxxxx"
			writeUpdateReapPendingPreparation(t, dir, p)
		}},
		{"foreign_pending_preparation_commitment", func(t *testing.T, p updatePreparation, dir string) {
			p.BindingPlan = strings.Repeat("e", 64)
			writeUpdateReapPendingPreparation(t, dir, p)
		}},
		{"oversized_zero_filled_preparation", func(t *testing.T, _ updatePreparation, dir string) {
			path := filepath.Join(dir, ".pending-1")
			updateHoldCheck(t, os.Rename(filepath.Join(dir, updatePreparationName), path))
			updateHoldCheck(t, os.Truncate(path, updateStoreMaxBytes+1))
		}},
		{"impossible_pending_plan", func(t *testing.T, _ updatePreparation, dir string) {
			path := filepath.Join(dir, updatePlanName)
			raw, err := os.ReadFile(path)
			updateHoldCheck(t, err)
			firstFields := bytes.SplitN(raw, []byte(","), 4)
			broken := append(bytes.Join(firstFields[:3], []byte(",")), ',', '!')
			updateHoldCheck(t, os.Remove(path))
			updateHoldCheck(t, os.Remove(filepath.Join(dir, updatePreparationName)))
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, ".pending-1"), broken, 0o600))
		}},
		{"only_event", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Rename(filepath.Join(dir, "preparation.json"), filepath.Join(dir, "events.jsonl")))
		}},
		{"foreign_pending", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Rename(filepath.Join(dir, "preparation.json"), filepath.Join(dir, ".pending-foreign")))
		}},
		{"noncanonical_pending_name", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Rename(filepath.Join(dir, updatePreparationName), filepath.Join(dir, ".pending-01")))
		}},
		{"foreign_scope", func(t *testing.T, p updatePreparation, dir string) {
			p.Initial.Scope.InstallationID = "foreign-installation"
			writeUpdateReapFixture(t, dir, p)
		}},
		{"foreign_owner", func(t *testing.T, p updatePreparation, dir string) {
			p.Owner.InstallationID = "foreign-installation"
			writeUpdateReapFixture(t, dir, p)
		}},
		{"foreign_id", func(t *testing.T, p updatePreparation, dir string) {
			p.OperationID, p.Fence.OperationID = "update_aaaaaaaaaaaaaaaa", "update_aaaaaaaaaaaaaaaa"
			writeUpdateReapFixture(t, dir, p)
		}},
		{"unspent_counter", func(t *testing.T, p updatePreparation, dir string) {
			p.Initial.Counter++
			p.Fence.Generation++
			writeUpdateReapFixture(t, dir, p)
		}},
		{"unreadable_preparation", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "preparation.json"), []byte("{,"), 0o600))
		}},
		{"noncanonical_preparation", func(t *testing.T, _ updatePreparation, dir string) {
			path := filepath.Join(dir, "preparation.json")
			raw, err := os.ReadFile(path)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(path, append(raw, '\n'), 0o600))
		}},
		{"public_preparation", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Chmod(filepath.Join(dir, "preparation.json"), 0o644))
		}},
		{"public_pending", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Rename(filepath.Join(dir, "preparation.json"), filepath.Join(dir, ".pending-1")))
			updateHoldCheck(t, os.Chmod(filepath.Join(dir, ".pending-1"), 0o644))
		}},
		{"linked_preparation", func(t *testing.T, _ updatePreparation, dir string) {
			from := filepath.Join(dir, "preparation.json")
			to := filepath.Join(filepath.Dir(filepath.Dir(dir)), "source")
			updateHoldCheck(t, os.Rename(from, to))
			updateHoldCheck(t, os.Symlink(to, from))
		}},
		{"hard_linked_preparation", func(t *testing.T, _ updatePreparation, dir string) {
			from := filepath.Join(dir, "preparation.json")
			to := filepath.Join(filepath.Dir(filepath.Dir(dir)), "source")
			updateHoldCheck(t, os.Link(from, to))
		}},
		{"linked_directory", func(t *testing.T, _ updatePreparation, dir string) {
			to := filepath.Join(filepath.Dir(filepath.Dir(dir)), "source")
			updateHoldCheck(t, os.Rename(dir, to))
			updateHoldCheck(t, os.Symlink(to, dir))
		}},
		{"public_directory", func(t *testing.T, _ updatePreparation, dir string) {
			updateHoldCheck(t, os.Chmod(dir, 0o755))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			seedUpdateReapIdleJournal(t, s)
			known := updateStorePreparationFixture(t, &s)
			// Ensure the unopened folder sorts before the unknown folder.
			known.OperationID = "update_2222222222222222"
			known.Fence.OperationID, s.operation = known.OperationID, known.OperationID
			known.plan.OperationDigest = updatePlanOperationDigest(s.scope, known.OperationID)
			known.plan.Custody = updatePlanFixtureCustody(known.updatePreparation)
			bindUpdatePlanFixture(t, &known.updatePreparation, known.plan, known.journal)
			updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), known))
			untouched := s.cell.path("journal", "updates", known.OperationID, "preparation.json")
			raw, err := os.ReadFile(untouched)
			updateHoldCheck(t, err)
			p := updateStorePreparationFixture(t, &s)
			p.OperationID = "update_zzzzzzzzzzzzzzzz"
			p.Fence.OperationID, s.operation = p.OperationID, p.OperationID
			p.plan.OperationDigest = updatePlanOperationDigest(s.scope, p.OperationID)
			p.plan.Custody = updatePlanFixtureCustody(p.updatePreparation)
			bindUpdatePlanFixture(t, &p.updatePreparation, p.plan, p.journal)
			updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), p))
			dir := s.cell.path("journal", "updates", p.OperationID)
			row.change(t, p.updatePreparation, dir)
			if row.name == "foreign_name" {
				dir += ".foreign"
			}
			fresh := updateReapResume(t, s)
			if _, err := fresh.readUpdateReapInventory(t.Context()); err == nil {
				t.Fatal("inventory accepted an unknown artifact")
			}
			if err := fresh.reapUpdatePreparations(t.Context()); err == nil {
				t.Fatal("reap accepted an unknown artifact")
			}
			updateReapFileUnchanged(t, untouched, raw)
			if _, err := os.Lstat(dir); err != nil {
				t.Fatal("reap removed an unknown artifact")
			}
			assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
		})
	}
}

func updateReapReplacePlanOperation(t *testing.T, p updatePreparation, dir string, pending bool) {
	t.Helper()
	path := filepath.Join(dir, updatePlanName)
	raw, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	var plan updatePlan
	updateHoldCheck(t, json.Unmarshal(raw, &plan))
	plan.OperationDigest = updatePlanOperationDigest(p.Initial.Scope, "update_xxxxxxxxxxxxxxxx")
	raw, err = json.Marshal(plan)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.Remove(filepath.Join(dir, updatePreparationName)))
	if pending {
		updateHoldCheck(t, os.Remove(path))
		path = filepath.Join(dir, ".pending-1")
	}
	updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
}

func writeUpdateReapFixture(t *testing.T, dir string, p updatePreparation) {
	t.Helper()
	raw, err := json.Marshal(p)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "preparation.json"), raw, 0o600))
}

func writeUpdateReapPendingPreparation(t *testing.T, dir string, p updatePreparation) {
	t.Helper()
	raw, err := json.Marshal(p)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.Remove(filepath.Join(dir, updatePreparationName)))
	updateHoldCheck(t, os.WriteFile(filepath.Join(dir, ".pending-1"), raw[:len(raw)-1], 0o600))
}

func TestUpdateReapMissingCounterDoesNotBecomeVirgin(t *testing.T) {
	for _, name := range []string{"empty", "pending", "preparation"} {
		t.Run(name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			seedUpdateReapIdleJournal(t, s)
			_, dir, _ := updateReapPublishedFixture(t, &s)
			file := filepath.Join(dir, "preparation.json")
			switch name {
			case "empty":
				updateHoldCheck(t, os.Remove(file))
			case "pending":
				updateHoldCheck(t, os.Rename(file, filepath.Join(dir, ".pending-1")))
			}
			counter := s.cell.path("journal", "updates", "high-water.json")
			updateHoldCheck(t, os.Remove(counter))
			fresh := updateReapResume(t, s)
			if fresh.canInitializeUpdateCounter(t.Context(), 0) {
				t.Fatal("counter initializer accepted a residue beside a missing counter")
			}
			if err := fresh.reapUpdatePreparations(t.Context()); err == nil {
				t.Fatal("reap authorized a counter advance with missing history")
			}
			if fresh.canInitializeUpdateCounter(t.Context(), 0) {
				t.Fatal("reap converted missing counter history to a virgin store")
			}
			if _, err := fresh.spendUpdateGeneration(t.Context(), 0); err != errUpdateHistoryMissing {
				t.Fatalf("missing counter after reap returned %v", err)
			}
			if _, err := os.Lstat(dir); err != nil {
				t.Fatal("reap removed proof of the missing counter's history")
			}
			updateReapAbsent(t, counter)
		})
	}
}

func TestUpdateReapCounterFloorCannotOwnFolder(t *testing.T) {
	s := newUpdateStoreFixture(t)
	seedUpdateReapIdleJournal(t, s)
	seedUpdateStoreCounter(t, s, updateCounter{Scope: s.scope, Value: 1})
	dir := s.cell.path("journal", "updates", "update_aaaaaaaaaaaaaaaa")
	updateHoldCheck(t, os.Mkdir(dir, 0o700))
	fresh := updateReapResume(t, s)
	if err := fresh.reapUpdatePreparations(t.Context()); err == nil {
		t.Fatal("reap recognized an operation before the first counter spend")
	}
	if _, err := os.Lstat(dir); err != nil {
		t.Fatal("reap removed a folder despite the unspent counter")
	}
	assertUpdateStoreGeneration(t, fresh, 1)
}

func preserveUpdateReapHooks(t *testing.T) func() {
	t.Helper()
	remove, sync, before := removeUpdateReap, syncUpdateReap, beforeUpdateReapRemove
	restore := func() {
		removeUpdateReap, syncUpdateReap, beforeUpdateReapRemove = remove, sync, before
	}
	t.Cleanup(restore)
	return restore
}

func TestUpdateReapSettlesEachFolder(t *testing.T) {
	s := newUpdateStoreFixture(t)
	seedUpdateReapIdleJournal(t, s)
	_, first, _ := updateReapPublishedFixture(t, &s)
	p, second, _ := updateReapPublishedFixture(t, &s)
	if second < first {
		first, second = second, first
	}
	parent := filepath.Dir(first)
	fresh := updateReapResume(t, s)
	restore := preserveUpdateReapHooks(t)
	firstSettled := false
	syncUpdateReap = func(path string) error {
		if err := syncDirectory(path); err != nil {
			return err
		}
		if path == parent {
			if _, err := os.Lstat(first); errors.Is(err, fs.ErrNotExist) {
				firstSettled = true
			}
		}
		return nil
	}
	beforeUpdateReapRemove = func(path string) {
		if path == filepath.Join(second, "preparation.json") && !firstSettled {
			t.Fatal("reap started a second folder before syncing the first removal")
		}
	}
	updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
	restore()
	updateReapAbsent(t, first)
	updateReapAbsent(t, second)
	assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
}

func TestUpdateReapEveryRemovalCut(t *testing.T) {
	for _, image := range []struct {
		name    string
		finals  int
		pending bool
	}{
		{"empty", 0, false},
		{"journal_pending", 0, true},
		{"journal", 1, false},
		{"plan_pending", 1, true},
		{"journal_and_plan", 2, false},
		{"preparation_pending", 2, true},
		{"complete", 3, false},
	} {
		members := slices.Clone(updatePreparationNames[:image.finals])
		if image.pending {
			members = append(members, ".pending-1234")
		}
		var steps []string
		for i := len(members) - 1; i >= 0; i-- {
			steps = append(steps, "remove_"+members[i], "sync_after_"+members[i])
		}
		if len(members) == 0 {
			steps = append(steps, "sync_empty")
		}
		steps = append(steps, "remove_operation", "sync_updates")
		for cutoff, cut := range steps {
			t.Run(image.name+"/"+cut, func(t *testing.T) {
				s := newUpdateStoreFixture(t)
				seedUpdateReapIdleJournal(t, s)
				p, dir, _ := updateReapPublishedFixture(t, &s)
				for i, name := range updatePreparationNames[image.finals:] {
					path := filepath.Join(dir, name)
					if i == 0 && image.pending {
						updateHoldCheck(t, os.Rename(path, filepath.Join(dir, members[image.finals])))
					} else {
						updateHoldCheck(t, os.Remove(path))
					}
				}
				parent := filepath.Dir(dir)
				fresh := updateReapResume(t, s)
				restore := preserveUpdateReapHooks(t)
				var seen []string
				wantNames := slices.Clone(members)
				cutError := errors.New("interrupted reap")
				observe := func(step string) error {
					seen = append(seen, step)
					if step == cut {
						return cutError
					}
					return nil
				}
				removeUpdateReap = func(path string) error {
					if err := os.Remove(path); err != nil {
						return err
					}
					if path == dir {
						return observe("remove_operation")
					}
					member := filepath.Base(path)
					if filepath.Dir(path) != dir || len(wantNames) == 0 || member != wantNames[len(wantNames)-1] {
						t.Fatal("reap did not remove the last member first")
					}
					wantNames = wantNames[:len(wantNames)-1]
					return observe("remove_" + member)
				}
				syncUpdateReap = func(path string) error {
					if err := syncDirectory(path); err != nil {
						return err
					}
					switch path {
					case dir:
						if last := len(seen) - 1; last >= 0 {
							return observe("sync_after_" + strings.TrimPrefix(seen[last], "remove_"))
						}
						return observe("sync_empty")
					case parent:
						if slices.Contains(seen, "remove_operation") {
							return observe("sync_updates")
						}
					}
					return nil
				}
				if err := fresh.reapUpdatePreparations(t.Context()); err == nil || !slices.Equal(seen, steps[:cutoff+1]) {
					t.Fatalf("reap did not stop at the selected cut, steps = %v", seen)
				}
				removedFolder := slices.Contains(seen, "remove_operation")
				if removedFolder {
					updateReapAbsent(t, dir)
				} else {
					names, err := os.ReadDir(dir)
					updateHoldCheck(t, err)
					slices.Sort(wantNames)
					got := make([]string, 0, len(names))
					for _, entry := range names {
						got = append(got, entry.Name())
					}
					if !slices.Equal(got, wantNames) {
						t.Fatal("cut did not leave a prefix of the private preparation")
					}
				}

				restore()
				fresh = updateReapResume(t, fresh)
				var freshSyncs []string
				syncUpdateReap = func(path string) error {
					freshSyncs = append(freshSyncs, path)
					return syncDirectory(path)
				}
				updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
				restore()
				if !slices.Contains(freshSyncs, parent) {
					t.Fatal("fresh hold did not sync the updates directory to settle absence")
				}
				if !removedFolder && !slices.Contains(freshSyncs, dir) {
					t.Fatal("fresh hold removed a folder without syncing it")
				}
				updateReapAbsent(t, dir)
				assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
			})
		}
	}
}

func TestUpdateReapRechecksBeforeRemoval(t *testing.T) {
	for _, row := range []string{"file_exchange", "folder_exchange", "empty_folder_exchange", "lost_hold", "changed_store"} {
		t.Run(row, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			seedUpdateReapIdleJournal(t, s)
			p, dir, raw := updateReapPublishedFixture(t, &s)
			file := filepath.Join(dir, "preparation.json")
			saved := s.cell.path("journal", "saved")
			fresh := updateReapResume(t, s)
			restore := preserveUpdateReapHooks(t)
			reached := false
			beforeUpdateReapRemove = func(path string) {
				switch row {
				case "file_exchange":
					if path != file {
						return
					}
					updateHoldCheck(t, os.Rename(file, saved))
					updateHoldCheck(t, os.WriteFile(file, raw, 0o600))
				case "folder_exchange":
					if path != file {
						return
					}
					updateHoldCheck(t, os.Rename(dir, saved))
					updateHoldCheck(t, os.Mkdir(dir, 0o700))
					// Preserve the members' inodes while changing the directory.
					for _, name := range updatePreparationNames {
						updateHoldCheck(t, os.Rename(filepath.Join(saved, name), filepath.Join(dir, name)))
					}
				case "empty_folder_exchange", "lost_hold", "changed_store":
					if path != dir {
						return
					}
					updateReapAbsent(t, file)
					switch row {
					case "empty_folder_exchange":
						updateHoldCheck(t, os.Rename(dir, saved))
						updateHoldCheck(t, os.Mkdir(dir, 0o700))
					case "lost_hold":
						lock := s.cell.path(updateHoldOwnerFile)
						updateHoldCheck(t, os.Rename(lock, saved))
					case "changed_store":
						writeUpdateStoreFixtureOwner(t, s.cell, "different-installation")
					}
				}
				reached = true
			}
			if err := fresh.reapUpdatePreparations(t.Context()); err == nil || !reached {
				t.Fatal("reap continued after a classified object or authority changed")
			}
			restore()
			if names, err := os.ReadDir(dir); err != nil || ((row == "file_exchange" || row == "folder_exchange") && len(names) != len(updatePreparationNames)) {
				t.Fatal("reap removed an object after identity or authority changed")
			}
			switch row {
			case "file_exchange":
				updateReapFileUnchanged(t, saved, raw)
				updateReapFileUnchanged(t, file, raw)
			case "folder_exchange":
				updateReapFileUnchanged(t, file, raw)
			case "lost_hold":
				updateHoldCheck(t, os.Rename(saved, s.cell.path(updateHoldOwnerFile)))
			case "changed_store":
				writeUpdateStoreFixtureOwner(t, s.cell, "store-installation")
			}
			fresh = updateReapResume(t, fresh)
			updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
			updateReapAbsent(t, dir)
			assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
		})
	}
}

func TestUpdateReapRechecksAfterStoreValidation(t *testing.T) {
	for _, row := range []string{"file_exchange", "folder_exchange", "lost_effect_hold"} {
		t.Run(row, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			seedUpdateReapIdleJournal(t, s)
			p, dir, raw := updateReapPublishedFixture(t, &s)
			file := filepath.Join(dir, "preparation.json")
			saved := s.cell.path("journal", "saved")
			ownerLock := s.cell.path(updateHoldOwnerFile)
			fresh := updateReapResume(t, s)
			restore := preserveUpdateReapHooks(t)
			t.Cleanup(func() { s.cell.observeRootWalk = nil })
			checks, exchanged := 0, false
			checkAt := 2
			if row == "lost_effect_hold" {
				checkAt = 3
			}
			beforeUpdateReapRemove = func(path string) {
				if path != file {
					return
				}
				s.cell.observeRootWalk = func(before bool) {
					if !before {
						return
					}
					checks++
					if checks != checkAt {
						return
					}
					// The second store check follows that inventory's reading of
					// the folder. Keep the replacement's contents identical.
					switch row {
					case "file_exchange":
						updateHoldCheck(t, os.Rename(file, saved))
						updateHoldCheck(t, os.WriteFile(file, raw, 0o600))
					case "folder_exchange":
						updateHoldCheck(t, os.Rename(dir, saved))
						updateHoldCheck(t, os.Mkdir(dir, 0o700))
						for _, name := range updatePreparationNames {
							updateHoldCheck(t, os.Rename(filepath.Join(saved, name), filepath.Join(dir, name)))
						}
					case "lost_effect_hold":
						updateHoldCheck(t, os.Rename(ownerLock, saved))
					}
					exchanged = true
				}
			}
			err := fresh.reapUpdatePreparations(t.Context())
			restore()
			s.cell.observeRootWalk = nil
			after, readErr := os.ReadFile(file)
			if !exchanged || err == nil || readErr != nil || !bytes.Equal(after, raw) {
				t.Fatal("reap accepted an exchange made during store revalidation")
			}
			if row == "lost_effect_hold" {
				updateHoldCheck(t, os.Rename(saved, ownerLock))
			}
			fresh = updateReapResume(t, fresh)
			updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
			updateReapAbsent(t, dir)
			assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
		})
	}
}

func TestUpdateReapProvesAbsenceAfterSync(t *testing.T) {
	s := newUpdateStoreFixture(t)
	seedUpdateReapIdleJournal(t, s)
	_, dir, _ := updateReapPublishedFixture(t, &s)
	p, second, _ := updateReapPublishedFixture(t, &s)
	if second < dir {
		dir, second = second, dir
	}
	parent := filepath.Dir(dir)
	fresh := updateReapResume(t, s)
	restore := preserveUpdateReapHooks(t)
	reappeared := false
	syncUpdateReap = func(path string) error {
		if err := syncDirectory(path); err != nil {
			return err
		}
		if path == parent && !reappeared {
			if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
				updateHoldCheck(t, os.Mkdir(dir, 0o700))
				reappeared = true
			}
		}
		return nil
	}
	// If another folder were started, the final inventory would no longer
	// observe the reappearance. This requires a proof at the first folder.
	beforeUpdateReapRemove = func(path string) {
		if path == filepath.Join(second, "preparation.json") && reappeared {
			updateHoldCheck(t, os.Remove(dir))
		}
	}
	if err := fresh.reapUpdatePreparations(t.Context()); err == nil || !reappeared {
		t.Fatal("reap claimed success without proving the folder was still absent")
	}
	restore()
	fresh = updateReapResume(t, fresh)
	updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
	updateReapAbsent(t, dir)
	updateReapAbsent(t, second)
	assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
}

func TestUpdateReapRereadsEmptyInventory(t *testing.T) {
	s := newUpdateStoreFixture(t)
	seedUpdateReapIdleJournal(t, s)
	p := updateStorePreparationFixture(t, &s)
	parent := s.cell.path("journal", "updates")
	dir := filepath.Join(parent, p.OperationID)
	fresh := updateReapResume(t, s)
	restore := preserveUpdateReapHooks(t)
	reappeared := false
	syncUpdateReap = func(path string) error {
		if err := syncDirectory(path); err != nil {
			return err
		}
		if path == parent && !reappeared {
			updateHoldCheck(t, os.Mkdir(dir, 0o700))
			reappeared = true
		}
		return nil
	}
	if err := fresh.reapUpdatePreparations(t.Context()); err == nil || !reappeared {
		t.Fatal("reap relied on an empty inventory without rereading after sync")
	}
	restore()
	fresh = updateReapResume(t, fresh)
	updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
	updateReapAbsent(t, dir)
	assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
}

func TestUpdateReapDoesNotRemoveNestedNames(t *testing.T) {
	s := newUpdateStoreFixture(t)
	seedUpdateReapIdleJournal(t, s)
	p, dir, _ := updateReapPublishedFixture(t, &s)
	fresh := updateReapResume(t, s)
	restore := preserveUpdateReapHooks(t)
	remove := removeUpdateReap
	inserted := filepath.Join(dir, "unclassified")
	removeUpdateReap = func(path string) error {
		if path == dir {
			updateHoldCheck(t, os.WriteFile(inserted, []byte("unclassified"), 0o600))
		}
		return remove(path)
	}
	if err := fresh.reapUpdatePreparations(t.Context()); err == nil {
		t.Fatal("folder removal accepted a member that was never classified")
	}
	restore()
	updateReapFileUnchanged(t, inserted, []byte("unclassified"))
	assertUpdateStoreGeneration(t, fresh, p.Initial.Counter)
}

func TestUpdateReapThirdTemporaryCuts(t *testing.T) {
	for _, row := range []struct {
		name    string
		member  string
		recheck bool
	}{
		{name: "honest"},
		{name: "counter_initial", member: "counter"},
		{name: "owner_initial", member: "owner"},
		{name: "counter_recheck", member: "counter", recheck: true},
		{name: "owner_recheck", member: "owner", recheck: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			seedUpdateReapIdleJournal(t, s)
			prep := updateStorePreparationFixture(t, &s)
			records, err := s.updatePreparationRecords(prep.updatePreparation, prep.plan, prep.journal)
			updateHoldCheck(t, err)
			dir := s.cell.path("journal", "updates", prep.OperationID)
			pending := filepath.Join(dir, ".pending-1")
			s = updateReapResume(t, s)

			honest, candidate := records[2], records[2]
			readableAt := len(candidate) + 1
			if row.member != "" {
				candidate, readableAt = updateReapContradictoryTemporary(t, prep.updatePreparation, row.member)
				if len(candidate) != len(honest) {
					t.Fatal("fixture must preserve the temporary length")
				}
			}
			for cut := range len(candidate) + 1 {
				name := fmt.Sprintf("cut_%04d", cut)
				switch cut {
				case readableAt:
					name = "first_readable"
				case readableAt - 1:
					if row.member != "" {
						name = "last_unreadable"
					}
				}
				t.Run(name, func(t *testing.T) {
					updateHoldCheck(t, os.MkdirAll(dir, 0o700))
					for i, member := range updatePreparationNames[:2] {
						updateHoldCheck(t, os.WriteFile(filepath.Join(dir, member), records[i], 0o600))
					}
					initial := candidate[:cut]
					if row.recheck {
						initial = honest[:cut]
					}
					updateHoldCheck(t, os.WriteFile(pending, initial, 0o600))
					stamp := time.Unix(1700000000, 0)
					updateHoldCheck(t, os.Chtimes(pending, stamp, stamp))

					preserveUpdateReapHooks(t)
					refuse := cut >= readableAt
					var before map[string]updateHoldTreeEntry
					if row.recheck {
						beforeUpdateReapRemove = func(path string) {
							if path != pending {
								return
							}
							// Preserve the inode, length, and mtime used by
							// the removal comparison while changing the bytes.
							updateHoldCheck(t, os.WriteFile(pending, candidate[:cut], 0o600))
							updateHoldCheck(t, os.Chtimes(pending, stamp, stamp))
							if refuse {
								before = updateHoldTree(t, s.cell)
							}
						}
					} else if refuse {
						before = updateHoldTree(t, s.cell)
					}
					removed, synced := false, false
					removeUpdateReap = func(path string) error {
						removed = true
						return os.Remove(path)
					}
					syncUpdateReap = func(path string) error {
						synced = true
						return syncDirectory(path)
					}
					got := s.reapUpdatePreparations(t.Context())
					if !refuse {
						updateHoldCheck(t, got)
						updateReapAbsent(t, dir)
						return
					}
					if got != errUpdateStoreRecord {
						t.Fatalf("readable %s contradiction returned %v, want an unproved member", row.member, got)
					}
					if before == nil {
						t.Fatal("fixture did not change the temporary before removal")
					}
					if removed || synced {
						t.Fatal("reap removed or synced a folder despite a readable contradiction")
					}
					updateHoldUnchanged(t, s.cell, before)
				})
			}
		})
	}
}

// The counter token is complete at its delimiter. The owner evidence is
// calculable when the whole owner record is present.
func updateReapContradictoryTemporary(t *testing.T, prep updatePreparation, member string) ([]byte, int) {
	t.Helper()
	var readable []byte
	switch member {
	case "counter":
		prep.Initial.Counter++
		readable = fmt.Appendf(nil, `,"Counter":%d,`, prep.Initial.Counter)
	case "owner":
		before := prep.Owner.Evidence()
		prep.Owner.Host = strings.Repeat("x", len(prep.Owner.Host))
		if prep.Owner.Evidence() == before {
			t.Fatal("fixture did not change the owner evidence")
		}
		owner, err := json.Marshal(prep.Owner)
		updateHoldCheck(t, err)
		readable = append([]byte(`,"Owner":`), owner...)
	}
	raw, err := json.Marshal(prep)
	updateHoldCheck(t, err)
	start := bytes.Index(raw, readable)
	if len(readable) == 0 || start < 0 {
		t.Fatal("fixture is missing the contradictory member")
	}
	return raw, start + len(readable)
}

func TestUpdateReapAbsentJournal(t *testing.T) {
	for _, row := range []struct {
		name       string
		counter    int
		folder     bool
		unreadable bool
		want       error
	}{
		{name: "counter", counter: 2, want: errUpdateHistoryMissing},
		{name: "folder", counter: 1, folder: true, want: errUpdateHistoryMissing},
		{name: "folder_and_no_counter", folder: true, want: errUpdateHistoryMissing},
		{name: "both", counter: 2, folder: true, want: errUpdateHistoryMissing},
		{name: "neither", counter: 1},
		{name: "unreadable", counter: 2, unreadable: true, want: errUpdateStoreRecord},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			if row.counter == 0 {
				updateHoldCheck(t, os.Mkdir(s.cell.path("journal", "updates"), 0o700))
			} else {
				seedUpdateStoreCounter(t, s, updateCounter{s.scope, row.counter})
			}
			if row.folder {
				updateHoldCheck(t, os.Mkdir(s.cell.path("journal", "updates", "update_aaaaaaaaaaaaaaaa"), 0o700))
			}
			pending := s.cell.path("journal", "updates", ".pending-1")
			updateHoldCheck(t, os.WriteFile(pending, []byte("{"), 0o600))
			if row.unreadable {
				repairSeed(t, s.cell, "{,}\n")
			}
			s = updateReapResume(t, s)
			before := updateHoldTree(t, s.cell)
			preserveUpdateReapHooks(t)
			removed, synced := false, false
			removeUpdateReap = func(path string) error {
				removed = true
				return os.Remove(path)
			}
			syncUpdateReap = func(path string) error {
				synced = true
				return syncDirectory(path)
			}
			if got := s.reapUpdatePreparations(t.Context()); got != row.want {
				t.Fatalf("reap returned %v, want %v", got, row.want)
			}
			if row.want != nil {
				if removed || synced {
					t.Fatal("reap removed or synced a folder before proving the journal")
				}
				updateHoldUnchanged(t, s.cell, before)
				return
			}
			updateReapAbsent(t, pending)
			updateReapAbsent(t, s.cell.path(repairLog))
			assertUpdateStoreGeneration(t, s, row.counter)
		})
	}
}

func TestUpdateReapAbsentJournalRechecksBeforeRemoval(t *testing.T) {
	s := newUpdateStoreFixture(t)
	seedUpdateStoreCounter(t, s, updateCounter{s.scope, 1})
	counter := s.cell.path("journal", "updates", "high-water.json")
	pending := s.cell.path("journal", "updates", ".pending-1")
	updateHoldCheck(t, os.WriteFile(pending, []byte("{"), 0o600))
	stamp := time.Unix(1700000000, 0)
	updateHoldCheck(t, os.Chtimes(counter, stamp, stamp))
	next, err := json.Marshal(updateCounter{s.scope, 2})
	updateHoldCheck(t, err)
	s = updateReapResume(t, s)

	preserveUpdateReapHooks(t)
	var before map[string]updateHoldTreeEntry
	beforeUpdateReapRemove = func(path string) {
		if path != pending {
			t.Fatal("reap did not begin with the counter temporary")
		}
		updateHoldCheck(t, os.WriteFile(counter, next, 0o600))
		updateHoldCheck(t, os.Chtimes(counter, stamp, stamp))
		before = updateHoldTree(t, s.cell)
	}
	removed, synced := false, false
	removeUpdateReap = func(path string) error {
		removed = true
		return os.Remove(path)
	}
	syncUpdateReap = func(path string) error {
		synced = true
		return syncDirectory(path)
	}
	if got := s.reapUpdatePreparations(t.Context()); got != errUpdateStoreRecord {
		t.Fatalf("counter advanced before removal with an absent journal, reap returned %v", got)
	}
	if before == nil {
		t.Fatal("fixture did not change the counter before removal")
	}
	if removed || synced {
		t.Fatal("reap removed or synced a folder after counter advanced without a journal")
	}
	updateHoldUnchanged(t, s.cell, before)
}
