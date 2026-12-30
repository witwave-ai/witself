//go:build linux

package localcell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

type updateBarrierFixture struct {
	observation updateColdObservation
	host        *lockfile.Guard
	boot        string
	earlierBoot string
	readBoot    func() (string, error)
	bootStamped bool
}

func newUpdateBarrierFixture(t *testing.T) updateBarrierFixture {
	t.Helper()
	cell, _ := unitCell(t)
	source, host := holdUpdateColdSource(t, cell)
	boot, err := serviceBootID()
	updateHoldCheck(t, err)
	earlier := updateStoppedEarlierBoot
	if boot == earlier {
		earlier = "linux:146ec105-b53c-4c08-9e01-d6c571254744"
	}
	fixture := updateBarrierFixture{
		observation: updateColdObservation{source: source, host: updateHostLeaseAbsent, pg: updateColdPG{
			root: cell.cfg.Root, directory: 1, inventory: [32]byte{1}, controlDigest: [32]byte{2},
			control: updateColdControl{version: "1300", catalog: "202307071", system: "7161146583039329445", state: "shut down", checkpoint: "0/12000"},
		}},
		host: host, boot: boot, earlierBoot: earlier, readBoot: serviceBootID, bootStamped: true,
	}
	updateHoldCheck(t, os.Mkdir(cell.path("service"), 0o700))
	fixture.writeBoot(t, updateStoppedInstallation, earlier)
	return fixture
}

func (f updateBarrierFixture) writeBoot(t *testing.T, installation, boot string) {
	t.Helper()
	updateHoldCheck(t, writeAtomic(f.observation.source.cell.path("service", "boot.json"), serviceBootRecord{installation, boot}, nil))
}

func (f updateBarrierFixture) survey(proc *censusFake) *processSurvey {
	proc.processesByID[censusFakeSelf].start = f.boot + ":14"
	return &processSurvey{proc: proc, root: f.observation.source.cell.cfg.Root, uid: censusFakeUser, self: censusFakeSelf}
}

func (f updateBarrierFixture) proof(ctx context.Context, proc *censusFake) (updateBarrierResult, error) {
	return f.observation.proveUpdateBarrier(ctx, f.survey(proc), f.readBoot, f.bootStamped)
}

