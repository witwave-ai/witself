//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

func completeUpdateWitnessFixture(t *testing.T, edit ...func(*updatePreparationInput)) updateCopyTestFixture {
	t.Helper()
	f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking, edit...)
	updateHoldCheck(t, f.store.copyUpdateCold(t.Context(), f.key, f.witness))
	f.expect(t, updateCopyComplete)
	return f
}

func publishUpdateWitnessFixture(t *testing.T, f updateCopyTestFixture) []byte {
	t.Helper()
	digest, err := f.store.publishUpdateCopyWitness(t.Context(), f.key, f.witness)
	updateHoldCheck(t, err)
	raw, err := os.ReadFile(filepath.Join(f.copyDir, checkpointWitnessName))
	updateHoldCheck(t, err)
	if update.Digest(raw) != digest {
		t.Fatal("published digest does not bind the stored witness bytes")
	}
	f.expect(t, updateCopyWitnessed)
	return raw
}

func assertUpdateWitnessRefused(t *testing.T, f updateCopyTestFixture) {
	t.Helper()
	digest, err := f.store.publishUpdateCopyWitness(t.Context(), f.key, f.witness)
	if err == nil || digest != "" {
		t.Fatal("independent witness publication accepted different evidence")
	}
	for _, name := range []string{checkpointWitnessName, updateCopyPendingWitness} {
		if _, err := os.Lstat(filepath.Join(f.copyDir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("refused evidence acquired a witness file")
		}
	}
}

func TestUpdateCopyWitnessCustody(t *testing.T) {
	f := completeUpdateWitnessFixture(t)
	dir := f.store.cell.path("journal", "updates", f.key.operation)
	prep, plan, err := f.store.readUpdatePreparationSet(t.Context(), dir)
	updateHoldCheck(t, err)
	journal, err := os.ReadFile(filepath.Join(dir, updateOldJournalName))
	updateHoldCheck(t, err)
	plan.Custody = update.CustodyIdentifier(prep.Initial.Scope.InstallationID, prep.OperationID,
		uint64(prep.Initial.Counter), update.Digest([]byte("another stopped source")))
	bindUpdatePlanFixture(t, &prep, plan, journal)
	planned, err := plan.updatePlanBytes(journal)
	updateHoldCheck(t, err)
	prepared, err := f.store.updatePreparationBytes(prep)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(filepath.Join(dir, updatePlanName), planned, 0o600))
	updateHoldCheck(t, os.WriteFile(filepath.Join(dir, updatePreparationName), prepared, 0o600))
	assertUpdateWitnessRefused(t, f)
}

func TestUpdateCopyWitnessReopens(t *testing.T) {
	f := completeUpdateWitnessFixture(t)
	f.fresh(t)
	planless := f
	planless.witness.plan = nil
	assertUpdateWitnessRefused(t, planless)
	publishUpdateWitnessFixture(t, f)
	f.fresh(t)
	independent := f.witness
	independent.plan = nil
	store, err := f.store.underUpdateColdSource(f.witness.initial.source)
	updateHoldCheck(t, err)
	rebuilt, err := store.rebuildUpdateCopyPlan(t.Context(), f.key)
	updateHoldCheck(t, err)
	seen, err := store.readUpdateCopy(t.Context(), f.key, rebuilt)
	if err != nil || seen.phase != updateCopyWitnessed {
		t.Fatal("the witnessed-copy reader could not use a rebuilt plan")
	}
	updateHoldCheck(t, f.store.verifyUpdateCopyBytes(t.Context(), f.key, independent))
}

