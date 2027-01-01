//go:build linux

package localcell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

func addUpdateCustodyArtifacts(t *testing.T, f *updateTicketFixture) {
	t.Helper()
	op := filepath.Dir(f.copyDir)
	settings := filepath.Join(op, updatePGConfigDir)
	updateHoldCheck(t, os.MkdirAll(filepath.Join(settings, updatePGSocketDir), 0o700))
	for _, name := range []string{updatePGMain, updatePGHBA, updatePGIdent} {
		updateHoldCheck(t, os.WriteFile(filepath.Join(settings, name), []byte("private"), 0o600))
	}
	bootstrap, _ := updatePGRoleName(updatePGBootstrap)
	updateHoldCheck(t, os.WriteFile(filepath.Join(settings, updatePGRecoveryHBA), []byte(updatePGAccessLine(bootstrap)), 0o600))
	args := f.store.updatePGCommand(f.gone.lastPG.Intent, f.candidate(), settings)
	line := args[0] + " \"" + strings.Join(args[1:], "\" \"") + "\"\n"
	updateHoldCheck(t, os.WriteFile(filepath.Join(f.candidate(), "postmaster.opts"), []byte(line), 0o600))
	updateHoldCheck(t, os.WriteFile(filepath.Join(op, "postgres.log"), []byte("private server stopped\n"), 0o600))

	credentials, err := os.ReadDir(filepath.Join(f.copyDir, "run", "credentials"))
	updateHoldCheck(t, err)
	if len(credentials) != 6 {
		t.Fatal("fixture needs six copied principal files")
	}
	for _, entry := range credentials {
		if !entry.Type().IsRegular() {
			t.Fatal("fixture is missing a copied principal file")
		}
	}
	bootstrapFile, err := os.Lstat(filepath.Join(f.copyDir, "run", "postgres.password"))
	updateHoldCheck(t, err)
	if !bootstrapFile.Mode().IsRegular() {
		t.Fatal("fixture is missing the copied bootstrap file")
	}
	members, err := os.ReadDir(settings)
	updateHoldCheck(t, err)
	if len(members) != 5 {
		t.Fatal("fixture needs all private settings and the socket directory")
	}
	log, err := os.Lstat(filepath.Join(op, "postgres.log"))
	updateHoldCheck(t, err)
	if !log.Mode().IsRegular() {
		t.Fatal("fixture is missing the private server log")
	}
}

type updateCustodyFixture struct {
	*updateTicketFixture
	settings, run, log, bootstrap, credentials, options string
}

func newUpdateCustodyFixture(t *testing.T, progress int) updateCustodyFixture {
	t.Helper()
	f := newUnsettledUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
	addUpdateCustodyArtifacts(t, f)
	if progress == 18 {
		f.progressWithDigest(t, 18, 18, update.Digest([]byte("committed landing record")))
	} else {
		f.progress(t, progress)
	}
	op := filepath.Dir(f.copyDir)
	run := filepath.Join(f.copyDir, "run")
	return updateCustodyFixture{
		updateTicketFixture: f,
		settings:            filepath.Join(op, updatePGConfigDir),
		run:                 run,
		log:                 filepath.Join(op, "postgres.log"),
		bootstrap:           filepath.Join(run, "postgres.password"),
		credentials:         filepath.Join(run, "credentials"),
		options:             filepath.Join(f.candidate(), "postmaster.opts"),
	}
}

func (f updateCustodyFixture) settle(t *testing.T) error {
	t.Helper()
	stop := updatePGStopResult{updateExitResult: updateExitResult{state: updatePGStopClean, allGone: f.gone}}
	return f.store.settleUpdateCustody(t.Context(), f.key, stop)
}

type updateCustodyTestMember struct {
	mode, links uint64
	device, ino uint64
	digest      string
}

