//go:build linux

package trust

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

type updatePublicationFixture struct {
	root, named, pending string
	record               UpdatePublicationRecord
	previous, next       []byte
}

func newUpdatePublicationFixture(t *testing.T, record UpdatePublicationRecord) updatePublicationFixture {
	t.Helper()
	installationHoldUser(t)
	root, journal, state, _ := updateReadFixture(t)
	f := updatePublicationFixture{root: root, record: record}
	var err error
	if record == UpdatePublicationHandoff {
		f.named = filepath.Join(root, "payload", "handoff.json")
		journal.Revision++
		f.next, err = encodeHandoffJournal(journal)
	} else {
		f.named = filepath.Join(root, "trust", "trust-state.json")
		state.RootSequence++
		f.next, err = json.Marshal(state)
	}
	managedTestOK(t, err)
	f.pending = filepath.Join(filepath.Dir(f.named), "."+filepath.Base(f.named)+".pending")
	f.previous, err = os.ReadFile(f.named)
	managedTestOK(t, err)
	managedTestOK(t, os.Mkdir(filepath.Join(root, "run"), 0700))
	for _, file := range []string{".owner.lock", "run/operation.lock"} {
		writeSessionFenceFile(t, filepath.Join(root, file))
	}
	return f
}

func (f updatePublicationFixture) session(t *testing.T, check func() error, work func(*updateSession) error) error {
	t.Helper()
	installation := f.holdInstallation(t)
	defer func() { managedTestOK(t, installation.Close()) }()
	pair := f.holdPair(t)
	defer func() { managedTestOK(t, pair.Close()) }()
	return updatePublicationSession(t, installation, updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
		if err := pair.RevalidatePair(ctx, root); err != nil {
			return err
		}
		if check != nil {
			return check()
		}
		return nil
	}}, work)
}

func (f updatePublicationFixture) holdPair(t *testing.T) *localcell.UpdateHold {
	t.Helper()
	cell, err := localcell.New(localcell.Config{Root: f.root})
	managedTestOK(t, err)
	pair, err := cell.HoldUpdate(t.Context())
	managedTestOK(t, err)
	t.Cleanup(func() { managedTestOK(t, pair.Close()) })
	return pair
}

func (f updatePublicationFixture) holdInstallation(t *testing.T) *InstallationHold {
	t.Helper()
	installation, err := HoldInstallation(t.Context(), f.root)
	managedTestOK(t, err)
	t.Cleanup(func() { managedTestOK(t, installation.Close()) })
	return installation
}

func updatePublicationSession(t *testing.T, installation *InstallationHold, pair UpdateOperationPair, work func(*updateSession) error) error {
	t.Helper()
	return WithUpdateSession(t.Context(), installation, pair, installation.ID(), func(_ UpdateSession, verification TrustState) error {
		return work(verification.(*updateSession))
	})
}

func requireUpdatePublicationImages(t *testing.T, evidence UpdatePublicationEvidence, record UpdatePublicationRecord, previous, next []byte) {
	t.Helper()
	if evidence.Record != record || evidence.PriorPresent != (previous != nil) ||
		(previous != nil && evidence.Prior != sha256.Sum256(previous)) || evidence.Next != sha256.Sum256(next) {
		t.Fatal("publication evidence lost the record or exact image commitment")
	}
}