func TestUpdateCopyWitnessRecord(t *testing.T) {
	f := completeUpdateWitnessFixture(t)
	raw := publishUpdateWitnessFixture(t, f)
	f.fresh(t)
	f.expect(t, updateCopyWitnessed)
	updateHoldCheck(t, f.store.verifyUpdateCopyBytes(t.Context(), f.key, f.witness))

	witness := filepath.Join(f.copyDir, checkpointWitnessName)
	var stat unix.Stat_t
	updateHoldCheck(t, unix.Lstat(witness, &stat))
	if stat.Mode != unix.S_IFREG|0o600 || stat.Nlink != 1 || stat.Uid != uint32(os.Geteuid()) {
		t.Fatal("witness is not a private single-link record")
	}
	var actual updateCopyWitness
	updateHoldCheck(t, json.Unmarshal(raw, &actual))
	inventoryPath := filepath.Join(f.copyDir, checkpointInventoryName)
	inventory, err := os.ReadFile(inventoryPath)
	updateHoldCheck(t, err)
	control, err := os.ReadFile(filepath.Join(f.copyDir, "pg", "global", "pg_control"))
	updateHoldCheck(t, err)
	var measured int64
	updateHoldCheck(t, filepath.WalkDir(f.copyDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == inventoryPath || path == witness || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err == nil {
			measured += info.Size()
		}
		return err
	}))
	if actual.Operation != f.key.operation || actual.Generation != f.key.generation ||
		actual.CandidateData != "target-data" || actual.SourceData != "source-data" ||
		actual.Custody != update.CustodyIdentifier(f.key.installation, f.key.operation, uint64(f.key.generation), f.witness.barrier.SourceDigest) ||
		actual.Inventory != update.Digest(inventory) || actual.SourceInventory != f.witness.barrier.SourceDigest ||
		actual.Control != update.Digest(control) || actual.Bytes != measured {
		t.Fatal("canonical witness did not bind preparation and independently measured copy members")
	}

	var members map[string]json.RawMessage
	updateHoldCheck(t, json.Unmarshal(raw, &members))
	for _, field := range []string{"operation", "generation", "candidate_data", "source_data", "custody", "inventory", "source_inventory", "control", "bytes"} {
		t.Run(field, func(t *testing.T) {
			before, exists := members[field]
			if !exists {
				t.Fatal("witness field missing")
			}
			after := []byte(strconv.Quote("different"))
			switch {
			case field == "generation" || field == "bytes":
				n, err := strconv.ParseInt(string(before), 10, 64)
				updateHoldCheck(t, err)
				after = strconv.AppendInt(nil, n+1, 10)
			case len(before) == 66:
				// Preserve digest syntax so decoding alone cannot kill this row.
				after = bytes.Clone(before)
				if after[1] == 'a' {
					after[1] = 'b'
				} else {
					after[1] = 'a'
				}
			}
			prefix := strconv.Quote(field) + ":"
			change := bytes.Replace(raw, append([]byte(prefix), before...), append([]byte(prefix), after...), 1)
			if bytes.Equal(change, raw) {
				t.Fatal("the field mutation did not reach its witness member")
			}
			updateHoldCheck(t, os.WriteFile(witness, change, 0o600))
			t.Cleanup(func() { updateHoldCheck(t, os.WriteFile(witness, raw, 0o600)) })
			f.expect(t, updateCopyInvalid)
			if f.store.verifyUpdateCopyBytes(t.Context(), f.key, f.witness) == nil {
				t.Fatal("full verification accepted a changed witness member")
			}
		})
	}

	trimmed := bytes.TrimSpace(raw)
	for _, row := range []struct {
		name string
		raw  []byte
	}{
		{"whitespace", append([]byte(" "), raw...)},
		{"unknown", append(bytes.Clone(trimmed[:len(trimmed)-1]), []byte(`,"extra":true}`)...)},
		{"duplicate", append(bytes.Clone(trimmed[:len(trimmed)-1]), []byte(`,"operation":`+string(members["operation"])+`}`)...)},
		{"torn", bytes.Clone(trimmed[:len(trimmed)/2])},
	} {
		t.Run(row.name, func(t *testing.T) {
			updateHoldCheck(t, os.WriteFile(witness, row.raw, 0o600))
			t.Cleanup(func() { updateHoldCheck(t, os.WriteFile(witness, raw, 0o600)) })
			f.expect(t, updateCopyInvalid)
		})
	}
	t.Run("competing_pending", func(t *testing.T) {
		pending := filepath.Join(f.copyDir, updateCopyPendingWitness)
		updateHoldCheck(t, os.WriteFile(pending, raw, 0o600))
		f.expect(t, updateCopyInvalid)
		if f.store.verifyUpdateCopyBytes(t.Context(), f.key, f.witness) == nil {
			t.Fatal("full verification accepted competing witness names")
		}
	})
}

func TestUpdateCopyWitnessInventory(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(*checkpointInventory, int)
	}{
		{"format", func(i *checkpointInventory, _ int) { i.Format++ }},
		{"operation", func(i *checkpointInventory, _ int) { i.CheckpointID += "-wrong" }},
		{"path", func(i *checkpointInventory, index int) { i.Entries[index].Path = "pg/base/101" }},
		{"type", func(i *checkpointInventory, index int) { i.Entries[index].Type = "dir" }},
		{"size", func(i *checkpointInventory, index int) { (*i.Entries[index].Size)++ }},
		{"digest", func(i *checkpointInventory, index int) {
			i.Entries[index].SHA256 = update.Digest([]byte("different bytes"))
		}},
		{"missing", func(i *checkpointInventory, index int) { i.Entries = slices.Delete(i.Entries, index, index+1) }},
		{"duplicate", func(i *checkpointInventory, index int) { i.Entries = slices.Insert(i.Entries, index, i.Entries[index]) }},
		{"order", func(i *checkpointInventory, index int) {
			i.Entries[index], i.Entries[index-1] = i.Entries[index-1], i.Entries[index]
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := completeUpdateWitnessFixture(t)
			inventory := f.expect(t, updateCopyComplete).inventory
			index := slices.IndexFunc(inventory.Entries, func(e checkpointInventoryEntry) bool { return e.Path == updateCopyTestRelation })
			if index < 1 {
				t.Fatal("relation fixture was missing")
			}
			row.edit(&inventory, index)
			writeUpdateWitnessInventory(t, f, inventory)
			assertUpdateWitnessRefused(t, f)
		})
	}
	t.Run("noncanonical", func(t *testing.T) {
		f := completeUpdateWitnessFixture(t)
		name := filepath.Join(f.copyDir, checkpointInventoryName)
		raw, err := os.ReadFile(name)
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.WriteFile(name, append([]byte(" "), raw...), 0o600))
		assertUpdateWitnessRefused(t, f)
	})
	t.Run("sealed_inventory_digest", func(t *testing.T) {
		f := completeUpdateWitnessFixture(t)
		inventory := f.expect(t, updateCopyComplete).inventory
		publishUpdateWitnessFixture(t, f)
		for i := range inventory.Entries {
			if inventory.Entries[i].Path == updateCopyTestRelation {
				inventory.Entries[i].SHA256 = update.Digest([]byte("different bytes"))
			}
		}
		writeUpdateWitnessInventory(t, f, inventory)
		f.expect(t, updateCopyInvalid)
	})
}