func snapshotUpdateCustody(t *testing.T, paths ...string) map[string]updateCustodyTestMember {
	t.Helper()
	files := map[string]updateCustodyTestMember{}
	for _, root := range paths {
		walkErr := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
			if name == root && errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			var st unix.Stat_t
			if err := unix.Lstat(name, &st); err != nil {
				return err
			}
			member := updateCustodyTestMember{mode: uint64(st.Mode), links: uint64(st.Nlink), device: uint64(st.Dev), ino: st.Ino}
			if entry.Type().IsRegular() {
				raw, err := os.ReadFile(name)
				if err != nil {
					return err
				}
				member.digest = update.Digest(raw)
			}
			files[name] = member
			return nil
		})
		if walkErr != nil {
			t.Fatal("could not snapshot the custody fixture")
		}
	}
	return files
}

func (f updateCustodyFixture) refuseUntouched(t *testing.T, want error) {
	t.Helper()
	paths := []string{f.settings, f.run, f.log, f.candidate(), f.source()}
	before := snapshotUpdateCustody(t, paths...)
	err := f.settle(t)
	if !reflect.DeepEqual(before, snapshotUpdateCustody(t, paths...)) {
		t.Fatal("custody refusal changed private artifacts or a database before the first effect")
	}
	if err != want {
		t.Fatalf("custody refusal = %v, want %v", err, want)
	}
	if !updateProcessHolds(t.Context(), f.store) {
		t.Fatal("custody refusal ended the hold before the first effect")
	}
	f.missing(t)
}

func (f updateCustodyFixture) assertAbsent(t *testing.T) {
	t.Helper()
	for _, name := range []string{f.settings, f.run, f.log, f.options} {
		if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("successful settlement left a private artifact")
		}
	}
}

func TestUpdateCustodyFinalSQLFirst(t *testing.T) {
	for _, row := range []struct {
		name            string
		final, replaced bool
		want            error
	}{
		{"absent", false, false, errUpdateTicketEvidence},
		{"substituted_pair", true, true, errUpdateCustody},
		{"absent_with_substituted_target", false, true, errUpdateCustody},
		{"absent_with_missing_target", false, false, errUpdateCustody},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateCustodyFixture(t, 17)
			if !row.final {
				updateHoldCheck(t, os.Remove(f.finalPath()))
			}
			if row.replaced {
				target := f.target
				target.Reading.ProofOID++
				writeUpdateTicketEvidence(t, f.targetPath(), target)
				if row.final {
					final := updateSQLStoreFinal(t, target)
					writeUpdateTicketEvidence(t, f.finalPath(), final)
					if got, err := f.store.readUpdateFinalSQL(t.Context(), f.key, f.target.Start.Attempt); err != nil || got != final {
						t.Fatal("fixture did not establish a valid replacement SQL pair")
					}
				} else if got, err := f.store.readUpdateSQL(t.Context(), f.key, update.SQLStart{}, false); err != nil || got != target {
					t.Fatal("fixture did not establish a valid replacement SQL target")
				}
			}
			if row.name == "absent_with_missing_target" {
				updateHoldCheck(t, os.Remove(f.targetPath()))
			}
			f.refuseUntouched(t, row.want)
		})
	}
}