func TestUpdateRecordPublicationExact(t *testing.T) {
	for _, record := range []struct {
		name string
		typ  UpdatePublicationRecord
	}{{"handoff", UpdatePublicationHandoff}, {"trust", UpdatePublicationTrustState}} {
		for _, row := range []struct {
			name string
			prep func(*testing.T, updatePublicationFixture) []byte
			want bool
		}{
			{"wrong-prior", func(_ *testing.T, _ updatePublicationFixture) []byte { return []byte("wrong") }, false},
			{"already-next", func(t *testing.T, f updatePublicationFixture) []byte {
				managedTestWrite(t, f.named, string(f.next))
				managedTestWrite(t, f.pending, managedTestAbandoned)
				return f.previous
			}, false},
			{"empty-is-not-absence", func(t *testing.T, f updatePublicationFixture) []byte {
				managedTestWrite(t, f.named, "")
				return nil
			}, false},
			{"proved-absence", func(t *testing.T, f updatePublicationFixture) []byte {
				managedTestOK(t, os.Remove(f.named))
				return nil
			}, false},
			{"private-remnant", func(t *testing.T, f updatePublicationFixture) []byte {
				managedTestWrite(t, f.pending, managedTestAbandoned)
				return f.previous
			}, true},
			{"linked-remnant", func(t *testing.T, f updatePublicationFixture) []byte {
				managedTestWrite(t, f.pending, managedTestAbandoned)
				managedTestOK(t, os.Link(f.pending, f.pending+".other"))
				return f.previous
			}, false},
		} {
			t.Run(record.name+"/"+row.name, func(t *testing.T) {
				f := newUpdatePublicationFixture(t, record.typ)
				err := f.session(t, nil, func(session *updateSession) error {
					prior := row.prep(t, f)
					before := installationSnapshot(t, f.root)
					evidence := session.publishUpdateRecord(f.record, prior, f.next, managedPublicationProbe{})
					requireUpdatePublicationImages(t, evidence, f.record, prior, f.next)
					if (evidence.Attempt == 0) != (prior == nil) {
						t.Fatal("author attempt identity did not reflect the required prior")
					}
					if !row.want {
						if evidence.FirstError == nil || evidence.Stages.FullWrite || evidence.Stages.Renamed {
							t.Fatal("refused publication supplied write evidence")
						}
						if row.name != "linked-remnant" && evidence.Stages.Attempted {
							t.Fatal("prior mismatch reached the pending path")
						}
						requireUnchangedInstallation(t, f.root, before)
						if row.name == "proved-absence" {
							managedTestWrite(t, f.named, string(f.previous))
						}
						return nil
					}
					want := UpdatePublicationStages{
						Attempted: true, FullWrite: true, FileSynced: true, Closed: true, RenameTried: true, Renamed: true,
						ParentOpened: true, ParentSynced: true, Reopened: true, Check: UpdatePublicationNew,
					}
					if evidence.FirstError != nil || !evidence.Holds || evidence.Stages != want {
						t.Fatalf("successful publication had stages %+v and error %v", evidence.Stages, evidence.FirstError)
					}
					managedTestFile(t, f.named, string(f.next), nil)
					managedTestMissing(t, f.pending)
					return nil
				})
				managedTestOK(t, err)
			})
		}
	}
}

func TestUpdateRecordPublicationInputs(t *testing.T) {
	f := newUpdatePublicationFixture(t, UpdatePublicationHandoff)
	err := f.session(t, nil, func(session *updateSession) error {
		for _, row := range []struct {
			name           string
			record         UpdatePublicationRecord
			previous, next []byte
		}{
			{"unknown-record", 0, f.previous, f.next},
			{"same-image", f.record, f.previous, f.previous},
			{"missing-prior", f.record, nil, f.next},
			{"missing-next", f.record, f.previous, nil},
			{"oversize-prior", f.record, make([]byte, maxStateBytes+1), f.next},
			{"oversize-next", f.record, f.previous, make([]byte, maxStateBytes+1)},
		} {
			t.Run(row.name, func(t *testing.T) {
				before := installationSnapshot(t, f.root)
				evidence := session.publishUpdateRecord(row.record, row.previous, row.next, managedPublicationProbe{
					at: func(managedPublicationPoint) error {
						t.Fatal("invalid publication reached its pending name")
						return nil
					},
				})
				if evidence.FirstError != ReasonStateInvalid || evidence.Stages != (UpdatePublicationStages{}) {
					t.Fatalf("invalid publication returned %v and stages %+v", evidence.FirstError, evidence.Stages)
				}
				if row.record != 0 && evidence.Attempt != 0 {
					t.Fatal("an invalid image pair entered the attempt")
				}
				requireUnchangedInstallation(t, f.root, before)
			})
		}
		return nil
	})
	managedTestOK(t, err)
}

