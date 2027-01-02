package localcell

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

func updateSQLHistoryFinal(t *testing.T, target update.SQLEvidence, attempt string) update.SQLEvidence {
	t.Helper()
	final := updateSQLStoreFinal(t, target)
	final.Start = update.SQLStart{Attempt: attempt, PID: 71, Birth: target.Start.Birth + "7", Started: target.Start.Started + 1000000}
	final.Reading.Backend = 72
	return final
}

func updateSQLHistoryPath(s updateStore, key updateTxnKey, attempt string) string {
	return s.cell.path("journal", "updates", key.operation, "sql-final-"+attempt+".json")
}

func assertUpdateFinalSQLOther(t *testing.T, s updateStore, key updateTxnKey, attempt string) {
	t.Helper()
	if got, err := s.readUpdateFinalSQL(t.Context(), key, attempt); err == nil || errors.Is(err, os.ErrNotExist) || got != (update.SQLEvidence{}) {
		t.Fatal("historical reader treated unknown evidence as exact or absent")
	}
}

func TestUpdateFinalSQLOnlyReadsSelectedAttempt(t *testing.T) {
	s, p, key, target := updateSQLStoreFixture(t)
	live := func() bool { return true }
	updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, target, live))
	first := updateSQLStoreFinal(t, target)
	updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, first, live))
	last := updateSQLHistoryFinal(t, target, "attempt_2222222222222222")
	addUpdateSQLStorePermit(t, s, p, last.Start, updatePGPermitRole(true), 2)
	lastPath := updateSQLHistoryPath(s, key, last.Start.Attempt)
	pending := filepath.Join(filepath.Dir(lastPath), ".pending-"+filepath.Base(lastPath))
	lastRaw, err := last.Bytes()
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(pending, lastRaw, 0o600))
	t.Run("missing", func(t *testing.T) {
		if got, err := s.readUpdateFinalSQL(t.Context(), key, last.Start.Attempt); !errors.Is(err, os.ErrNotExist) || got != (update.SQLEvidence{}) {
			t.Fatal("missing selected final was not absent with an earlier final and a pending record")
		}
	})
	updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, last, live))
	updateHoldCheck(t, os.WriteFile(updateSQLHistoryPath(s, key, first.Start.Attempt), []byte("damaged earlier final"), 0o600))
	t.Run("damaged_earlier", func(t *testing.T) {
		if got, err := s.readUpdateFinalSQL(t.Context(), key, last.Start.Attempt); err != nil || got != last {
			t.Fatal("selected exact final was unavailable beside a damaged earlier final")
		}
	})
}

func TestUpdateFinalSQLRefusesUnprovedOperationOrPermit(t *testing.T) {
	for _, presence := range []string{"absent", "present"} {
		for _, fault := range []string{"preparation", "directory", "hold", "permission", "role"} {
			t.Run(presence+"/"+fault, func(t *testing.T) {
				s, p, key, target := updateSQLStoreFixture(t)
				updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, target, func() bool { return true }))
				final := updateSQLHistoryFinal(t, target, "attempt_bbbbbbbbbbbbbbbb")
				if fault == "role" {
					addUpdateSQLStorePermit(t, s, p, final.Start, "migrator", 0)
				} else {
					addUpdateSQLStorePermit(t, s, p, final.Start, updatePGPermitRole(true), 2)
				}
				path := updateSQLHistoryPath(s, key, final.Start.Attempt)
				if presence == "present" {
					raw, err := final.Bytes()
					updateHoldCheck(t, err)
					updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
				}
				dir := filepath.Dir(path)
				var checks int
				switch fault {
				case "preparation":
					updateHoldCheck(t, os.Remove(filepath.Join(dir, updatePreparationName)))
				case "permission":
					updateHoldCheck(t, os.Remove(filepath.Join(dir, "permits", final.Start.Attempt, "permission.json")))
				case "directory", "hold":
					original := s.installation
					s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
						checks++
						if checks == 2 {
							if fault == "hold" {
								return errUpdateStoreScope
							}
							updateHoldCheck(t, os.Rename(dir, dir+".before"))
							updateHoldCheck(t, os.Mkdir(dir, 0o700))
						}
						return original.RevalidateInstallation(ctx, root)
					})
				}
				assertUpdateFinalSQLOther(t, s, key, final.Start.Attempt)
				if (fault == "directory" || fault == "hold") && checks < 2 {
					t.Fatal("fault did not reach the held read")
				}
			})
		}
	}
}