func TestUpdateCustodyProofAdmission(t *testing.T) {
	for _, row := range []struct {
		name     string
		progress int
		want     error
		edit     func(*testing.T, updateCustodyFixture)
	}{
		{"new_intent", 17, errUpdateCustody, func(t *testing.T, f updateCustodyFixture) {
			next := f.target.Start
			next.Attempt = "attempt_zzzzzzzzzzzzzzzz"
			updateHoldCheck(t, f.store.beginUpdatePermit(t.Context(), f.permitIntent(t, next, 2)))
			if _, err := f.store.readUpdateFinalSQL(t.Context(), f.key, f.target.Start.Attempt); err != nil {
				t.Fatal("last permitted attempt must still have exact SQL evidence")
			}
		}},
		{"complete_16", 16, errUpdateCustody, nil},
		{"complete_18", 18, errUpdateCustody, nil},
		{"substituted_inventory", 17, errUpdateCustody, func(t *testing.T, f updateCustodyFixture) {
			dir, err := openUpdateLandDir(nil, f.copyDir)
			updateHoldCheck(t, err)
			defer func() { updateHoldCheck(t, dir.Close()) }()
			c := updateCopySession{ctx: t.Context(), key: f.key, prep: f.preparation, dir: dir, witness: f.witness}
			inv, _, _, err := c.readCopyInventory()
			updateHoldCheck(t, err)
			changed, err := os.ReadFile(f.bootstrap)
			updateHoldCheck(t, err)
			changed[0] ^= 1
			updateHoldCheck(t, os.WriteFile(f.bootstrap, changed, 0o600))
			index := slices.IndexFunc(inv.Entries, func(e checkpointInventoryEntry) bool { return e.Path == "run/postgres.password" })
			if index < 0 {
				t.Fatal("fixture inventory lacks the replaced credential")
			}
			inv.Entries[index].SHA256 = update.Digest(changed)
			raw := append(updateEvidenceTestJSON(t, inv), '\n')
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, checkpointInventoryName), raw, 0o600))
			_, _, _, err = c.readCopyInventory()
			updateHoldCheck(t, err)
		}},
		{"missing_inventory", 17, errUpdateCustody, func(t *testing.T, f updateCustodyFixture) {
			updateHoldCheck(t, os.Remove(filepath.Join(f.copyDir, checkpointInventoryName)))
		}},
		{"short_inventory", 17, errUpdateCustody, func(t *testing.T, f updateCustodyFixture) {
			updateHoldCheck(t, os.Truncate(filepath.Join(f.copyDir, checkpointInventoryName), 13))
		}},
		{"missing_inventory_after_run_removed", 17, errUpdateCustody, func(t *testing.T, f updateCustodyFixture) {
			updateHoldCheck(t, os.RemoveAll(f.run))
			updateHoldCheck(t, os.Remove(filepath.Join(f.copyDir, checkpointInventoryName)))
		}},
		{"short_inventory_after_run_removed", 17, errUpdateCustody, func(t *testing.T, f updateCustodyFixture) {
			updateHoldCheck(t, os.RemoveAll(f.run))
			updateHoldCheck(t, os.Truncate(filepath.Join(f.copyDir, checkpointInventoryName), 13))
		}},
		{"missing_cold_source", 17, errUpdateTicketHeld, func(_ *testing.T, f updateCustodyFixture) {
			f.store.cold = nil
		}},
		{"nil_departure", 17, errUpdateCustody, func(_ *testing.T, f updateCustodyFixture) {
			f.gone = nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateCustodyFixture(t, row.progress)
			if row.edit != nil {
				row.edit(t, f)
			}
			f.refuseUntouched(t, row.want)
		})
	}
}

func TestUpdateCustodyLookBeforeSettings(t *testing.T) {
	for _, row := range []struct{ name, member, fault string }{
		{"credential_same_size", "bootstrap", "changed"},
		{"credential_other_size", "bootstrap", "longer"},
		{"credential_mode", "bootstrap", "mode"},
		{"credential_link", "bootstrap", "hardlink"},
		{"credential_symlink", "bootstrap", "symlink"},
		{"credential_directory", "bootstrap", "directory"},
		{"extra_in_run", "run", "extra"},
		{"extra_in_credentials", "credentials", "extra"},
		{"run_file", "run", "file"},
		{"log_link", "log", "hardlink"},
		{"log_directory", "log", "directory"},
		{"log_symlink", "log", "symlink"},
		{"log_mode", "log", "mode"},
		{"log_limit", "log", "limit"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateCustodyFixture(t, 17)
			path := map[string]string{"bootstrap": f.bootstrap, "run": f.run, "credentials": f.credentials, "log": f.log}[row.member]
			saved := filepath.Join(filepath.Dir(f.copyDir), "fault-saved")
			var restore func()
			switch row.fault {
			case "changed", "longer", "limit":
				original, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				changed := slices.Clone(original)
				switch row.fault {
				case "changed":
					changed[0] ^= 1
				case "longer":
					changed = append(changed, 'x')
				case "limit":
					changed = make([]byte, updateProcessLogLimit+1)
				}
				updateHoldCheck(t, os.WriteFile(path, changed, 0o600))
				restore = func() { updateHoldCheck(t, os.WriteFile(path, original, 0o600)) }
			case "mode":
				updateHoldCheck(t, os.Chmod(path, 0o640))
				restore = func() { updateHoldCheck(t, os.Chmod(path, 0o600)) }
			case "hardlink":
				updateHoldCheck(t, os.Link(path, saved))
				restore = func() { updateHoldCheck(t, os.Remove(saved)) }
			case "extra":
				extra := filepath.Join(path, "extra")
				updateHoldCheck(t, os.WriteFile(extra, []byte("foreign"), 0o600))
				restore = func() { updateHoldCheck(t, os.Remove(extra)) }
			default:
				updateHoldCheck(t, os.Rename(path, saved))
				switch row.fault {
				case "symlink":
					updateHoldCheck(t, os.Symlink(saved, path))
				case "directory":
					updateHoldCheck(t, os.Mkdir(path, 0o700))
				case "file":
					updateHoldCheck(t, os.WriteFile(path, nil, 0o600))
				}
				restore = func() {
					updateHoldCheck(t, os.Remove(path))
					updateHoldCheck(t, os.Rename(saved, path))
				}
			}
			f.refuseUntouched(t, errUpdateCustody)
			restore()
			updateHoldCheck(t, f.settle(t))
			f.assertAbsent(t)
		})
	}
}