func TestUpdateRecordDisappearsDuringPublication(t *testing.T) {
	for _, record := range []struct {
		name string
		typ  UpdatePublicationRecord
	}{{"handoff", UpdatePublicationHandoff}, {"trust", UpdatePublicationTrustState}} {
		t.Run(record.name, func(t *testing.T) {
			f := newUpdatePublicationFixture(t, record.typ)
			err := f.session(t, nil, func(session *updateSession) error {
				evidence := session.publishUpdateRecord(f.record, f.previous, f.next, managedPublicationProbe{
					at: func(point managedPublicationPoint) error {
						if point == managedCreated {
							managedTestOK(t, os.Remove(f.named))
						}
						return nil
					},
				})
				if evidence.FirstError != ReasonInstallationInvalid || evidence.Holds || !evidence.Stages.Attempted ||
					evidence.Stages.FullWrite || evidence.Stages.Renamed {
					t.Fatalf("publication continued after losing a mandatory record: %+v", evidence.Stages)
				}
				managedTestMissing(t, f.named)
				managedTestFile(t, f.pending, "", nil)
				return nil
			})
			if err != ReasonInstallationInvalid {
				t.Fatalf("session returned %v after losing a mandatory record", err)
			}
		})
	}
}

func TestUpdateRecordPublicationCuts(t *testing.T) {
	interrupted := errors.New("publication cut")
	for _, row := range []struct {
		name  string
		point managedPublicationPoint
		want  UpdatePublicationStages
	}{
		{"pending", managedPendingObserved, UpdatePublicationStages{Attempted: true, Reopened: true, Check: UpdatePublicationOld}},
		{"created", managedCreated, UpdatePublicationStages{Attempted: true, Reopened: true, Check: UpdatePublicationOld}},
		{"partial", 0, UpdatePublicationStages{Attempted: true, PartialWrite: true, Reopened: true, Check: UpdatePublicationOld}},
		{"written", managedWritten, UpdatePublicationStages{Attempted: true, FullWrite: true, Reopened: true, Check: UpdatePublicationOld}},
		{"synced", managedSourceSynced, UpdatePublicationStages{Attempted: true, FullWrite: true, FileSynced: true, Reopened: true, Check: UpdatePublicationOld}},
		{"close-error", managedSourceSynced, UpdatePublicationStages{Attempted: true, FullWrite: true, FileSynced: true, Reopened: true, Check: UpdatePublicationOld}},
		{"closed", managedClosed, UpdatePublicationStages{Attempted: true, FullWrite: true, FileSynced: true, Closed: true, Reopened: true, Check: UpdatePublicationOld}},
		{"before-rename", managedBeforeRename, UpdatePublicationStages{Attempted: true, FullWrite: true, FileSynced: true, Closed: true, Reopened: true, Check: UpdatePublicationOld}},
		{"rename-ready", managedRenameReady, UpdatePublicationStages{Attempted: true, FullWrite: true, FileSynced: true, Closed: true, Reopened: true, Check: UpdatePublicationOld}},
		{"renamed", managedRenamed, UpdatePublicationStages{Attempted: true, FullWrite: true, FileSynced: true, Closed: true, RenameTried: true, Renamed: true, Check: UpdatePublicationNew}},
		{"parent-opened", managedDirectoryOpened, UpdatePublicationStages{Attempted: true, FullWrite: true, FileSynced: true, Closed: true, RenameTried: true, Renamed: true, ParentOpened: true, Check: UpdatePublicationNew}},
		{"parent-synced", managedDirectorySynced, UpdatePublicationStages{Attempted: true, FullWrite: true, FileSynced: true, Closed: true, RenameTried: true, Renamed: true, ParentOpened: true, ParentSynced: true, Check: UpdatePublicationNew}},
		{"acknowledgement-lost", managedReopened, UpdatePublicationStages{Attempted: true, FullWrite: true, FileSynced: true, Closed: true, RenameTried: true, Renamed: true, ParentOpened: true, ParentSynced: true, Reopened: true, Check: UpdatePublicationNew}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdatePublicationFixture(t, UpdatePublicationHandoff)
			var remnant os.FileInfo
			if row.name == "pending" || row.name == "created" {
				managedTestWrite(t, f.pending, managedTestAbandoned)
				remnant = managedTestStat(t, f.pending)
			}
			err := f.session(t, nil, func(session *updateSession) error {
				var source *os.File
				probe := managedPublicationProbe{at: func(point managedPublicationPoint) error {
					if point == row.point {
						switch row.name {
						case "close-error":
							managedTestOK(t, source.Close())
							return nil
						case "before-rename":
							if _, err := source.Stat(); !errors.Is(err, os.ErrClosed) {
								t.Fatal("writable source was still open at the rename boundary")
							}
						}
						return interrupted
					}
					return nil
				}, write: func(file *os.File, image []byte) (int, error) {
					source = file
					return file.Write(image)
				}}
				wantErr := error(interrupted)
				if row.name == "close-error" {
					wantErr = ReasonStateIO
				}
				if row.name == "partial" {
					probe.write = func(file *os.File, image []byte) (int, error) {
						n, err := file.Write(image[:len(image)/2])
						managedTestOK(t, err)
						return n, interrupted
					}
					wantErr = ReasonStateIO
				}
				evidence := session.publishUpdateRecord(f.record, f.previous, f.next, probe)
				if evidence.FirstError != wantErr || !evidence.Holds || evidence.Stages != row.want {
					t.Fatalf("cut evidence = %+v, %v, holds %t, want %+v, %v with holds", evidence.Stages, evidence.FirstError, evidence.Holds, row.want, wantErr)
				}
				image := f.previous
				if row.want.Renamed {
					image = f.next
				}
				managedTestFile(t, f.named, string(image), nil)
				if row.name == "pending" {
					managedTestFile(t, f.pending, managedTestAbandoned, remnant)
				} else {
					managedTestMissing(t, f.pending)
				}
				return nil
			})
			managedTestOK(t, err)
		})
	}
}