func TestUpdateBarrierEarlierBoot(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*testing.T, *updateBarrierFixture)
	}{
		{"missing_record", func(t *testing.T, f *updateBarrierFixture) {
			updateHoldCheck(t, os.Remove(f.observation.source.cell.path("service", "boot.json")))
		}},
		{"unprotected_record", func(t *testing.T, f *updateBarrierFixture) {
			updateHoldCheck(t, os.Chmod(f.observation.source.cell.path("service", "boot.json"), 0o644))
		}},
		{"noncanonical_record", func(t *testing.T, f *updateBarrierFixture) {
			path := f.observation.source.cell.path("service", "boot.json")
			data, err := os.ReadFile(path)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(path, append(data, '\n'), 0o600))
		}},
		{"foreign_installation", func(t *testing.T, f *updateBarrierFixture) {
			f.writeBoot(t, "foreign-installation", f.earlierBoot)
		}},
		{"invalid_recorded_boot", func(t *testing.T, f *updateBarrierFixture) {
			f.writeBoot(t, updateStoppedInstallation, "linux:not-a-boot")
		}},
		{"current_recorded_boot", func(t *testing.T, f *updateBarrierFixture) {
			f.writeBoot(t, updateStoppedInstallation, f.boot)
		}},
		{"kernel_boot_unavailable", func(_ *testing.T, f *updateBarrierFixture) {
			f.readBoot = func() (string, error) { return f.boot, os.ErrPermission }
		}},
		{"kernel_boot_malformed", func(_ *testing.T, f *updateBarrierFixture) {
			f.readBoot = func() (string, error) { return "linux:not-a-boot", nil }
		}},
		{"pending_launch", func(_ *testing.T, f *updateBarrierFixture) {
			f.observation.launches[0] = ProcessRecord{PID: 24, BootID: f.earlierBoot, StartTime: f.earlierBoot + ":14", LaunchPending: true}
		}},
		{"current_launch", func(_ *testing.T, f *updateBarrierFixture) {
			f.observation.launches[0] = ProcessRecord{PID: 24, StartTime: f.boot + ":14"}
		}},
		{"conflicting_launch", func(_ *testing.T, f *updateBarrierFixture) {
			f.observation.launches[0] = ProcessRecord{PID: 24, BootID: "linux:146ec105-b53c-4c08-9e01-d6c571254745", StartTime: f.earlierBoot + ":14"}
		}},
		{"unverified_source_population", func(_ *testing.T, f *updateBarrierFixture) {
			f.bootStamped = false
		}},
		{"unverified_stopped_source", func(_ *testing.T, f *updateBarrierFixture) {
			f.observation.host = updateHostLeaseUnproven
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture := newUpdateBarrierFixture(t)
			proc := newCensusFake()
			proc.namespace = "pid:[42]"
			admitted, err := fixture.proof(t.Context(), proc)
			updateHoldCheck(t, err)
			if admitted.answer != updateBarrierEarlierBoot || admitted.record.EarlierBootID != fixture.earlierBoot {
				t.Fatal("the intact earlier-boot substitute was not established")
			}
			row.change(t, &fixture)
			got, err := fixture.proof(t.Context(), proc)
			updateHoldCheck(t, err)
			if got.answer != updateBarrierUnknown || got.record != (updateBarrierRecord{}) {
				t.Fatal("earlier-boot proof survived the missing condition")
			}
			if got.reason != errUpdateBarrierUnknown && got.reason != errUpdateBarrierReboot {
				t.Fatal("unknown result did not carry a closed reason")
			}
		})
	}
}

func TestUpdateBarrierCensusOutcomes(t *testing.T) {
	t.Run("restricted_proc_refuses_earlier_boot", func(t *testing.T) {
		fixture := newUpdateBarrierFixture(t)
		proc := newCensusFake()
		proc.namespace = "pid:[42]"
		proc.procOptions = "rw,hidepid=invisible"
		got, err := fixture.proof(t.Context(), proc)
		updateHoldCheck(t, err)
		if got.answer != updateBarrierUnknown || got.record != (updateBarrierRecord{}) {
			t.Fatal("restricted proc opened an update with the earlier-boot substitute")
		}
	})
	t.Run("found_beats_earlier_boot", func(t *testing.T) {
		fixture := newUpdateBarrierFixture(t)
		proc := newCensusFake()
		root := fixture.observation.source.cell.cfg.Root
		proc.processesByID[101] = censusFakeOwn("/", "/foreign/program", "/foreign/program")
		proc.processesByID[101].fail = map[string]error{"identity": os.ErrPermission}
		proc.processesByID[102] = censusFakeOwn("/", root+"/program", root+"/program")
		got, err := fixture.proof(t.Context(), proc)
		updateHoldCheck(t, err)
		if got.answer != updateBarrierFound || got.reason != errUpdateBarrierFound || got.record != (updateBarrierRecord{}) {
			t.Fatal("the census match did not override the available earlier-boot substitute")
		}
	})
	t.Run("clear_after_three_passes", func(t *testing.T) {
		fixture := newUpdateBarrierFixture(t)
		proc := newCensusFake()
		got, err := fixture.proof(t.Context(), proc)
		updateHoldCheck(t, err)
		if got.answer != updateBarrierCensus || proc.lists != 3 || got.record.Passes != 3 ||
			!got.record.Observer.Valid() || got.record.BootID != fixture.boot || got.record.EarlierBootID != "" {
			t.Fatal("a complete census did not record its three passes and observer")
		}
	})
	t.Run("restart_guidance", func(t *testing.T) {
		fixture := newUpdateBarrierFixture(t)
		fixture.writeBoot(t, updateStoppedInstallation, fixture.boot)
		proc := newCensusFake()
		proc.namespace = "pid:[42]"
		got, err := fixture.proof(t.Context(), proc)
		updateHoldCheck(t, err)
		if got.answer != updateBarrierUnknown || got.reason != errUpdateBarrierReboot {
			t.Fatal("a current boot stamp did not leave restart as the recovery action")
		}
		fixture.bootStamped = false
		got, err = fixture.proof(t.Context(), proc)
		updateHoldCheck(t, err)
		if got.answer != updateBarrierUnknown || got.reason != errUpdateBarrierUnknown {
			t.Fatal("restart was presented as sufficient for an unverified source population")
		}
	})
}

