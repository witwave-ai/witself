package trust

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

func updateHostCell(t *testing.T, root string) *localcell.Cell {
	t.Helper()
	requireInstallationPublishFixture(t, os.Mkdir(filepath.Join(root, "run"), 0o700))
	writeSessionFenceFile(t, filepath.Join(root, ".owner.lock"))
	writeSessionFenceFile(t, filepath.Join(root, "run", "operation.lock"))
	cell, err := localcell.New(localcell.Config{Root: root})
	requireInstallationPublishFixture(t, err)
	return cell
}

func updateHostGuard(t *testing.T, root string) *lockfile.Guard {
	t.Helper()
	places := InstallationFenceLocations(root)
	place := places[len(places)-1]
	host, err := lockfile.AcquireExisting(t.Context(), place.Dir, place.Name)
	requireInstallationPublishFixture(t, err)
	t.Cleanup(func() { requireInstallationPublishFixture(t, host.Close()) })
	return host
}

func updateHostPair(t *testing.T, cell *localcell.Cell) *localcell.UpdateHold {
	t.Helper()
	pair, err := cell.HoldUpdateForStart(t.Context())
	requireInstallationPublishFixture(t, err)
	t.Cleanup(func() { requireInstallationPublishFixture(t, pair.Close()) })
	return pair
}

func updateHostFixture(t *testing.T, root string) (*lockfile.Guard, *localcell.UpdateHold) {
	t.Helper()
	cell := updateHostCell(t, root)
	host := updateHostGuard(t, root)
	return host, updateHostPair(t, cell)
}