func TestUpdateRecordAuthorRereadsExactImage(t *testing.T) {
	f := newUpdatePublicationFixture(t, UpdatePublicationHandoff)
	f.next = append(f.next, '\n')
	other := append(bytes.Clone(f.next[:len(f.next)-1]), ' ')
	err := f.session(t, nil, func(session *updateSession) error {
		probe := managedPublicationProbe{at: func(point managedPublicationPoint) error {
			if point == managedDirectorySynced {
				managedTestWrite(t, f.named, string(other))
			}
			return nil
		}}
		evidence := session.publishUpdateRecord(f.record, f.previous, f.next, probe)
		if evidence.FirstError == nil || !evidence.Stages.ParentSynced || evidence.Stages.Reopened || evidence.Stages.Check != UpdatePublicationOther {
			t.Fatal("completed syncs hid different bytes on the author's original reread")
		}
		return nil
	})
	managedTestOK(t, err)
}

func TestUpdateRecordFreshSettlement(t *testing.T) {
	for _, row := range []struct {
		name string
		cut  managedPublicationPoint
		want UpdatePublicationCheck
	}{
		{"old", managedSourceSynced, UpdatePublicationOld},
		{"new", managedRenamed, UpdatePublicationNew},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdatePublicationFixture(t, UpdatePublicationTrustState)
			interrupt := errors.New("interrupted author")
			installation := f.holdInstallation(t)
			pair := f.holdPair(t)
			err := updatePublicationSession(t, installation, pair, func(session *updateSession) error {
				evidence := session.publishUpdateRecord(f.record, f.previous, f.next, managedPublicationProbe{
					at: func(point managedPublicationPoint) error {
						if point == row.cut {
							return interrupt
						}
						return nil
					},
				})
				if evidence.FirstError != interrupt || evidence.Attempt == 0 {
					t.Fatal("fixture did not leave an interrupted attempt")
				}
				t.Run("same-callback", func(t *testing.T) {
					before := installationSnapshot(t, f.root)
					rejected := session.settleUpdateRecord(f.record, f.previous, f.next, managedPublicationProbe{})
					if rejected.FirstError == nil || rejected.Holds || rejected.Stages != (UpdatePublicationStages{}) {
						t.Fatal("the author settled its own interrupted attempt")
					}
					requireUnchangedInstallation(t, f.root, before)
				})
				return nil
			})
			managedTestOK(t, err)

			t.Run("same-pair-new-callback", func(t *testing.T) {
				managedTestOK(t, updatePublicationSession(t, installation, updatePairTestAdapter{UpdateOperationPair: pair}, func(session *updateSession) error {
					before := installationSnapshot(t, f.root)
					evidence := session.settleUpdateRecord(f.record, f.previous, f.next, managedPublicationProbe{})
					if evidence.FirstError != ReasonStateInvalid || evidence.Holds || evidence.Stages != (UpdatePublicationStages{}) {
						t.Fatal("another callback on the same acquisition settled the publication")
					}
					requireUnchangedInstallation(t, f.root, before)
					return nil
				}))
			})
			managedTestOK(t, pair.Close())
			managedTestOK(t, installation.Close())

			err = f.session(t, nil, func(session *updateSession) error {
				before := installationSnapshot(t, f.root)
				evidence := session.settleUpdateRecord(f.record, f.previous, f.next, managedPublicationProbe{
					at: func(point managedPublicationPoint) error {
						if point == managedDirectorySynced {
							return interrupt
						}
						return nil
					},
				})
				if evidence.FirstError != interrupt || evidence.Stages.Reopened || !evidence.Stages.ParentSynced {
					t.Fatal("an interrupted later holder reported a completed reread")
				}
				requireUnchangedInstallation(t, f.root, before)
				return nil
			})
			managedTestOK(t, err)

			err = f.session(t, nil, func(session *updateSession) error {
				before := installationSnapshot(t, f.root)
				evidence := session.settleUpdateRecord(f.record, f.previous, f.next, managedPublicationProbe{})
				requireUpdatePublicationImages(t, evidence, f.record, f.previous, f.next)
				want := UpdatePublicationStages{FileSynced: true, ParentOpened: true, ParentSynced: true, Reopened: true, Check: row.want}
				if evidence.FirstError != nil || evidence.Attempt != 0 || !evidence.Holds || evidence.Stages != want {
					t.Fatalf("fresh holder evidence = %+v, %v, holds %t", evidence.Stages, evidence.FirstError, evidence.Holds)
				}
				requireUnchangedInstallation(t, f.root, before)
				return nil
			})
			managedTestOK(t, err)
		})
	}
}