func TestUpdateBarrierChecksHolds(t *testing.T) {
	for _, row := range []struct {
		name string
		pass int
		cut  func(updateBarrierFixture) error
	}{
		{"before_first_pair", 0, func(f updateBarrierFixture) error { return f.observation.source.hold.(*UpdateHold).Close() }},
		{"between_first_second_host", 1, func(f updateBarrierFixture) error { return f.host.Close() }},
		{"between_second_third_pair", 2, func(f updateBarrierFixture) error { return f.observation.source.hold.(*UpdateHold).Close() }},
		{"after_last_host", 3, func(f updateBarrierFixture) error { return f.host.Close() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture := newUpdateBarrierFixture(t)
			proc := newCensusFake()
			procRead, bootRead := false, false
			fixture.readBoot = func() (string, error) {
				bootRead = true
				return serviceBootID()
			}
			if row.pass == 0 {
				updateHoldCheck(t, row.cut(fixture))
			}
			proc.before = func(question string, lists int) {
				procRead = true
				if question == "list" && lists == row.pass {
					updateHoldCheck(t, row.cut(fixture))
				}
			}
			got, err := fixture.proof(t.Context(), proc)
			if !errors.Is(err, errUpdateColdHold) || got.record != (updateBarrierRecord{}) || proc.lists != row.pass {
				t.Fatalf("proof did not stop at the lost hold: ran %d passes, want %d, error %v", proc.lists, row.pass, err)
			}
			if row.pass == 0 && procRead || bootRead {
				t.Fatal("proof consulted later evidence after losing a hold")
			}
		})
	}
}

func TestUpdateBarrierFindsNativeProgram(t *testing.T) {
	fixture := newUpdateBarrierFixture(t)
	cell := fixture.observation.source.cell
	censusRun(t, "/", censusCopy(t, "sleep", cell.cfg.Root), "600")
	got, err := fixture.observation.proveUpdateBarrier(t.Context(), cell.processSurvey(censusWholeNamespace{}), fixture.readBoot, true)
	updateHoldCheck(t, err)
	if got.answer != updateBarrierFound || got.reason != errUpdateBarrierFound || got.record != (updateBarrierRecord{}) {
		t.Fatal("an actual program from the installation did not stop admission")
	}
}

func updateBarrierWireFixture(method updateBarrierAnswer) updateBarrierRecord {
	const boot = "linux:146ec105-b53c-4c08-9e01-d6c571254744"
	record := updateBarrierRecord{Version: 1, Method: method, InstallationID: updateStoppedInstallation, BootID: boot, SourceDigest: strings.Repeat("ab", 32)}
	if method == updateBarrierCensus {
		record.Passes = 3
		record.Observer, _ = update.PreparationWitnessFromLinuxLease(boot, boot+":14", 24)
	} else {
		record.EarlierBootID = updateStoppedEarlierBoot
	}
	return record
}