func TestUpdateCopyWitnessRejectsSelfConsistentCopy(t *testing.T) {
	for _, name := range []string{"missing_relation", "changed_relation", "changed_source"} {
		t.Run(name, func(t *testing.T) {
			f := completeUpdateWitnessFixture(t)
			inventory := f.expect(t, updateCopyComplete).inventory
			path := filepath.Join(f.copyDir, updateCopyTestRelation)
			switch name {
			case "missing_relation":
				index := slices.IndexFunc(inventory.Entries, func(e checkpointInventoryEntry) bool { return e.Path == updateCopyTestRelation })
				if index == -1 {
					t.Fatal("relation fixture was missing")
				}
				updateHoldCheck(t, os.Remove(path))
				inventory.Entries = slices.Delete(inventory.Entries, index, index+1)
			case "changed_relation":
				raw, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				raw[0] ^= 1
				writeUpdateWitnessInventoryFile(t, f, &inventory, updateCopyTestRelation, raw)
			case "changed_source":
				mutateUpdateWitnessRelation(t, f.store.cell.path(updateCopyTestRelation))
				f.fresh(t)
				// Refresh the cold observation to isolate the byte comparison from the ctime check.
				prep, _, err := f.store.readUpdatePreparationSet(t.Context(), filepath.Dir(f.copyDir))
				updateHoldCheck(t, err)
				cold, err := f.witness.initial.source.observeUpdateCold(t.Context(), &prep.Fence)
				updateHoldCheck(t, err)
				f.witness.initial = cold
			}
			writeUpdateWitnessInventory(t, f, inventory)
			assertUpdateWitnessRefused(t, f)
		})
	}
}

func TestUpdateCopyWitnessAdmittedMembers(t *testing.T) {
	members := []string{"manifest.json"}
	for _, purpose := range append([]credentialPurpose{credentialBootstrap}, principalCredentialPurposes[:]...) {
		parts, err := credentialPathParts(purpose)
		updateHoldCheck(t, err)
		members = append(members, strings.Join(parts, "/"))
	}
	for _, member := range members {
		t.Run(member, func(t *testing.T) {
			t.Run("changed_live", func(t *testing.T) {
				f := completeUpdateWitnessFixture(t)
				live := f.store.cell.path(member)
				original, err := os.ReadFile(live)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(live, differentUpdateWitnessMember(t, member, original), 0o600))
				m, err := readManifest(t.Context(), f.store.cell.cfg.Root)
				updateHoldCheck(t, err)
				updateHoldCheck(t, f.store.cell.checkpointCustody(t.Context(), m))
				assertUpdateWitnessRefused(t, f)
			})
			t.Run("different_live_inode", func(t *testing.T) {
				f := completeUpdateWitnessFixture(t)
				live := f.store.cell.path(member)
				original, err := os.ReadFile(live)
				updateHoldCheck(t, err)
				before, err := os.Stat(live)
				updateHoldCheck(t, err)
				updateHoldCheck(t, writeAtomicBytes(live, original, nil))
				after, err := os.Stat(live)
				updateHoldCheck(t, err)
				if os.SameFile(before, after) {
					t.Fatal("fixture retained the admitted source inode")
				}
				assertUpdateWitnessRefused(t, f)
			})
			t.Run("changed_copy_and_inventory", func(t *testing.T) {
				f := completeUpdateWitnessFixture(t)
				inventory := f.expect(t, updateCopyComplete).inventory
				original, err := os.ReadFile(filepath.Join(f.copyDir, member))
				updateHoldCheck(t, err)
				writeUpdateWitnessInventoryFile(t, f, &inventory, member, differentUpdateWitnessMember(t, member, original))
				writeUpdateWitnessInventory(t, f, inventory)
				assertUpdateWitnessRefused(t, f)
			})
			t.Run("omitted_copy_and_inventory", func(t *testing.T) {
				f := completeUpdateWitnessFixture(t)
				inventory := f.expect(t, updateCopyComplete).inventory
				inventory.Entries = slices.DeleteFunc(inventory.Entries, func(e checkpointInventoryEntry) bool { return e.Path == member })
				updateHoldCheck(t, os.Remove(filepath.Join(f.copyDir, member)))
				writeUpdateWitnessInventory(t, f, inventory)
				if member == "manifest.json" {
					// The existing manifest read would independently refuse publication.
					assertAdmittedWitnessMembersRefused(t, f)
				}
				assertUpdateWitnessRefused(t, f)
			})
			if member != "manifest.json" {
				t.Run("exchange_equal_size", func(t *testing.T) {
					other := members[1]
					if member == other {
						other = members[2]
					}
					f := completeUpdateWitnessFixture(t)
					inventory := f.expect(t, updateCopyComplete).inventory
					a, err := os.ReadFile(filepath.Join(f.copyDir, member))
					updateHoldCheck(t, err)
					b, err := os.ReadFile(filepath.Join(f.copyDir, other))
					updateHoldCheck(t, err)
					if len(a) != len(b) || bytes.Equal(a, b) {
						t.Fatal("fixture needs distinct equal-sized credentials")
					}
					writeUpdateWitnessInventoryFile(t, f, &inventory, member, b)
					writeUpdateWitnessInventoryFile(t, f, &inventory, other, a)
					writeUpdateWitnessInventory(t, f, inventory)
					assertUpdateWitnessRefused(t, f)
				})
			}
		})
	}
	t.Run("extra_credential_and_inventory", func(t *testing.T) {
		f := completeUpdateWitnessFixture(t)
		inventory := f.expect(t, updateCopyComplete).inventory
		raw, err := os.ReadFile(filepath.Join(f.copyDir, members[1]))
		updateHoldCheck(t, err)
		writeUpdateWitnessInventoryFile(t, f, &inventory, "run/credentials/extra", differentUpdateWitnessMember(t, members[1], raw))
		writeUpdateWitnessInventory(t, f, inventory)
		assertUpdateWitnessRefused(t, f)
	})
	t.Run("planned_directory_type", func(t *testing.T) {
		f := completeUpdateWitnessFixture(t)
		inventory := f.expect(t, updateCopyComplete).inventory
		for i, entry := range inventory.Entries {
			if entry.Path == "run" {
				size := int64(0)
				inventory.Entries[i] = checkpointInventoryEntry{Path: entry.Path, Type: "file", Size: &size, SHA256: update.Digest(nil)}
			}
		}
		writeUpdateWitnessInventory(t, f, inventory)
		assertAdmittedWitnessMembersRefused(t, f)
	})
	t.Run("planned_file_size", func(t *testing.T) {
		f := completeUpdateWitnessFixture(t)
		inventory := f.expect(t, updateCopyComplete).inventory
		for _, entry := range inventory.Entries {
			if entry.Path == members[1] {
				(*entry.Size)++
			}
		}
		writeUpdateWitnessInventory(t, f, inventory)
		assertAdmittedWitnessMembersRefused(t, f)
	})
}