func TestUpdateHostSettlesPublicationInterruptedAfterRename(t *testing.T) {
	for _, row := range []struct {
		name   string
		record UpdatePublicationRecord
	}{
		{"handoff", UpdatePublicationHandoff},
		{"trust", UpdatePublicationTrustState},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdatePublicationFixture(t, row.record)
			cut := errors.New("publication interrupted after rename")
			managedTestOK(t, f.session(t, nil, func(session *updateSession) error {
				evidence := session.publishUpdateRecord(f.record, f.previous, f.next, managedPublicationProbe{at: func(point managedPublicationPoint) error {
					if point == managedRenamed {
						return cut
					}
					return nil
				}})
				if evidence.FirstError != cut || !evidence.Stages.Renamed || evidence.Stages.ParentSynced {
					t.Fatal("the cut did not leave a visible rename without a parent sync")
				}
				return nil
			}))

			cell, err := localcell.New(localcell.Config{Root: f.root})
			managedTestOK(t, err)
			host, pair := updateHostGuard(t, f.root), updateHostPair(t, cell)
			locations := InstallationFenceLocations(f.root)
			for _, location := range locations[:len(locations)-1] {
				guard, err := lockfile.AcquireExisting(t.Context(), location.Dir, location.Name)
				managedTestOK(t, err)
				t.Cleanup(func() { managedTestOK(t, guard.Close()) })
			}

			before := installationSnapshot(t, f.root)
			managedTestOK(t, WithUpdateHost(t.Context(), host, pair, f.root, testInstallationID,
				func(_ UpdateObservation, _ func(HandoffJournal) error, settle func(UpdatePublicationRecord) UpdatePublicationEvidence) error {
					evidence := settle(f.record)
					want := UpdatePublicationStages{FileSynced: true, ParentOpened: true, ParentSynced: true, Reopened: true}
					if evidence.FirstError != nil || !evidence.Holds || evidence.Attempt != 0 || evidence.Stages != want {
						t.Fatal("the starting host could not settle the surviving rename under its holds")
					}
					if evidence.Prior != sha256.Sum256(f.next) {
						t.Fatal("the starting host certified a different image from the surviving rename")
					}
					return nil
				}))
			requireUnchangedInstallation(t, f.root, before)
		})
	}
}