func TestUpdateCustodyPartialArtifacts(t *testing.T) {
	for _, row := range []string{"bootstrap_only", "one_principal", "empty_directories", "no_run", "no_log", "no_settings", "nothing"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateCustodyFixture(t, 17)
			switch row {
			case "bootstrap_only":
				updateHoldCheck(t, os.RemoveAll(f.credentials))
			case "one_principal", "empty_directories":
				updateHoldCheck(t, os.Remove(f.bootstrap))
				entries, err := os.ReadDir(f.credentials)
				updateHoldCheck(t, err)
				if row == "one_principal" {
					entries = entries[1:]
				}
				for _, member := range entries {
					updateHoldCheck(t, os.Remove(filepath.Join(f.credentials, member.Name())))
				}
			case "no_run":
				updateHoldCheck(t, os.RemoveAll(f.run))
			case "no_log":
				updateHoldCheck(t, os.Remove(f.log))
			case "no_settings", "nothing":
				// An absent settings directory proves that its options were removed first.
				updateHoldCheck(t, os.Remove(f.options))
				updateHoldCheck(t, os.RemoveAll(f.settings))
				if row == "nothing" {
					updateHoldCheck(t, os.RemoveAll(f.run))
					updateHoldCheck(t, os.Remove(f.log))
				}
			}
			updateHoldCheck(t, f.settle(t))
			f.assertAbsent(t)
		})
	}
}

func withUpdateCustodyTestEffect(t *testing.T, seam func(string, func() error) error) func() {
	t.Helper()
	prior := updateCustodyEffect
	updateCustodyEffect = seam
	restore := func() { updateCustodyEffect = prior }
	t.Cleanup(restore)
	return restore
}

func TestUpdateCustodyLogMayGrow(t *testing.T) {
	f := newUpdateCustodyFixture(t, 17)
	grew := false
	withUpdateCustodyTestEffect(t, func(site string, apply func() error) error {
		if site == "log-unlink" {
			log, err := os.OpenFile(f.log, os.O_WRONLY|os.O_APPEND, 0)
			updateHoldCheck(t, err)
			_, err = log.WriteString("server drain\n")
			updateHoldCheck(t, err)
			updateHoldCheck(t, log.Close())
			grew = true
		}
		return apply()
	})
	if err := f.settle(t); !grew || err != nil {
		t.Fatalf("stopped server log growth prevented its removal: %v", err)
	}
	f.assertAbsent(t)
}