func differentUpdateWitnessMember(t *testing.T, member string, original []byte) []byte {
	t.Helper()
	if member == "manifest.json" {
		changed := bytes.Replace(original, []byte("acc_aaaaaaaaaaaaaaaa"), []byte("acc_aaaaaaaaaaaaaaab"), 1)
		if bytes.Equal(changed, original) {
			t.Fatal("fixture account was missing from the manifest")
		}
		return changed
	}
	changed := bytes.Clone(original)
	if changed[0] == 'A' {
		changed[0] = 'B'
	} else {
		changed[0] = 'A'
	}
	return changed
}

func assertAdmittedWitnessMembersRefused(t *testing.T, f updateCopyTestFixture) {
	t.Helper()
	updateHoldCheck(t, f.store.withUpdateCopyReader(t.Context(), f.key, f.witness, func(c *updateCopySession) error {
		inventory, _, _, err := c.readCopyInventory()
		updateHoldCheck(t, err)
		if c.compareAdmittedCopyMembers(inventory) != errUpdateCopyInvalid {
			t.Fatal("comparison accepted an inventory differing from the admitted plan")
		}
		return nil
	}))
}

func writeUpdateWitnessInventory(t *testing.T, f updateCopyTestFixture, i checkpointInventory) {
	t.Helper()
	raw, err := json.Marshal(i)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, checkpointInventoryName), append(raw, '\n'), 0o600))
}

func TestUpdateCopyWitnessEveryMember(t *testing.T) {
	f := completeUpdateWitnessFixture(t)
	inventory := f.expect(t, updateCopyComplete).inventory
	for _, entry := range inventory.Entries {
		t.Run(entry.Path, func(t *testing.T) {
			name := filepath.Join(f.copyDir, entry.Path)
			if entry.Type == "dir" {
				updateHoldCheck(t, os.Chmod(name, 0o750))
				t.Cleanup(func() { updateHoldCheck(t, os.Chmod(name, 0o700)) })
			} else {
				raw, err := os.ReadFile(name)
				updateHoldCheck(t, err)
				t.Cleanup(func() { updateHoldCheck(t, os.WriteFile(name, raw, 0o600)) })
				changed := bytes.Clone(raw)
				if len(changed) == 0 {
					changed = []byte{1}
				} else {
					changed[0] ^= 1
				}
				updateHoldCheck(t, os.WriteFile(name, changed, 0o600))
			}
			assertUpdateWitnessRefused(t, f)
		})
	}
}

