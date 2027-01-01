//go:build linux

package localcell

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

type updateLandingDamage struct {
	name, member string
	unreadable   bool
	missing      bool
}

func TestUpdateLandingSourceDamageBeforeCommit(t *testing.T) {
	for _, damage := range updateLandingDamages {
		t.Run(damage.name, func(t *testing.T) {
			f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking, func(p *updatePreparationInput) {
				root := p.Initial.Scope.Root
				descriptor := ServiceDescriptor{
					Version: 1, Root: root, UID: strconv.Itoa(os.Geteuid()), InstallationID: p.Initial.Scope.InstallationID,
					Scope: "user", Runtime: "local", Adapter: "foreground", ResourceProfile: "unconfigured",
					Revision: 3, RepairRevision: 2, Payload: ServicePayload{Host: filepath.Join(root, "host"), Generation: "fixture"},
					DesiredState: "stopped",
				}
				path := filepath.Join(root, "service", "descriptor.json")
				updateHoldCheck(t, writeAtomic(path, descriptor, nil))
				raw, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				p.plan.PriorDescriptor = update.Digest(raw)
			})
			updateHoldCheck(t, f.store.copyUpdateCold(t.Context(), f.key, f.witness))
			publishUpdateWitnessFixture(t, f)
			_, plan, err := f.store.readUpdatePreparationSet(t.Context(), filepath.Dir(f.copyDir))
			updateHoldCheck(t, err)
			store, err := f.store.underUpdateColdSource(f.witness.initial.source)
			updateHoldCheck(t, err)
			check := func() updateColdSwitchState {
				return store.checkUpdateColdBeforeSwitch(t.Context(), f.key, nil, plan.PriorDescriptor)
			}
			if state := check(); state != updateColdSwitchUnchanged {
				t.Fatalf("healthy source did not reach the switch: %v", state)
			}
			damage.apply(t, store.cell.path("pg"))
			if state := check(); state != updateColdSwitchLost {
				t.Fatalf("source damage before commitment did not prevent the switch: %v", state)
			}
		})
	}
}

func (damage updateLandingDamage) apply(t *testing.T, pg string) func(string) {
	t.Helper()
	path := filepath.Join(pg, damage.member)
	data, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	info, err := os.Stat(path)
	updateHoldCheck(t, err)
	switch {
	case damage.missing:
		updateHoldCheck(t, os.Remove(path))
	case damage.unreadable:
		updateHoldCheck(t, os.Chmod(path, 0))
	default:
		data[0] ^= 1
		updateHoldCheck(t, os.WriteFile(path, data, info.Mode().Perm()))
	}
	return func(pg string) {
		t.Helper()
		path := filepath.Join(pg, damage.member)
		after, err := os.Stat(path)
		if damage.missing {
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatal("landing recreated the missing old member")
			}
			return
		}
		updateHoldCheck(t, err)
		if !os.SameFile(info, after) {
			t.Fatal("landing replaced the damaged old member")
		}
		if damage.unreadable {
			if after.Mode().Perm() != 0 {
				t.Fatal("landing changed the unreadable old member's permissions")
			}
			updateHoldCheck(t, os.Chmod(path, info.Mode().Perm()))
		}
		updateReapFileUnchanged(t, path, data)
	}
}

var updateLandingDamages = []updateLandingDamage{
	{name: "changed_relation", member: "base/100"},
	{name: "missing_relation", member: "base/100", missing: true},
	{name: "unreadable_relation", member: "base/100", unreadable: true},
	{name: "different_control", member: "global/pg_control"},
	{name: "unreadable_control", member: "global/pg_control", unreadable: true},
}

func TestUpdateLandingDatabaseDamage(t *testing.T) {
	for _, stage := range []string{"before_ticket", "before_first_move", "between_moves", "before_manifest", "before_reference"} {
		for _, damage := range updateLandingDamages {
			t.Run("old/"+stage+"/"+damage.name, func(t *testing.T) {
				testUpdateLandingDatabaseDamage(t, stage, damage, false)
			})
			t.Run("new/"+stage+"/"+damage.name, func(t *testing.T) {
				testUpdateLandingDatabaseDamage(t, stage, damage, true)
			})
		}
	}
}