func TestUpdateRecordSettlementReread(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*testing.T, updatePublicationFixture)
	}{
		{"same-bytes-substitution", func(t *testing.T, f updatePublicationFixture) {
			managedTestOK(t, os.Rename(f.named, f.named+".moved"))
			managedTestWrite(t, f.named, string(f.previous))
		}},
		{"same-handle-different-bytes", func(t *testing.T, f updatePublicationFixture) {
			other := append(bytes.Clone(f.previous[:len(f.previous)-1]), ' ')
			managedTestWrite(t, f.named, string(other))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdatePublicationFixture(t, UpdatePublicationHandoff)
			f.previous = append(f.previous, '\n')
			managedTestWrite(t, f.named, string(f.previous))
			err := f.session(t, nil, func(session *updateSession) error {
				evidence := session.settleUpdateRecord(f.record, f.previous, f.next, managedPublicationProbe{
					at: func(point managedPublicationPoint) error {
						if point == managedDirectorySynced {
							row.change(t, f)
						}
						return nil
					},
				})
				if evidence.FirstError == nil || !evidence.Stages.ParentSynced || evidence.Stages.Reopened ||
					evidence.Stages.Check == UpdatePublicationOld || evidence.Stages.Check == UpdatePublicationNew {
					t.Fatal("fresh holder accepted a changed named file after sync")
				}
				return nil
			})
			managedTestOK(t, err)
		})
	}

	t.Run("other", func(t *testing.T) {
		f := newUpdatePublicationFixture(t, UpdatePublicationHandoff)
		err := f.session(t, nil, func(session *updateSession) error {
			evidence := session.settleUpdateRecord(f.record, []byte("unrelated"), f.next, managedPublicationProbe{})
			if evidence.FirstError != ReasonStateIO || evidence.Stages != (UpdatePublicationStages{Check: UpdatePublicationOther}) {
				t.Fatal("readable unrelated image was not reported separately")
			}
			return nil
		})
		managedTestOK(t, err)
	})
}

func TestUpdateRecordSettlementEffectHolds(t *testing.T) {
	lost := errors.New("settlement hold expired")
	for _, row := range []struct {
		name string
		want UpdatePublicationStages
	}{
		{"file-sync", UpdatePublicationStages{}},
		{"directory-sync", UpdatePublicationStages{FileSynced: true, ParentOpened: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdatePublicationFixture(t, UpdatePublicationTrustState)
			checks, active, opened := 0, false, false
			err := f.session(t, func() error {
				if !active {
					return nil
				}
				checks++
				if row.name == "file-sync" && checks == 2 || row.name == "directory-sync" && opened {
					opened = false
					return lost
				}
				return nil
			}, func(session *updateSession) error {
				before := installationSnapshot(t, f.root)
				active = true
				probe := managedPublicationProbe{at: func(point managedPublicationPoint) error {
					if point == managedDirectoryOpened {
						opened = true
					}
					return nil
				}}
				evidence := session.settleUpdateRecord(f.record, f.previous, f.next, probe)
				if evidence.FirstError != lost || evidence.Holds || evidence.Stages != row.want {
					t.Fatalf("settlement crossed a failed hold: stages %+v, holds %t, error %v", evidence.Stages, evidence.Holds, evidence.FirstError)
				}
				requireUnchangedInstallation(t, f.root, before)
				return nil
			})
			if err != lost {
				t.Fatalf("session returned %v after a settlement hold failed", err)
			}
		})
	}
}