func TestUpdateHostMatchesCommandObservation(t *testing.T) {
	installationHoldUser(t)
	for _, mode := range []string{"empty", "settled", "update-bound"} {
		t.Run(mode, func(t *testing.T) {
			root := ""
			if mode == "empty" {
				root = installedRoot(t)
			} else {
				var journal HandoffJournal
				root, journal, _, _ = updateReadFixture(t)
				if mode == "settled" {
					delete(journal.Generations, updateReadActivating)
					requireInstallationPublishFixture(t, fixtureSaveHandoff(t, root, &journal))
				}
			}
			cell := updateHostCell(t, root)
			marker, err := HoldInstallation(t.Context(), root)
			requireInstallationPublishFixture(t, err)
			t.Cleanup(func() { requireInstallationPublishFixture(t, marker.Close()) })
			commandPair, err := cell.HoldUpdate(t.Context())
			requireInstallationPublishFixture(t, err)
			t.Cleanup(func() { requireInstallationPublishFixture(t, commandPair.Close()) })
			var command UpdateObservation
			requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), marker, commandPair, marker.ID(),
				func(session UpdateSession, _ TrustState) error {
					var err error
					command, err = session.Observe()
					return err
				}))
			requireInstallationPublishFixture(t, commandPair.Close())
			requireInstallationPublishFixture(t, marker.Close())

			host := updateHostGuard(t, root)
			pair := updateHostPair(t, cell)
			before := installationSnapshot(t, root)
			called := false
			requireInstallationPublishFixture(t, WithUpdateHost(t.Context(), host, pair, root, testInstallationID,
				func(got UpdateObservation, revalidate func(HandoffJournal) error) error {
					called = true
					checkUpdateHostObservation(t, got, command)
					return revalidate(command.Journal)
				}))
			if !called {
				t.Fatal("starting observation did not reach its callback")
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
}

func checkUpdateHostObservation(t *testing.T, got, command UpdateObservation) {
	t.Helper()
	if got.Root != command.Root || got.InstallationID != command.InstallationID || got.UID != command.UID ||
		got.RootIdentity != command.RootIdentity || got.MarkerIdentity != command.MarkerIdentity {
		t.Error("starting and command observations disagree on installation identity")
	}
	if got.Journal.Version != command.Journal.Version || got.Journal.Revision != command.Journal.Revision ||
		len(got.Journal.Generations) != len(command.Journal.Generations) {
		t.Error("starting and command observations disagree on the journal header or membership")
	}
	for name, want := range command.Journal.Generations {
		if row, ok := got.Journal.Generations[name]; !ok || !reflect.DeepEqual(row, want) {
			t.Errorf("starting observation changed or dropped the %s row", want.State)
		}
	}
	if !reflect.DeepEqual(got.Trust, command.Trust) {
		t.Error("starting and command observations disagree on trust state")
	}
	if !reflect.DeepEqual(got.Channel, command.Channel) {
		t.Error("starting and command observations disagree on the channel receipt")
	}
	if got.Activated != command.Activated || got.Activating != command.Activating {
		t.Error("starting and command observations classify different generations")
	}
}

func TestUpdateHostReadsBoundActivation(t *testing.T) {
	root, journal, _, _ := updateReadFixture(t)
	host, pair := updateHostFixture(t, root)
	if _, err := readHostStartRecords(root, updateReadActivated, ReadChannelReceipt, false); err != ReasonHandoffTransition {
		t.Fatalf("host image decision returned %v for an update-bound activation", err)
	}
	called := false
	err := WithUpdateHost(t.Context(), host, pair, root, testInstallationID,
		func(got UpdateObservation, _ func(HandoffJournal) error) error {
			called = true
			row := got.Journal.Generations[updateReadActivating]
			if got.Activating != updateReadActivating || row.UpdateBinding == nil ||
				!reflect.DeepEqual(row, journal.Generations[updateReadActivating]) {
				t.Fatal("starting observation did not preserve the update-bound activation")
			}
			return nil
		})
	if err != nil || !called {
		t.Fatalf("starting observation refused an update-bound activation: %v", err)
	}
}

func TestUpdateHostDoesNotDisturbPeerHolds(t *testing.T) {
	for _, mode := range []string{"writer-prefix", "marker"} {
		t.Run(mode, func(t *testing.T) {
			root, journal, _, _ := updateReadFixture(t)
			host, pair := updateHostFixture(t, root)
			if mode == "writer-prefix" {
				places := InstallationFenceLocations(root)
				for _, place := range places[:len(places)-1] {
					guard, err := lockfile.AcquireExisting(t.Context(), place.Dir, place.Name)
					requireInstallationPublishFixture(t, err)
					t.Cleanup(func() { requireInstallationPublishFixture(t, guard.Close()) })
					t.Cleanup(func() {
						other, err := lockfile.AcquireExisting(context.Background(), place.Dir, place.Name)
						_ = other.Close()
						if err != lockfile.ErrBusy {
							t.Errorf("starting observation disturbed a peer fence: %v", err)
						}
					})
				}
			} else {
				installationHoldUser(t)
				marker, err := HoldInstallation(t.Context(), root)
				requireInstallationPublishFixture(t, err)
				t.Cleanup(func() { requireInstallationPublishFixture(t, marker.Close()) })
				t.Cleanup(func() {
					other, err := HoldInstallation(context.Background(), root)
					_ = other.Close()
					if err != ReasonInstallationBusy {
						t.Errorf("starting observation disturbed the peer marker hold: %v", err)
					}
				})
			}
			before := installationSnapshot(t, root)
			called := false
			err := WithUpdateHost(t.Context(), host, pair, root, testInstallationID,
				func(got UpdateObservation, revalidate func(HandoffJournal) error) error {
					called = true
					if !reflect.DeepEqual(got.Journal, journal) {
						t.Fatal("starting observation under peer holds changed the journal")
					}
					return revalidate(got.Journal)
				})
			if err != nil || !called {
				t.Fatalf("peer hold blocked the starting observation: %v", err)
			}
			requireUnchangedInstallation(t, root, before)
			if host.Revalidate(t.Context()) != nil {
				t.Fatal("starting observation disturbed the caller's host lock")
			}
			if pair.RevalidatePair(t.Context(), root) != nil {
				t.Fatal("starting observation disturbed the caller's operation pair")
			}
		})
	}
}

func TestUpdateHostAdmission(t *testing.T) {
	for _, name := range []string{
		"no-host", "other-installation-host", "other-lock-in-root", "released-host",
		"no-pair", "typed-nil-pair", "other-installation-pair", "released-pair",
		"empty-installation-id", "wrong-installation-id", "no-callback",
	} {
		t.Run(name, func(t *testing.T) {
			root := installedRoot(t)
			host, pair := updateHostFixture(t, root)
			var check UpdateOperationPair = pair
			expectedID := testInstallationID
			work := func(UpdateObservation, func(HandoffJournal) error) error {
				t.Fatal("starting observation entered without the required admission")
				return nil
			}
			var pairFailure bool
			switch name {
			case "no-host":
				host = nil
			case "other-installation-host":
				host = updateHostGuard(t, installedRoot(t))
			case "other-lock-in-root":
				const other = ".other.lock"
				writeSessionFenceFile(t, filepath.Join(root, other))
				var err error
				host, err = lockfile.AcquireExisting(t.Context(), root, other)
				requireInstallationPublishFixture(t, err)
				t.Cleanup(func() { requireInstallationPublishFixture(t, host.Close()) })
			case "released-host":
				requireInstallationPublishFixture(t, host.Close())
			case "no-pair":
				check = nil
			case "typed-nil-pair":
				check = (*permissiveNilUpdatePair)(nil)
			case "other-installation-pair":
				other := updateHostPair(t, updateHostCell(t, installedRoot(t)))
				check = other
				pairFailure = true
			case "released-pair":
				requireInstallationPublishFixture(t, pair.Close())
				pairFailure = true
			case "empty-installation-id":
				expectedID = ""
			case "wrong-installation-id":
				expectedID = "lc_ponmlkjihgfedcba"
			case "no-callback":
				work = nil
			}
			before := installationSnapshot(t, root)
			err := WithUpdateHost(t.Context(), host, check, root, expectedID, work)
			want := error(ReasonInstallationInvalid)
			if pairFailure {
				want = check.RevalidatePair(t.Context(), root)
			}
			if want == nil || err != want {
				t.Fatalf("starting admission returned %v, want %v", err, want)
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
}

func TestUpdateHostHoldLoss(t *testing.T) {
	for _, phase := range []string{"before", "between", "after"} {
		for _, hold := range []string{"host", "owner", "operation", "marker"} {
			for _, change := range []string{"missing", "exchanged"} {
				// A marker exchanged before opening has no prior identity to
				// compare. Its expected installation ID is checked separately.
				if phase == "before" && hold == "marker" && change == "exchanged" {
					continue
				}
				t.Run(phase+"/"+hold+"/"+change, func(t *testing.T) {
					testUpdateHostHoldLoss(t, phase, hold, change)
				})
			}
		}
	}
}

func testUpdateHostHoldLoss(t *testing.T, phase, hold, change string) {
	t.Helper()
	root := installedRoot(t)
	host, pair := updateHostFixture(t, root)
	places := InstallationFenceLocations(root)
	hostPlace := places[len(places)-1]
	paths := map[string]string{
		"host": filepath.Join(hostPlace.Dir, hostPlace.Name), "owner": filepath.Join(root, ".owner.lock"),
		"operation": filepath.Join(root, "run", "operation.lock"), "marker": filepath.Join(root, installationMarker),
	}
	var restore func()
	disrupt := func() {
		restore = changeUpdateHostName(t, paths[hold], change == "exchanged")
	}
	defer func() {
		if restore != nil {
			restore()
		}
	}()
	if phase == "before" {
		disrupt()
	}
	called := false
	var first error
	err := WithUpdateHost(t.Context(), host, pair, root, testInstallationID,
		func(got UpdateObservation, revalidate func(HandoffJournal) error) error {
			called = true
			if phase == "before" {
				t.Fatal("starting observation entered after losing the held name")
			}
			if phase == "after" {
				requireInstallationPublishFixture(t, revalidate(got.Journal))
			}
			disrupt()
			if phase == "between" {
				first = revalidate(got.Journal)
				if first == nil {
					t.Fatal("scoped revalidation accepted the lost name")
				}
				restore()
				restore = nil
				if again := revalidate(got.Journal); again != first {
					t.Fatal("restoring the name changed the scoped failure")
				}
			}
			return nil
		})
	if change == "missing" && (hold == "owner" || hold == "operation") && err != ReasonInstallationInvalid {
		t.Fatal("missing operation lock did not return a value-free installation refusal")
	}
	if err == nil || (phase != "before" && !called) {
		t.Fatalf("starting scope did not report the lost name at the intended boundary: %v", err)
	}
	if first != nil && err != first {
		t.Fatalf("starting scope returned %v instead of its first failed check", err)
	}
}

func changeUpdateHostName(t *testing.T, path string, exchange bool) func() {
	t.Helper()
	saved := path + ".saved"
	raw, err := os.ReadFile(path)
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, os.Rename(path, saved))
	if exchange {
		requireInstallationPublishFixture(t, os.WriteFile(path, raw, 0o600))
	}
	return func() { requireInstallationPublishFixture(t, os.Rename(saved, path)) }
}

func TestUpdateHostChecksBothSidesOfEachRead(t *testing.T) {
	for _, row := range []struct {
		name    string
		inScope bool
		failAt  int
	}{
		{"observation-before", false, 1},
		{"observation-after", false, 2},
		{"journal-before", true, 1},
		{"journal-after", true, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, _, _, _ := updateReadFixture(t)
			host, pair := updateHostFixture(t, root)
			armed, checks := !row.inScope, 0
			lost := errors.New("operation pair check failed")
			proof := func(ctx context.Context, physical string) error {
				if armed {
					checks++
					if checks == row.failAt {
						return lost
					}
				}
				return pair.RevalidatePair(ctx, physical)
			}
			corrupt := func() {
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, "payload", "handoff.json"), []byte("invalid journal"), 0o600))
			}
			if !row.inScope && row.failAt == 1 {
				corrupt()
			}
			err := WithUpdateHost(t.Context(), host, updatePairTestAdapter{pair, proof}, root, testInstallationID,
				func(got UpdateObservation, revalidate func(HandoffJournal) error) error {
					if !row.inScope {
						t.Fatal("starting observation entered after the boundary check failed")
					}
					if row.failAt == 1 {
						corrupt()
					}
					armed = true
					if err := revalidate(got.Journal); err != lost {
						t.Fatalf("scoped revalidation missed the boundary failure: %v", err)
					}
					if err := revalidate(got.Journal); err != lost {
						t.Fatalf("scoped revalidation forgot the first boundary failure: %v", err)
					}
					return nil
				})
			if err != lost || checks != row.failAt {
				t.Fatalf("wrong boundary result: checks=%d error=%v", checks, err)
			}
		})
	}
}