func TestUpdateCopyWitnessTreeShape(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(*testing.T, string)
	}{
		{"more", func(t *testing.T, p string) { updateHoldCheck(t, os.WriteFile(p+"-extra", nil, 0o600)) }},
		{"less", func(t *testing.T, p string) { updateHoldCheck(t, os.Remove(p)) }},
		{"kind", func(t *testing.T, p string) {
			updateHoldCheck(t, os.Remove(p))
			updateHoldCheck(t, os.Mkdir(p, 0o700))
		}},
		{"mode", func(t *testing.T, p string) { updateHoldCheck(t, os.Chmod(p, 0o640)) }},
		{"size", func(t *testing.T, p string) { updateHoldCheck(t, os.Truncate(p, 2)) }},
		{"symlink", func(t *testing.T, p string) {
			target := filepath.Join(t.TempDir(), "relation")
			updateHoldCheck(t, os.Rename(p, target))
			updateHoldCheck(t, os.Symlink(target, p))
		}},
		{"hardlink", func(t *testing.T, p string) {
			// The additional name is outside the copy. Only link count changed.
			updateHoldCheck(t, os.Link(p, filepath.Join(t.TempDir(), "link")))
		}},
		{"owner", func(t *testing.T, p string) {
			err := os.Chown(p, os.Geteuid()+1, -1)
			if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EINVAL) {
				t.Skip("foreign-owner proof needs permission and a mapped foreign UID")
			}
			updateHoldCheck(t, err)
		}},
		{"mount", func(t *testing.T, p string) {
			// Bind the file onto itself: kind, bytes, owner, device and inode all agree.
			updateLandNativeMount(t, p, p, "", "", unix.MS_BIND)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Run("publisher", func(t *testing.T) {
				f := completeUpdateWitnessFixture(t)
				row.edit(t, filepath.Join(f.copyDir, updateCopyTestRelation))
				assertUpdateWitnessRefused(t, f)
			})
			t.Run("readers", func(t *testing.T) {
				f := completeUpdateWitnessFixture(t)
				publishUpdateWitnessFixture(t, f)
				row.edit(t, filepath.Join(f.copyDir, updateCopyTestRelation))
				f.expect(t, updateCopyInvalid)
				if f.store.verifyUpdateCopyBytes(t.Context(), f.key, f.witness) == nil {
					t.Fatal("full verification accepted a changed copy tree")
				}
			})
		})
	}
}

func TestUpdateCopyWitnessByteComparisons(t *testing.T) {
	f := completeUpdateWitnessFixture(t)
	publishUpdateWitnessFixture(t, f)
	updateHoldCheck(t, f.store.verifyUpdateCopyBytes(t.Context(), f.key, f.witness))
	updateHoldCheck(t, f.store.verifyUpdateSourceBytes(t.Context(), f.key, f.witness))

	t.Run("candidate_bytes", func(t *testing.T) {
		mutateUpdateWitnessRelation(t, filepath.Join(f.copyDir, updateCopyTestRelation))
		f.expect(t, updateCopyWitnessed)
		if f.store.verifyUpdateCopyBytes(t.Context(), f.key, f.witness) == nil {
			t.Fatal("full copy verification accepted a same-size, same-time byte change")
		}
	})
	t.Run("candidate_shape_irrelevant_to_source", func(t *testing.T) {
		updateHoldCheck(t, os.Remove(filepath.Join(f.copyDir, updateCopyTestRelation)))
		f.expect(t, updateCopyInvalid)
		if f.store.verifyUpdateSourceBytes(t.Context(), f.key, f.witness) != nil {
			t.Fatal("source verification depended on the candidate tree")
		}
	})
	t.Run("source_bytes", func(t *testing.T) {
		mutateUpdateWitnessRelation(t, f.store.cell.path(updateCopyTestRelation))
		f.fresh(t)
		store, err := f.store.underUpdateColdSource(f.witness.initial.source)
		updateHoldCheck(t, err)
		rebuilt, err := store.rebuildUpdateCopyPlan(t.Context(), f.key)
		updateHoldCheck(t, err)
		if store.verifyUpdateSourceBytes(t.Context(), f.key, rebuilt) == nil {
			t.Fatal("full source verification accepted a same-size, same-time byte change")
		}
	})
}

func mutateUpdateWitnessRelation(t *testing.T, path string) {
	t.Helper()
	var before, after unix.Stat_t
	updateHoldCheck(t, unix.Stat(path, &before))
	raw, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	raw[0] ^= 1
	updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
	updateHoldCheck(t, unix.UtimesNanoAt(unix.AT_FDCWD, path, []unix.Timespec{before.Atim, before.Mtim}, 0))
	updateHoldCheck(t, unix.Stat(path, &after))
	if before.Size != after.Size || before.Mtim != after.Mtim || before.Atim != after.Atim {
		t.Fatal("fixture did not preserve size and timestamps")
	}
}