func TestUpdateBarrierCanonicalBytes(t *testing.T) {
	for _, row := range []struct {
		name   string
		method updateBarrierAnswer
		tail   string
	}{
		{"census", updateBarrierCensus, `,"passes":3,"observer":{"BootID":"linux-146ec105-b53c-4c08-9e01-d6c571254744","StartIdentity":"linux-146ec105-b53c-4c08-9e01-d6c571254744-14","PID":24}`},
		{"earlier_boot", updateBarrierEarlierBoot, `,"earlier_boot_id":"` + updateStoppedEarlierBoot + `"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			record := updateBarrierWireFixture(row.method)
			canonical, err := record.updateBarrierBytes()
			updateHoldCheck(t, err)
			want := `{"version":1,"method":"` + row.name + `","installation_id":"` + updateStoppedInstallation + `","boot_id":"` + record.BootID + `"` + row.tail + `,"source_digest":"` + record.SourceDigest + `"}`
			if !bytes.Equal(canonical, []byte(want)) {
				t.Fatal("encoded barrier differs from its canonical wire image")
			}
			got, err := readUpdateBarrier(canonical)
			if err != nil || got != record {
				t.Fatal("canonical barrier did not round-trip")
			}
			for limit := range len(canonical) {
				if _, err := readUpdateBarrier(canonical[:limit]); err == nil {
					t.Fatalf("accepted truncated barrier of length %d", limit)
				}
			}
			for suffix := range 256 {
				if _, err := readUpdateBarrier(append(bytes.Clone(canonical), byte(suffix))); err == nil {
					t.Fatalf("accepted barrier extended with byte %#02x", suffix)
				}
			}
			if _, err := readUpdateBarrier(append(bytes.Clone(canonical), bytes.Repeat([]byte(" "), 4096)...)); err == nil {
				t.Fatal("accepted an oversized extension of a valid barrier")
			}
		})
	}
}

func TestUpdateBarrierRecovery(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*updateBarrierRecord, *updateBarrierObservation)
	}{
		{"invalid_record", func(record *updateBarrierRecord, _ *updateBarrierObservation) { record.Version++ }},
		{"foreign_installation", func(_ *updateBarrierRecord, current *updateBarrierObservation) { current.installationID += "-foreign" }},
		{"unverified_boot", func(_ *updateBarrierRecord, current *updateBarrierObservation) { current.bootID = "" }},
		{"unread_source", func(_ *updateBarrierRecord, current *updateBarrierObservation) { current.pg.directory = 0 }},
		{"unverified_exclusion", func(_ *updateBarrierRecord, current *updateBarrierObservation) { current.excluded = false }},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture := newUpdateBarrierFixture(t)
			cell := fixture.observation.source.cell
			writeUpdateBarrierPG(t, cell)
			original, err := cell.readUpdateColdPG(t.Context())
			updateHoldCheck(t, err)
			for _, method := range []updateBarrierAnswer{updateBarrierCensus, updateBarrierEarlierBoot} {
				record := updateBarrierWireFixture(method)
				record.SourceDigest = original.updateColdDurableDigest()
				fresh, err := cell.readUpdateColdPG(t.Context())
				updateHoldCheck(t, err)
				current := updateBarrierObservation{installationID: record.InstallationID, bootID: record.BootID, pg: fresh, excluded: true}
				if got := recoverUpdateBarrier(record, current); got != method {
					t.Fatal("recovery did not accept the recorded proof with fresh exclusion and a matching source")
				}
				row.change(&record, &current)
				if got := recoverUpdateBarrier(record, current); got != updateBarrierUnknown {
					t.Fatal("recovery kept the proof when an independent predicate became unknown")
				}
			}
		})
	}
}

func TestUpdateBarrierRecoveryWithLaterBootStamp(t *testing.T) {
	fixture := newUpdateBarrierFixture(t)
	cell := fixture.observation.source.cell
	writeUpdateBarrierPG(t, cell)
	var err error
	fixture.observation.pg, err = cell.readUpdateColdPG(t.Context())
	updateHoldCheck(t, err)
	proc := newCensusFake()
	proc.namespace = "pid:[42]"
	got, err := fixture.proof(t.Context(), proc)
	updateHoldCheck(t, err)
	if got.answer != updateBarrierEarlierBoot {
		t.Fatal("the earlier-boot proof was not established")
	}
	fixture.writeBoot(t, updateStoppedInstallation, fixture.boot)
	fresh, err := cell.readUpdateColdPG(t.Context())
	updateHoldCheck(t, err)
	current := updateBarrierObservation{installationID: updateStoppedInstallation, bootID: fixture.boot, pg: fresh, excluded: true}
	if recoverUpdateBarrier(got.record, current) != updateBarrierEarlierBoot {
		t.Fatal("the installation's later boot stamp invalidated the recorded proof")
	}
}

func writeUpdateBarrierPG(t *testing.T, cell *Cell) {
	t.Helper()
	cell.cfg.Binaries.PostgresDir = t.TempDir()
	tools := map[string]string{
		"postgres": "#!/bin/sh\nprintf '0\\n'\n",
		"pg_controldata": `#!/bin/sh
printf '%s\n' \
 'pg_control version number: 1300' \
 'Catalog version number: 202307071' \
 'Database system identifier: 7161146583039329445' \
 'Database cluster state: shut down' \
 'Latest checkpoint location: 0/12000'
`,
	}
	for name, script := range tools {
		updateHoldCheck(t, os.WriteFile(filepath.Join(cell.cfg.Binaries.PostgresDir, name), []byte(script), 0o700))
	}
	for _, name := range []string{"global", "pg_twophase", "pg_tblspc", "base"} {
		updateHoldCheck(t, os.MkdirAll(cell.path("pg", name), 0o700))
	}
	for name, contents := range map[string][]byte{
		"PG_VERSION": []byte("16\n"), "postgresql.conf": []byte("# a\n"), "postgresql.auto.conf": nil,
		"pg_hba.conf": nil, "pg_ident.conf": nil, "global/pg_control": make([]byte, 8192), "base/100": []byte("relation"),
	} {
		updateHoldCheck(t, os.WriteFile(cell.path("pg", name), contents, 0o600))
	}
}

func copyUpdateBarrierPG(t *testing.T, source *Cell) *Cell {
	t.Helper()
	target, _ := unitCell(t)
	target.cfg.Binaries.PostgresDir = source.cfg.Binaries.PostgresDir
	updateHoldCheck(t, os.CopyFS(target.path("pg"), os.DirFS(source.path("pg"))))
	updateHoldCheck(t, fs.WalkDir(os.DirFS(source.path("pg")), ".", func(name string, entry fs.DirEntry, err error) error {
		updateHoldCheck(t, err)
		info, err := entry.Info()
		updateHoldCheck(t, err)
		path := target.path("pg", name)
		updateHoldCheck(t, os.Chmod(path, info.Mode().Perm()))
		return os.Chtimes(path, info.ModTime(), info.ModTime())
	}))
	return target
}

func TestUpdateBarrierDurableSource(t *testing.T) {
	for _, row := range []string{"copied_tree", "device", "inode", "change_time", "size", "mode_and_kind", "mtime", "name",
		"configuration_byte", "control_byte", "relation_byte", "control_value", "old_domain", "old_continuity_digest"} {
		t.Run(row, func(t *testing.T) {
			fixture := newUpdateBarrierFixture(t)
			cell := fixture.observation.source.cell
			writeUpdateBarrierPG(t, cell)
			relation := cell.path("pg", "base", "100")
			info, err := os.Stat(relation)
			updateHoldCheck(t, err)
			original, err := cell.readUpdateColdPG(t.Context())
			updateHoldCheck(t, err)
			fixture.observation.pg = original
			proc := newCensusFake()
			proc.namespace = "pid:[42]"
			proof, err := fixture.proof(t.Context(), proc)
			updateHoldCheck(t, err)
			if proof.answer != updateBarrierEarlierBoot {
				t.Fatal("test did not establish the stopped-source barrier")
			}
			current := updateBarrierObservation{installationID: updateStoppedInstallation, bootID: fixture.boot, excluded: true}
			want := updateBarrierUnknown
			switch row {
			case "copied_tree", "device", "inode", "change_time", "relation_byte":
				want = updateBarrierEarlierBoot
			}
			body := func(path string, data []byte) {
				info, err := os.Stat(path)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(path, data, 0o600))
				updateHoldCheck(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
			}
			var replacementInode uint64
			switch row {
			case "copied_tree":
				cell = copyUpdateBarrierPG(t, cell)
				current.bootID = "linux:146ec105-b53c-4c08-9e01-d6c571254740"
				if current.bootID == fixture.boot {
					current.bootID = "linux:146ec105-b53c-4c08-9e01-d6c571254741"
				}
			case "size":
				body(relation, []byte("relation+"))
			case "mode_and_kind", "name":
				parent := filepath.Dir(relation)
				dir, err := os.Stat(parent)
				updateHoldCheck(t, err)
				if row == "mode_and_kind" {
					updateHoldCheck(t, os.Remove(relation))
					updateHoldCheck(t, os.Mkdir(relation, 0o700))
					updateHoldCheck(t, os.Chtimes(relation, info.ModTime(), info.ModTime()))
					var stat syscall.Stat_t
					updateHoldCheck(t, syscall.Stat(relation, &stat))
					replacementInode = stat.Ino
				} else {
					updateHoldCheck(t, os.Rename(relation, filepath.Join(parent, "101")))
				}
				updateHoldCheck(t, os.Chtimes(parent, dir.ModTime(), dir.ModTime()))
			case "mtime":
				changed := info.ModTime().Add(time.Nanosecond)
				updateHoldCheck(t, os.Chtimes(relation, changed, changed))
			case "configuration_byte":
				body(cell.path("pg", "postgresql.conf"), []byte("# b\n"))
			case "control_byte":
				data := make([]byte, 8192)
				data[0] = 1
				body(cell.path("pg", "global", "pg_control"), data)
			case "relation_byte":
				body(relation, []byte("Relation"))
			case "old_domain", "old_continuity_digest":
				control := original.control
				fields := fmt.Sprintf("%q %q %q %q %q\n", control.version, control.catalog, control.system, control.state, control.checkpoint)
				old := fmt.Sprintf("witself-localcell-update-cold-v1\n%x\n%s", original.inventory, fields)
				if row == "old_continuity_digest" {
					old = fmt.Sprintf("witself-localcell-update-cold-v1\n%x\n%x\n%s", original.tree, original.controlDigest, fields)
				}
				proof.record.SourceDigest = fmt.Sprintf("%x", sha256.Sum256([]byte(old)))
			}
			current.pg, err = cell.readUpdateColdPGWithStat(t.Context(), func(fd int, st *syscall.Stat_t) error {
				err := syscall.Fstat(fd, st)
				switch row {
				case "copied_tree", "device":
					st.Dev++
				case "inode":
					st.Ino++
				case "change_time":
					st.Ctim.Sec++
				case "mode_and_kind":
					// Isolate mode and kind from the replacement directory's size.
					if st.Ino == replacementInode {
						st.Size = info.Size()
					}
				}
				return err
			})
			updateHoldCheck(t, err)
			if row == "control_value" {
				current.pg.control.checkpoint = "0/13000"
			}
			if got := recoverUpdateBarrier(proof.record, current); got != want {
				t.Fatalf("fresh source recovery = %s, want %s", got, want)
			}
			switch row {
			case "copied_tree":
				if original.root == current.pg.root || original.directory == current.pg.directory {
					t.Fatal("test did not move the PGDATA path and inode")
				}
				fallthrough
			case "device", "inode", "change_time":
				if original.tree == current.pg.tree {
					t.Fatal("in-run continuity missed a change of filesystem identity")
				}
			}
		})
	}
}