func TestUpdateHostJournalReplacement(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*HandoffJournal)
	}{
		{"revision", func(j *HandoffJournal) { j.Revision++ }},
		{"membership", func(j *HandoffJournal) { delete(j.Generations, updateReadStaged) }},
		{"historical-row", func(j *HandoffJournal) {
			j.Generations[updateReadRetired].Receipt.Args = []string{"changed historical row"}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, _, _, _ := updateReadFixture(t)
			host, pair := updateHostFixture(t, root)
			err := WithUpdateHost(t.Context(), host, pair, root, testInstallationID,
				func(got UpdateObservation, revalidate func(HandoffJournal) error) error {
					requireInstallationPublishFixture(t, revalidate(got.Journal))
					next, err := loadHandoff(root)
					requireInstallationPublishFixture(t, err)
					row.change(&next)
					replaceUpdateHostJournal(t, root, next)
					failed := revalidate(got.Journal)
					replaceUpdateHostJournal(t, root, got.Journal)
					if failed != ReasonStateInvalid {
						t.Fatalf("scoped revalidation accepted the replaced journal: %v", failed)
					}
					if err := revalidate(got.Journal); err != failed {
						t.Fatalf("restoring the original image changed the scoped failure: %v", err)
					}
					return nil
				})
			if err != ReasonStateInvalid {
				t.Fatalf("starting scope did not preserve the journal comparison failure: %v", err)
			}
		})
	}
}