func TestUpdateCopyWitnessColdPostgres(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(*testing.T, updateCopyTestFixture, *checkpointInventory)
	}{
		{"version", func(t *testing.T, f updateCopyTestFixture, i *checkpointInventory) {
			writeUpdateWitnessInventoryFile(t, f, i, "pg/PG_VERSION", []byte("15\n"))
		}},
		{"short_control", func(t *testing.T, f updateCopyTestFixture, i *checkpointInventory) {
			writeUpdateWitnessInventoryFile(t, f, i, "pg/global/pg_control", make([]byte, 8191))
		}},
		{"control_bytes", func(t *testing.T, f updateCopyTestFixture, i *checkpointInventory) {
			raw := make([]byte, 8192)
			raw[len(raw)-1] = 1
			writeUpdateWitnessInventoryFile(t, f, i, "pg/global/pg_control", raw)
		}},
		{"two_phase", func(t *testing.T, f updateCopyTestFixture, i *checkpointInventory) {
			writeUpdateWitnessInventoryFile(t, f, i, "pg/pg_twophase/prepared", nil)
		}},
		{"tablespace", func(t *testing.T, f updateCopyTestFixture, i *checkpointInventory) {
			writeUpdateWitnessInventoryFile(t, f, i, "pg/pg_tblspc/foreign", nil)
		}},
		{"manifest_installation", func(t *testing.T, f updateCopyTestFixture, i *checkpointInventory) {
			raw, err := os.ReadFile(filepath.Join(f.copyDir, "manifest.json"))
			updateHoldCheck(t, err)
			var m Manifest
			updateHoldCheck(t, json.Unmarshal(raw, &m))
			m.InstallationID = "another-installation"
			changed, err := json.Marshal(m)
			updateHoldCheck(t, err)
			writeUpdateWitnessInventoryFile(t, f, i, "manifest.json", changed)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := completeUpdateWitnessFixture(t)
			inventory := f.expect(t, updateCopyComplete).inventory
			row.edit(t, f, &inventory)
			writeUpdateWitnessInventory(t, f, inventory)
			if row.name == "short_control" {
				cfg := f.store.cell.cfg
				cfg.Root = f.copyDir
				if _, err := (&Cell{cfg: cfg}).readUpdateColdPG(t.Context()); err != errUpdatePGControl {
					t.Fatal("PostgreSQL control reader accepted a control file of the wrong size")
				}
			}
			assertUpdateWitnessRefused(t, f)
		})
	}

	for _, row := range []struct {
		name, tool, before, after string
	}{
		{"prepared_setting", "postgres", "0\\n", "1\\n"},
		{"control_version", "pg_controldata", "number: 1300", "number: 1301"},
		{"catalog_version", "pg_controldata", "version number: 202307071", "version number: 202307072"},
		{"system_identifier", "pg_controldata", "7161146583039329445", "7161146583039329446"},
		{"control_state", "pg_controldata", "shut down", "in production"},
		{"checkpoint", "pg_controldata", "0/12000", "0/12001"},
		{"control_warning", "pg_controldata", "0/12000'\n", "0/12000'\nprintf '%s\\n' 'WARNING: checksum does not match' >&2\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := completeUpdateWitnessFixture(t)
			inventory := f.expect(t, updateCopyComplete).inventory
			path := filepath.Join(f.store.cell.cfg.Binaries.PostgresDir, row.tool)
			original, err := os.ReadFile(path)
			updateHoldCheck(t, err)
			body := strings.TrimPrefix(string(original), "#!/bin/sh\n")
			changed := strings.Replace(body, row.before, row.after, 1)
			if changed == body {
				t.Fatal("fixture did not alter the candidate control observation")
			}
			// The source and copy arguments both name disposable projections.
			// Their configuration marks which projection each program receives.
			script := "#!/bin/sh\nread -r marker < \"$2/postgresql.conf\" || :\nif [ \"$marker\" = '# b' ]; then\n" +
				changed + "else\n" + body + "fi\n"
			updateHoldCheck(t, os.WriteFile(path, []byte(script), 0o700))
			writeUpdateWitnessInventoryFile(t, f, &inventory, "pg/postgresql.conf", []byte("# b\n"))
			writeUpdateWitnessInventory(t, f, inventory)
			if row.name == "control_state" {
				cfg := f.store.cell.cfg
				cfg.Root = f.copyDir
				if _, err := (&Cell{cfg: cfg}).readUpdateColdPG(t.Context()); err != errUpdatePGControl {
					t.Fatal("PostgreSQL control reader accepted a database still in production")
				}
			}
			assertUpdateWitnessRefused(t, f)
		})
	}
}

func writeUpdateWitnessInventoryFile(t *testing.T, f updateCopyTestFixture, inventory *checkpointInventory, name string, raw []byte) {
	t.Helper()
	updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, name), raw, 0o600))
	size := int64(len(raw))
	entry := checkpointInventoryEntry{Path: name, Type: "file", Size: &size, SHA256: update.Digest(raw)}
	index, found := slices.BinarySearchFunc(inventory.Entries, name, func(e checkpointInventoryEntry, p string) int {
		return strings.Compare(e.Path, p)
	})
	if found {
		inventory.Entries[index] = entry
	} else {
		inventory.Entries = slices.Insert(inventory.Entries, index, entry)
	}
}