func testUpdateLandingDatabaseDamage(t *testing.T, stage string, damage updateLandingDamage, candidate bool) {
	t.Helper()
	if stage == "before_ticket" && candidate && !damage.unreadable && damage.member == "base/100" {
		t.Skip("no final candidate inventory exists before the ticket")
	}
	f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
	f.progress(t, 17)
	retained := filepath.Join(filepath.Dir(f.copyDir), "source", "pg")
	old, next := f.source(), f.candidate()
	manifest := updateManifestTestOriginal(f.store.scope.InstallationID)
	manifest.LastVerifiedSchemaVersion = f.plan.SchemaFrom.Core
	original := updateManifestTestWriterBytes(t, manifest)
	manifestPath := f.store.cell.path("manifest.json")
	updateHoldCheck(t, os.WriteFile(manifestPath, original, 0o600))
	refPath := f.store.cell.path("journal", "updates", updateReferenceName)
	var checkMember func(string)
	inject := func() {
		path := old
		if candidate {
			path = next
		}
		checkMember = damage.apply(t, path)
	}
	control := damage.member == "global/pg_control"
	controlErr := errUpdateLandOldControlDiffers
	candidateErr := update.ErrLandingArrangement
	if damage.unreadable {
		controlErr = errUpdateLandOldControlUnreadable
		candidateErr = update.ErrLandingUnreadable
	}
	if stage == "before_ticket" {
		if candidate && control && !damage.unreadable {
			// Make the fixture's pg_controldata reject the corrupt control byte.
			tool := filepath.Join(f.store.cell.cfg.Binaries.PostgresDir, "pg_controldata")
			script, err := os.ReadFile(tool)
			updateHoldCheck(t, err)
			check := "#!/bin/sh\n[ \"$(command -p od -An -tu1 -N1 \"$2/global/pg_control\")\" -eq 0 ] || exit 1\n"
			updateHoldCheck(t, os.WriteFile(tool, append([]byte(check), script...), 0o700))
		}
		inject()
	}
	ticket, err := f.prepare(t)
	if stage == "before_ticket" && (control || candidate) {
		want := controlErr
		if candidate {
			want = errUpdateTicketCandidate
			if damage.unreadable {
				want = errUpdateTicketUnreadable
			}
		}
		if !errors.Is(err, want) {
			t.Fatalf("ticket returned %v, want %v", err, want)
		}
		f.missing(t)
		updateReapFileUnchanged(t, manifestPath, original)
		updateReapAbsent(t, refPath)
		return
	}
	updateHoldCheck(t, err)
	if stage == "before_ticket" && (ticket.OldState != update.MoveSourceDiffers || ticket.OldInventory != "") {
		t.Fatal("ticket did not report the old database differed")
	}
	if stage == "before_first_move" {
		inject()
	}
	land := func(hooks updateLandHooks) (*updateLandingProof, error) {
		return f.store.landUpdateData(t.Context(), ticket, func(dir *os.File) (string, error) {
			return digestUpdateLandTree(t.Context(), dir)
		}, hooks)
	}
	proof, err := land(updateLandHooks{before: func(effect string) {
		if stage == "between_moves" && effect == "source-sync" {
			old = retained
			inject()
		}
	}})
	if (stage == "before_first_move" || stage == "between_moves") && (candidate || control) {
		var want error = controlErr
		if candidate {
			want = candidateErr
		}
		if proof != nil || !errors.Is(err, want) {
			t.Fatalf("landing returned %v, want %v", err, want)
		}
		updateReapFileUnchanged(t, manifestPath, original)
		updateReapAbsent(t, refPath)
		return
	}
	updateHoldCheck(t, err)
	old, next = retained, f.source()
	source, prep := f.plan.updateReferenceSource(), f.preparation
	landing := updateTestLandingBinding(f.plan, prep)
	for _, publication := range []struct {
		stage string
		run   func() error
	}{
		{"before_manifest", func() error {
			return f.store.publishUpdateManifest(t.Context(), ticket, proof, original, updateLandHooks{})
		}},
		{"before_reference", func() error {
			return f.store.publishUpdateReference(t.Context(), ticket, proof, original, source, prep, landing, updateLandHooks{})
		}},
	} {
		if stage == publication.stage {
			inject()
			if !candidate && control {
				before, err := os.ReadFile(manifestPath)
				updateHoldCheck(t, err)
				if err := publication.run(); !errors.Is(err, controlErr) {
					t.Fatalf("publication returned %v, want %v", err, controlErr)
				}
				updateReapFileUnchanged(t, manifestPath, before)
				updateReapAbsent(t, refPath)
				return
			}
			// Re-establish the landing observation after damage. Publication
			// uses the proof's identities and the retained control file.
			proof, err = land(updateLandHooks{})
			if candidate {
				if proof != nil || !errors.Is(err, candidateErr) {
					t.Fatalf("landing returned %v, want %v", err, candidateErr)
				}
				updateReapAbsent(t, refPath)
				return
			}
			updateHoldCheck(t, err)
		}
		updateHoldCheck(t, publication.run())
	}
	if proof == nil || !proof.oldDiffers {
		t.Fatal("landing did not report the old database differed")
	}
	if got, err := f.store.readUpdateLandingNames(t.Context(), ticket, original, source, prep, landing); err != nil || got != updateNamesComplete {
		t.Fatalf("damaged old database stopped settlement: %v, %v", got, err)
	}
	dir, err := openUpdateLandDir(nil, next)
	updateHoldCheck(t, err)
	defer closeUpdateLandDirs([]*os.File{dir})
	digest, err := digestUpdateLandTree(t.Context(), dir)
	updateHoldCheck(t, err)
	if digest != ticket.NewInventory {
		t.Fatal("landing did not preserve the proved candidate")
	}
	checkMember(old)
}