func replaceUpdateHostJournal(t *testing.T, root string, image HandoffJournal) {
	t.Helper()
	data, err := encodeHandoffJournal(image)
	requireInstallationPublishFixture(t, err)
	path := filepath.Join(root, "payload", "handoff.json")
	replacement := path + ".replacement"
	requireInstallationPublishFixture(t, os.WriteFile(replacement, data, 0o600))
	requireInstallationPublishFixture(t, os.Rename(replacement, path))
}

func TestUpdateHostCallbackScope(t *testing.T) {
	root, journal, _, _ := updateReadFixture(t)
	host, pair := updateHostFixture(t, root)
	returned := false
	proof := func(ctx context.Context, physical string) error {
		if returned {
			t.Fatal("escaped revalidation reached the caller's operation pair")
		}
		return pair.RevalidatePair(ctx, physical)
	}
	before := installationSnapshot(t, root)
	var escaped func(HandoffJournal) error
	callbackErr := errors.New("starting callback result")
	err := WithUpdateHost(t.Context(), host, updatePairTestAdapter{pair, proof}, root, testInstallationID,
		func(got UpdateObservation, revalidate func(HandoffJournal) error) error {
			escaped = revalidate
			// Editing the detached observation must not modify the trusted
			// bytes or change how the expected image is compared.
			delete(got.Journal.Generations, updateReadStaged)
			got.Trust.RootHistory[0] = "changed"
			got.Channel.OwnedPaths[0] = "changed"
			requireInstallationPublishFixture(t, revalidate(journal))
			return callbackErr
		})
	if err != callbackErr {
		t.Fatalf("starting scope returned %v instead of its callback result", err)
	}
	returned = true
	if err := escaped(journal); err != ReasonInstallationInvalid {
		t.Fatalf("escaped revalidation returned %v", err)
	}
	requireUnchangedInstallation(t, root, before)
}