func TestUpdateCopyWitnessCuts(t *testing.T) {
	effects := []string{"witness-create", "witness-write", "witness-sync", "witness-close", "witness-rename", "witness-directory-sync"}
	for cut, stage := range effects {
		t.Run(stage, func(t *testing.T) {
			f := completeUpdateWitnessFixture(t)
			at := 0
			err := updateCopyTestHooks(func(got string) error {
				if at >= len(effects) || got != effects[at] {
					t.Fatalf("witness publication effects diverged at %d", at)
				}
				at++
				if at == cut+1 {
					return unix.EIO
				}
				return nil
			}, nil, func() error {
				digest, err := f.store.publishUpdateCopyWitness(t.Context(), f.key, f.witness)
				if digest != "" {
					t.Fatal("interrupted publication returned a witness digest")
				}
				return err
			})
			if err == nil || at != cut+1 {
				t.Fatal("witness publication passed its cut")
			}
			f.fresh(t)
			want := updateCopyComplete
			if stage == "witness-directory-sync" {
				want = updateCopyWitnessed
			}
			f.expect(t, want)
			newDisposalFixtureFromCopy(t, f).runToTerminal(t, false)
			f.expect(t, updateCopyAbsent)
		})
	}
	t.Run("torn_write", func(t *testing.T) {
		f := completeUpdateWitnessFixture(t)
		err := updateCopyTestHooks(func(stage string) error {
			if stage != "witness-write" {
				return nil
			}
			pending := filepath.Join(f.copyDir, updateCopyPendingWitness)
			updateHoldCheck(t, os.WriteFile(pending, []byte(`{"operation":`), 0o600))
			return unix.EIO
		}, nil, func() error {
			_, err := f.store.publishUpdateCopyWitness(t.Context(), f.key, f.witness)
			return err
		})
		if err == nil {
			t.Fatal("a torn witness write was reported complete")
		}
		f.fresh(t)
		f.expect(t, updateCopyComplete)
		newDisposalFixtureFromCopy(t, f).runToTerminal(t, false)
		f.expect(t, updateCopyAbsent)
	})
	t.Run("foreign_pending", func(t *testing.T) {
		f := completeUpdateWitnessFixture(t)
		pending := filepath.Join(f.copyDir, updateCopyPendingWitness)
		updateHoldCheck(t, os.WriteFile(pending, []byte(`{"unexpected":`), 0o600))
		f.fresh(t)
		f.expect(t, updateCopyInvalid)
		newDisposalFixtureFromCopy(t, f).runToTerminal(t, false)
		f.expect(t, updateCopyAbsent)
	})
	t.Run("after_write", func(t *testing.T) {
		f := completeUpdateWitnessFixture(t)
		publishUpdateWitnessFixture(t, f)
		f.fresh(t)
		f.expect(t, updateCopyWitnessed)
		newDisposalFixtureFromCopy(t, f).runToTerminal(t, false)
		f.expect(t, updateCopyAbsent)
	})
}

func TestUpdateCopyInventoryPublicationEndsHold(t *testing.T) {
	for _, row := range []struct {
		name, stage, member string
		want                error
		keepsHold           bool
	}{
		{"relation-write", "write", updateCopyTestRelation, errUpdateCopyEffect, true},
		{"before-record-create", "record-create", "", errUpdateCopyEffect, true},
		{"record-create", "record-create", "", errUpdateCopyEffect, false},
		{"record-allocate", "allocate", updateCopyPending, errUpdateCopyEffect, false},
		{"record-write", "record-write", "", errUpdateCopyEffect, false},
		{"record-sync", "record-sync", "", errUpdateCopyEffect, false},
		{"record-close", "record-close", "", errUpdateCopyEffect, false},
		{"record-rename", "record-rename", "", errUpdateCopyEffect, false},
		{"record-directory-sync", "record-directory-sync", "", errUpdateCopyEffect, false},
		{"operation-sync", "operation-sync", "", errUpdateCopyEffect, false},
		{"reread", "operation-sync", "", errUpdateCopyInvalid, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDisposalFixtureFromCopy(t, newUpdateCopyTestFixture(t, nil, updateCopyTestWorking))
			inventory := filepath.Join(f.copyDir, checkpointInventoryName)
			var original []byte
			cut := false
			hook := func(stage string) error {
				if stage != row.stage {
					return nil
				}
				if row.member != "" {
					_, err := os.Lstat(filepath.Join(f.copyDir, row.member))
					if errors.Is(err, fs.ErrNotExist) {
						return nil
					}
					updateHoldCheck(t, err)
				}
				cut = true
				if row.name == "record-create" {
					// Force O_EXCL to fail inside the first inventory effect.
					updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, updateCopyPending), nil, 0o600))
					return nil
				}
				if row.name != "reread" {
					return unix.EIO
				}
				var err error
				original, err = os.ReadFile(inventory)
				updateHoldCheck(t, err)
				const prefix = `"sha256":"`
				i := bytes.Index(original, []byte(prefix))
				if i < 0 {
					t.Fatal("published inventory had no file digest")
				}
				changed := bytes.Clone(original)
				i += len(prefix)
				if changed[i] == '0' {
					changed[i] = '1'
				} else {
					changed[i] = '0'
				}
				updateHoldCheck(t, os.WriteFile(inventory, changed, 0o600))
				return nil
			}
			err := updateCopyTestHooks(hook, nil, func() error {
				return f.store.copyUpdateCold(t.Context(), f.key, f.witness)
			})
			if !cut || !errors.Is(err, row.want) {
				t.Fatalf("copy publication returned %v at the cut, want %v", err, row.want)
			}
			if !row.keepsHold {
				before := f.cutMembers(t)
				if f.apply(t, update.NextRecordAbort) == nil {
					t.Fatal("holder retained write authority after inventory publication failed")
				}
				assertUpdateWitnessRefused(t, f.updateCopyTestFixture)
				if !maps.Equal(before, f.cutMembers(t)) {
					t.Fatal("failed holder changed the copy or reserve")
				}
				if _, err := os.Lstat(filepath.Join(filepath.Dir(f.copyDir), updateAbortName)); !errors.Is(err, fs.ErrNotExist) {
					t.Fatal("failed holder published an abort record")
				}
				if original != nil {
					// Restore the original inventory so the new holder can compare it.
					updateHoldCheck(t, os.WriteFile(inventory, original, 0o600))
				}
				f.renew(t)
			} else if err := f.apply(t, update.NextRecordAbort); err != nil {
				t.Fatalf("failure before the first inventory effect stopped the same holder from recording the abort: %v", err)
			}
			f.runToTerminal(t, false)
			f.expect(t, updateCopyAbsent)
		})
	}
}