func TestUpdateCustodyCuts(t *testing.T) {
	cut := errors.New("interrupted custody settlement")
	for _, row := range []struct {
		site       string
		occurrence int
	}{
		{"settings", 1},
		{"credential-unlink", 1}, {"credential-unlink", 4}, {"credential-unlink", 7},
		{"credentials-rmdir", 1}, {"run-rmdir", 1}, {"copy-sync", 1}, {"log-unlink", 1}, {"operation-sync", 1},
	} {
		for _, phase := range []string{"before", "after"} {
			t.Run(fmt.Sprintf("%s_%d_%s", row.site, row.occurrence, phase), func(t *testing.T) {
				f := newUpdateCustodyFixture(t, 17)
				hit := false
				seen := 0
				restore := withUpdateCustodyTestEffect(t, func(site string, apply func() error) error {
					if site == row.site {
						seen++
						if seen == row.occurrence {
							if phase == "after" {
								updateHoldCheck(t, apply())
							}
							hit = true
							return cut
						}
					}
					return apply()
				})
				if err := f.settle(t); !hit || err != errUpdateCustody {
					t.Fatalf("cut must reach its effect and return custody refusal, got %v", err)
				}
				restore()
				if err := f.settle(t); err != errUpdateTicketHeld {
					t.Fatalf("interrupted holder could settle again: %v", err)
				}
				f.missing(t)
				f.fresh(t)
				updateHoldCheck(t, f.settle(t))
				f.assertAbsent(t)
				f.ready(t)
			})
		}
	}
}

func TestUpdateCustodySettingsRefusalEndsHold(t *testing.T) {
	for _, row := range []string{"foreign_settings", "dirty_stop", "abort_proof", "missing_candidate"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateCustodyFixture(t, 17)
			stop := updatePGStopResult{updateExitResult: updateExitResult{state: updatePGStopClean, allGone: f.gone}}
			switch row {
			case "foreign_settings":
				updateHoldCheck(t, os.WriteFile(filepath.Join(f.settings, "foreign"), nil, 0o600))
			case "dirty_stop":
				stop.state = updatePGStopDirty
			case "abort_proof":
				f.gone.reason = updateExitAbort
			case "missing_candidate":
				updateHoldCheck(t, os.Rename(f.candidate(), f.candidate()+"-away"))
			}
			paths := []string{f.settings, f.run, f.log, f.candidate(), f.candidate() + "-away", f.source()}
			before := snapshotUpdateCustody(t, paths...)
			err := f.store.settleUpdateCustody(t.Context(), f.key, stop)
			if !reflect.DeepEqual(before, snapshotUpdateCustody(t, paths...)) {
				t.Fatal("settings refusal changed private artifacts or a database")
			}
			if err != errUpdateCustody {
				t.Fatalf("settings refusal = %v, want %v", err, errUpdateCustody)
			}
			if err := f.settle(t); err != errUpdateTicketHeld {
				t.Fatalf("settings refusal left a writable hold: %v", err)
			}
		})
	}
}

func TestUpdateCustodySyncs(t *testing.T) {
	f := newUpdateCustodyFixture(t, 17)
	var sites []string
	withUpdateCustodyTestEffect(t, func(site string, apply func() error) error {
		sites = append(sites, site)
		switch site {
		case "copy-sync":
			if _, err := os.Lstat(f.run); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("copy sync preceded removal of the credential directories")
			}
		case "operation-sync":
			if _, err := os.Lstat(f.log); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("operation sync preceded removal of the log")
			}
		}
		return apply()
	})
	updateHoldCheck(t, f.settle(t))
	want := []string{
		"settings", "credential-unlink", "credential-unlink", "credential-unlink",
		"credential-unlink", "credential-unlink", "credential-unlink", "credentials-rmdir",
		"credential-unlink", "run-rmdir", "copy-sync", "log-unlink", "operation-sync",
	}
	if !slices.Equal(sites, want) {
		t.Fatalf("effect order = %v, want %v", sites, want)
	}
	sites = nil
	updateHoldCheck(t, f.settle(t))
	if !slices.Equal(sites, []string{"settings", "copy-sync", "operation-sync"}) {
		t.Fatalf("absent names still need both syncs, saw %v", sites)
	}
}