func TestUpdateRecordPublicationHolds(t *testing.T) {
	lost := errors.New("operation proof expired")
	cut := errors.New("interrupted before acknowledgement")
	for _, row := range []struct {
		name   string
		settle bool
		before bool
		cut    bool
	}{
		{name: "publish-before", before: true},
		{name: "publish-after"},
		{name: "publish-first-error", cut: true},
		{name: "settle-before", settle: true, before: true},
		{name: "settle-after", settle: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdatePublicationFixture(t, UpdatePublicationHandoff)
			armed := false
			err := f.session(t, func() error {
				if armed {
					return lost
				}
				return nil
			}, func(session *updateSession) error {
				before := installationSnapshot(t, f.root)
				armed = row.before
				probe := managedPublicationProbe{at: func(point managedPublicationPoint) error {
					if row.before {
						t.Fatal("record operation reached a filesystem stage without the outer hold")
					}
					if point == managedDirectorySynced {
						armed = true
						if row.cut {
							return cut
						}
					}
					return nil
				}}
				operation := session.publishUpdateRecord
				if row.settle {
					operation = session.settleUpdateRecord
				}
				evidence := operation(f.record, f.previous, f.next, probe)
				want := error(lost)
				if row.cut {
					want = cut
				}
				if evidence.FirstError != want || evidence.Holds {
					t.Fatalf("record operation kept a failed hold or replaced the first error: %v", evidence.FirstError)
				}
				if row.before {
					requireUnchangedInstallation(t, f.root, before)
				} else if !evidence.Stages.ParentSynced {
					t.Fatal("fixture did not reach the final hold check after syncing")
				}
				return nil
			})
			if err != lost {
				t.Fatalf("session returned %v after losing an outer hold", err)
			}
		})
	}
}

func TestUpdateRecordPublicationHoldErrorIsValueFree(t *testing.T) {
	f := newUpdatePublicationFixture(t, UpdatePublicationHandoff)
	err := f.session(t, nil, func(session *updateSession) error {
		var restore func()
		evidence := session.publishUpdateRecord(f.record, f.previous, f.next, managedPublicationProbe{
			at: func(point managedPublicationPoint) error {
				if point == managedRenameReady {
					restore = changeUpdateHostName(t, filepath.Join(f.root, ".owner.lock"), false)
				}
				return nil
			},
		})
		if restore == nil {
			t.Fatal("publication never reached the final rename check")
		}
		restore()
		if evidence.FirstError != ReasonInstallationInvalid || evidence.Holds || evidence.Stages.Renamed {
			t.Fatal("publication did not return the value-free hold refusal")
		}
		managedTestFile(t, f.named, string(f.previous), nil)
		managedTestFile(t, f.pending, string(f.next), nil)
		return nil
	})
	if err != ReasonInstallationInvalid {
		t.Fatal("session did not preserve the value-free hold refusal")
	}
}

func TestUpdateRecordCleanupHoldPreservesFirstError(t *testing.T) {
	f := newUpdatePublicationFixture(t, UpdatePublicationHandoff)
	interrupted := errors.New("publication interrupted after the write")
	lost := errors.New("cleanup hold expired")
	armed := false
	err := f.session(t, func() error {
		if armed {
			armed = false
			return lost
		}
		return nil
	}, func(session *updateSession) error {
		evidence := session.publishUpdateRecord(f.record, f.previous, f.next, managedPublicationProbe{
			at: func(point managedPublicationPoint) error {
				if point == managedWritten {
					armed = true
					return interrupted
				}
				return nil
			},
		})
		if evidence.FirstError != interrupted || evidence.Holds || !evidence.Stages.FullWrite || evidence.Stages.FileSynced {
			t.Fatal("cleanup failure erased the original interruption or certified the hold")
		}
		managedTestFile(t, f.named, string(f.previous), nil)
		managedTestFile(t, f.pending, string(f.next), nil)
		return nil
	})
	if err != lost {
		t.Fatal("session did not preserve the failed cleanup hold")
	}
}