func TestUpdateCopyWitnessHolds(t *testing.T) {
	for _, row := range []struct {
		name  string
		stage string
		want  updateCopyPhase
	}{
		{"before_first_write", "witness-create", updateCopyComplete},
		{"before_record_write", "witness-write", updateCopyComplete},
		{"after_rename", "witness-directory-sync", updateCopyWitnessed},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := completeUpdateWitnessFixture(t)
			cut := false
			err := updateCopyTestHooks(func(stage string) error {
				if row.stage == stage {
					cut = true
					updateHoldCheck(t, f.host.Close())
				}
				return nil
			}, nil, func() error {
				digest, err := f.store.publishUpdateCopyWitness(t.Context(), f.key, f.witness)
				if digest != "" {
					t.Fatal("witness publication returned authority after losing a hold")
				}
				return err
			})
			if err == nil || !cut {
				t.Fatal("witness publication did not refuse a lost hold")
			}
			pending := filepath.Join(f.copyDir, updateCopyPendingWitness)
			if row.stage == "witness-create" {
				if _, err := os.Lstat(pending); !errors.Is(err, fs.ErrNotExist) {
					t.Fatal("witness temporary was created after the hold was lost")
				}
			}
			if row.stage == "witness-write" {
				info, err := os.Lstat(pending)
				updateHoldCheck(t, err)
				if info.Size() != 0 {
					t.Fatal("witness temporary was written after the hold was lost")
				}
			}
			f.fresh(t)
			f.expect(t, row.want)
		})
	}
	t.Run("end_readback", func(t *testing.T) {
		f := completeUpdateWitnessFixture(t)
		original := f.witness.initial.source.hostSession
		lastSync, checks := false, 0
		f.witness.initial.source.hostSession = updateColdTestHost(func(ctx context.Context, root string) error {
			if lastSync {
				checks++
				if checks == 2 {
					return errUpdateColdHold
				}
			}
			return original.RevalidateHostSession(ctx, root)
		})
		err := updateCopyTestHooks(func(stage string) error {
			lastSync = stage == "witness-directory-sync"
			return nil
		}, nil, func() error {
			digest, err := f.store.publishUpdateCopyWitness(t.Context(), f.key, f.witness)
			if digest != "" {
				t.Fatal("witness publication returned authority without its final hold check")
			}
			return err
		})
		if err == nil || checks != 2 {
			t.Fatal("witness publication did not recheck the hold after the final sync")
		}
		f.fresh(t)
		f.expect(t, updateCopyWitnessed)
	})
	t.Run("cancelled", func(t *testing.T) {
		f := completeUpdateWitnessFixture(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		err := updateCopyTestHooks(func(stage string) error {
			if stage == "witness-write" {
				cancel()
			}
			return nil
		}, nil, func() error {
			_, err := f.store.publishUpdateCopyWitness(ctx, f.key, f.witness)
			return err
		})
		if err == nil || ctx.Err() != context.Canceled {
			t.Fatal("witness publication continued after cancellation")
		}
		f.fresh(t)
		f.expect(t, updateCopyComplete)
	})
}

func TestUpdateCopyWitnessCancellationBetweenMembers(t *testing.T) {
	f := completeUpdateWitnessFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := f.store.withUpdateCopyReader(ctx, f.key, f.witness, func(c *updateCopySession) error {
		read := func(name string, consume func(io.Reader) error) error {
			before, err := updateCopyStat(c.dir, name)
			updateHoldCheck(t, err)
			return c.withCopyMember(c.dir, name, before, consume)
		}
		updateHoldCheck(t, read(checkpointInventoryName, func(r io.Reader) error {
			_, err := io.Copy(io.Discard, r)
			cancel()
			return err
		}))
		return read("manifest.json", func(io.Reader) error {
			t.Fatal("cancelled comparison started reading another member")
			return nil
		})
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("comparison did not stop at the file boundary")
	}
}