func TestUpdateCustodyUnlinkIdentity(t *testing.T) {
	for _, row := range []string{"credential_replaced", "log_replaced", "run_rebound", "credentials_rebound", "hold_lost"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateCustodyFixture(t, 17)
			var asserted []string
			lost := false
			f.store.installation = updateStoreTestInstallation(func(ctx context.Context, _ string) error {
				if lost {
					return errUpdateStoreScope
				}
				return ctx.Err()
			})
			seen := 0
			withUpdateCustodyTestEffect(t, func(site string, apply func() error) error {
				if site == "credential-unlink" {
					seen++
				}
				switch {
				case row == "log_replaced" && site == "log-unlink":
					replaceUpdateCustodyFile(t, f.log)
					asserted = []string{f.log}
				case row == "credential_replaced" && site == "credential-unlink" && seen == 7:
					replaceUpdateCustodyFile(t, f.bootstrap)
					asserted = []string{f.bootstrap}
				case row == "run_rebound" && site == "credential-unlink" && seen == 7:
					away := filepath.Join(filepath.Dir(f.copyDir), "run-away")
					updateHoldCheck(t, os.Rename(f.run, away))
					updateHoldCheck(t, os.Mkdir(f.run, 0o700))
					asserted = []string{filepath.Join(away, "postgres.password")}
				case row == "credentials_rebound" && site == "credential-unlink" && seen == 1:
					away := filepath.Join(filepath.Dir(f.copyDir), "credentials-away")
					updateHoldCheck(t, os.Rename(f.credentials, away))
					updateHoldCheck(t, os.Mkdir(f.credentials, 0o700))
					entries, err := os.ReadDir(away)
					updateHoldCheck(t, err)
					for _, entry := range entries {
						asserted = append(asserted, filepath.Join(away, entry.Name()))
					}
				case row == "hold_lost" && site == "credential-unlink" && seen == 7:
					lost = true
					asserted = []string{f.bootstrap}
				}
				return apply()
			})
			want := error(errUpdateCustody)
			if row == "hold_lost" {
				want = errUpdateTicketHeld
			}
			err := f.settle(t)
			if len(asserted) == 0 {
				t.Fatal("fixture did not change the selected identity at its unlink")
			}
			for _, path := range asserted {
				if _, err := os.Lstat(path); err != nil {
					t.Fatal("the unlink removed a file after the identity or hold changed")
				}
			}
			if err != want {
				t.Fatalf("unlink with changed identity or hold = %v, want %v", err, want)
			}
		})
	}
}

func replaceUpdateCustodyFile(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	// Keep the old inode until after the new file has been allocated.
	saved := filepath.Join(filepath.Dir(path), "file-away")
	updateHoldCheck(t, os.Rename(path, saved))
	updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
	updateHoldCheck(t, os.Remove(saved))
}

func TestUpdateCustodyLastRead(t *testing.T) {
	for _, row := range []string{"settings", "run", "log"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateCustodyFixture(t, 17)
			restored := false
			withUpdateCustodyTestEffect(t, func(site string, apply func() error) error {
				if err := apply(); err != nil {
					return err
				}
				if site == "operation-sync" {
					switch row {
					case "settings":
						updateHoldCheck(t, os.Mkdir(f.settings, 0o700))
					case "run":
						updateHoldCheck(t, os.Mkdir(f.run, 0o700))
					case "log":
						updateHoldCheck(t, os.WriteFile(f.log, nil, 0o600))
					}
					restored = true
				}
				return nil
			})
			if err := f.settle(t); !restored || err != errUpdateCustody {
				t.Fatalf("settlement accepted a name reappearing after the last sync: %v", err)
			}
		})
	}
}

func TestReadUpdateCustody(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("an ordinary user is required to prove a directory search failure")
	}
	for _, row := range []string{"absent", "settings", "log", "run", "search_denied"} {
		t.Run(row, func(t *testing.T) {
			op := t.TempDir()
			copyPath := filepath.Join(op, "copy")
			updateHoldCheck(t, os.Mkdir(copyPath, 0o700))
			parent, err := os.Open(op)
			updateHoldCheck(t, err)
			defer func() { updateHoldCheck(t, parent.Close()) }()
			copyDir, err := os.Open(copyPath)
			updateHoldCheck(t, err)
			defer func() { updateHoldCheck(t, copyDir.Close()) }()
			switch row {
			case "settings":
				updateHoldCheck(t, os.Mkdir(filepath.Join(op, updatePGConfigDir), 0o700))
			case "log":
				updateHoldCheck(t, os.WriteFile(filepath.Join(op, "postgres.log"), nil, 0o600))
			case "run":
				updateHoldCheck(t, os.Mkdir(filepath.Join(copyPath, "run"), 0o700))
			case "search_denied":
				updateHoldCheck(t, os.Chmod(copyPath, 0o600))
				defer func() { updateHoldCheck(t, os.Chmod(copyPath, 0o700)) }()
			}
			absent, err := readUpdateCustody(parent, copyDir)
			if row == "search_denied" {
				if err == nil || absent {
					t.Fatal("custody reader treated failed directory search as absence")
				}
			} else if absent != (row == "absent") || err != nil {
				t.Fatalf("custody absence = %t, error = %v", absent, err)
			}
		})
	}
}