func TestUpdateFinalSQLRefusesWrongRecord(t *testing.T) {
	s, p, key, target := updateSQLStoreFixture(t)
	updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, target, func() bool { return true }))
	final := updateSQLHistoryFinal(t, target, "attempt_bbbbbbbbbbbbbbbb")
	other := updateSQLHistoryFinal(t, target, "attempt_cccccccccccccccc")
	addUpdateSQLStorePermit(t, s, p, final.Start, updatePGPermitRole(true), 2)
	addUpdateSQLStorePermit(t, s, p, other.Start, updatePGPermitRole(true), 3)
	if final.Start.PID == target.Start.PID || final.Start.Birth == target.Start.Birth ||
		final.Start.PID != other.Start.PID || final.Start.Birth != other.Start.Birth || !other.Follows(target) {
		t.Fatal("alternate attempt fixture does not isolate the attempt")
	}
	path := updateSQLHistoryPath(s, key, final.Start.Attempt)
	for _, row := range []struct {
		name string
		edit func(*update.SQLEvidence)
	}{
		{"attempt", func(e *update.SQLEvidence) { *e = other }},
		{"pid", func(e *update.SQLEvidence) { e.Start.PID += 2 }},
		{"birth", func(e *update.SQLEvidence) { e.Start.Birth += "1" }},
		{"predecessor", func(e *update.SQLEvidence) { e.Previous = target.Previous }},
	} {
		t.Run(row.name, func(t *testing.T) {
			bad := final
			row.edit(&bad)
			raw, err := bad.Bytes()
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
			assertUpdateFinalSQLOther(t, s, key, final.Start.Attempt)
		})
	}
	t.Run("start_time", func(t *testing.T) {
		raw, err := final.Bytes()
		updateHoldCheck(t, err)
		invalid := bytes.Replace(raw, []byte(`"Started":`+strconv.FormatInt(final.Start.Started, 10)), []byte(`"Started":0`), 1)
		if bytes.Equal(raw, invalid) {
			t.Fatal("invalid time fixture did not change the record")
		}
		updateHoldCheck(t, os.WriteFile(path, invalid, 0o600))
		assertUpdateFinalSQLOther(t, s, key, final.Start.Attempt)
	})
	t.Run("unreadable", func(t *testing.T) {
		updateHoldCheck(t, os.Remove(path))
		updateHoldCheck(t, os.Symlink("missing", path))
		assertUpdateFinalSQLOther(t, s, key, final.Start.Attempt)
	})
	t.Run("invalid_attempt", func(t *testing.T) {
		assertUpdateFinalSQLOther(t, s, key, "../invalid")
	})
}

func TestUpdateFinalSQLRereadsSettledLeaf(t *testing.T) {
	for _, presence := range []string{"absent", "present"} {
		t.Run(presence, func(t *testing.T) {
			s, _, key, target := updateSQLStoreFixture(t)
			live := func() bool { return true }
			updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, target, live))
			final := updateSQLStoreFinal(t, target)
			if presence == "present" {
				updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, final, live))
			}
			changed := final
			changed.Reading.Backend++
			raw, err := changed.Bytes()
			updateHoldCheck(t, err)
			if !changed.Follows(target) {
				t.Fatal("settlement fixture changed more than the exact bytes")
			}
			original := s.installation
			var checks int
			s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
				checks++
				if checks == 2 {
					updateHoldCheck(t, os.WriteFile(updateSQLHistoryPath(s, key, final.Start.Attempt), raw, 0o600))
				}
				return original.RevalidateInstallation(ctx, root)
			})
			assertUpdateFinalSQLOther(t, s, key, final.Start.Attempt)
			if checks < 2 {
				t.Fatal("changed record did not reach the reread")
			}
		})
	}
}

func TestUpdateFinalSQLDirectorySyncEndsHold(t *testing.T) {
	for _, presence := range []string{"absent", "present"} {
		t.Run(presence, func(t *testing.T) {
			s, _, key, target := updateSQLStoreFixture(t)
			live := func() bool { return true }
			updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, target, live))
			final := updateSQLStoreFinal(t, target)
			if presence == "present" {
				updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, final, live))
			}
			dir := filepath.Dir(updateSQLHistoryPath(s, key, final.Start.Attempt))
			before := updateHoldTree(t, s.cell)
			original := syncFile
			t.Cleanup(func() { syncFile = original })
			syncs := 0
			syncFile = func(f *os.File) error {
				if !sameUpdatePGDir(f, dir) {
					return original(f)
				}
				syncs++
				return errors.New("operation directory sync failed")
			}
			if got, err := s.readUpdateFinalSQL(t.Context(), key, final.Start.Attempt); err != errUpdateStoreRecord || got != (update.SQLEvidence{}) || syncs != 1 {
				t.Fatal("historical reader accepted an unsettled operation directory")
			}
			syncFile = original
			if s.checkUpdateStore(t.Context()) {
				t.Fatal("failed operation directory sync left the hold usable")
			}
			updateHoldUnchanged(t, s.cell, before)
		})
	}
}

func TestUpdateSQLRecordMarkerAndPrincipals(t *testing.T) {
	type evidenceMember struct {
		name string
		edit func(*update.SQLEvidence, updatePermitScope)
	}
	members := []evidenceMember{
		{"marker", func(e *update.SQLEvidence, scope updatePermitScope) {
			scope.Operation = "update_bbbbbbbbbbbbbbbb"
			e.Reading.Marker = updateSQLMarker(scope)
		}},
	}
	for i := range [8]int{} {
		members = append(members, evidenceMember{"principal_" + strconv.Itoa(i+1),
			func(e *update.SQLEvidence, _ updatePermitScope) { e.Reading.Principals[i] ^= 1 }})
	}
	for _, kind := range []string{"target", "final"} {
		for _, access := range []string{"write", "read"} {
			for _, member := range members {
				t.Run(kind+"/"+access+"/"+member.name, func(t *testing.T) {
					s, p, key, target := updateSQLStoreFixture(t)
					member.edit(&target, updatePermitScope{key.installation, key.operation, key.generation, p.Data})
					targetRaw, err := target.Bytes()
					updateHoldCheck(t, err)
					targetPath := s.cell.path("journal", "updates", key.operation, updateSQLTargetName)
					record, path := target, targetPath
					if kind == "final" {
						updateHoldCheck(t, os.WriteFile(targetPath, targetRaw, 0o600))
						record = updateSQLStoreFinal(t, target)
						if !record.Follows(target) {
							t.Fatal("fixture did not follow the exact modified target")
						}
						path = updateSQLHistoryPath(s, key, record.Start.Attempt)
					}
					raw, err := record.Bytes()
					updateHoldCheck(t, err)
					if access == "write" {
						if err := s.publishUpdateSQL(t.Context(), key, record, func() bool { return true }); err != errUpdateStoreRecord {
							t.Fatal("writer accepted an unbound marker or principal")
						}
						if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
							t.Fatal("writer created an unbound evidence record")
						}
					} else {
						updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
						if kind == "final" {
							assertUpdateFinalSQLOther(t, s, key, record.Start.Attempt)
						} else if got, err := s.readUpdateSQL(t.Context(), key, record.Start, false); err != errUpdateStoreRecord || got != (update.SQLEvidence{}) {
							t.Fatal("target reader accepted an unbound marker or principal")
						}
					}
				})
			}
		}
	}
}

func TestUpdateSQLNoProofFromDeniedOrEmptyResult(t *testing.T) {
	checks := updateSQLWireCatalogChecks(t)
	for _, answer := range []string{"error", "empty"} {
		t.Run(answer, func(t *testing.T) {
			seen, err := observeUpdateSQLWire(t, checks, 0, updateSQLRead, answer)
			checkUpdateSQLWireRefusal(t, seen, err)
		})
	}
}