func TestUpdateCustodyDoesNotCompareOldDatabase(t *testing.T) {
	f := newUpdateCustodyFixture(t, 17)
	relation := filepath.Join(f.source(), "base", "100")
	updateHoldCheck(t, os.WriteFile(relation, []byte("old database changed after commitment"), 0o600))
	before := snapshotUpdateCustody(t, relation)
	if err := f.settle(t); err != nil {
		t.Fatalf("old database change blocked private custody settlement: %v", err)
	}
	if !reflect.DeepEqual(before, snapshotUpdateCustody(t, relation)) {
		t.Fatal("custody settlement touched the changed old relation")
	}
	ticket := f.ready(t)
	if ticket.OldState != update.MoveSourceDiffers || ticket.OldInventory != "" {
		t.Fatal("ticket did not report that the old database differs")
	}
}

func TestUpdateCustodyRetainedRecords(t *testing.T) {
	f := newUpdateCustodyFixture(t, 17)
	op := filepath.Dir(f.copyDir)
	paths := []string{
		filepath.Join(f.copyDir, "manifest.json"), filepath.Join(f.copyDir, checkpointInventoryName),
		filepath.Join(f.copyDir, checkpointWitnessName), filepath.Join(op, updatePreparationName), filepath.Join(op, updatePlanName),
		filepath.Join(op, "permits"), f.targetPath(), f.finalPath(), f.source(), f.candidate(),
	}
	before := snapshotUpdateCustody(t, paths...)
	delete(before, f.options)
	updateHoldCheck(t, f.settle(t))
	if !reflect.DeepEqual(before, snapshotUpdateCustody(t, paths...)) {
		t.Fatal("settlement removed or changed retained files or replaced an inode")
	}
	f.assertAbsent(t)

	dir, err := openUpdateLandDir(nil, f.copyDir)
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, dir.Close()) }()
	c := updateCopySession{ctx: t.Context(), key: f.key, prep: f.preparation, dir: dir}
	inv, _, _, err := c.readCopyInventory()
	updateHoldCheck(t, err)
	manifest, err := c.readCopyManifest(inv)
	updateHoldCheck(t, err)
	if update.Digest(manifest) != before[filepath.Join(f.copyDir, "manifest.json")].digest {
		t.Fatal("retained manifest did not verify against the original inventory")
	}
}

func TestUpdatePGStopAfterCustodySettingsRemoved(t *testing.T) {
	f := newUpdateCustodyFixture(t, 17)
	script := filepath.Join(f.store.cell.cfg.Binaries.PostgresDir, "pg_controldata")
	control, err := os.ReadFile(script)
	updateHoldCheck(t, err)
	control = append(control, "printf '%s\\n' 'max_connections setting: 10' 'max_worker_processes setting: 1' 'max_wal_senders setting: 0' 'max_prepared_xacts setting: 0' 'max_locks_per_xact setting: 64'\n"...)
	updateHoldCheck(t, os.WriteFile(script, control, 0o700))
	updateHoldCheck(t, f.settle(t))
	f.assertAbsent(t)
	f.fresh(t)
	if got := f.store.readStoppedUpdatePostgres(t.Context(), f.permitScope(), f.gone.postgres); got != updatePGStopClean {
		t.Fatalf("new holder read stopped PostgreSQL without settings as %v, want clean stop", got)
	}
}
