package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

func TestUpdateTicketCandidateProof(t *testing.T) {
	for _, row := range []struct {
		name, member, value string
		clean               bool
	}{
		{"clean", "base/100", "candidate changed its relation after the copy", true},
		{"starting_up", "", "starting up", false},
		{"shutting_down", "", "shutting down", false},
		{"in_production", "", "in production", false},
		{"in_crash_recovery", "", "in crash recovery", false},
		{"in_archive_recovery", "", "in archive recovery", false},
		{"shut_down_in_recovery", "", "shut down in recovery", false},
		{"unknown_control", "", "unknown", false},
		{"wrong_system", "", "7161146583039329446", false},
		{"wrong_major", "PG_VERSION", "15\n", false},
		{"postmaster_pid", "postmaster.pid", "still present", false},
		{"two_phase", "pg_twophase/prepared", "", false},
		{"tablespace", "pg_tblspc/foreign", "", false},
		{"main_config", updatePGMain, "# another main config\n", false},
		{"auto_config", "postgresql.auto.conf", "# another auto config\n", false},
		{"auto_absent", "postgresql.auto.conf", "", true},
		{"auto_added", "postgresql.auto.conf", "", false},
		{"auto_removed", "postgresql.auto.conf", "", false},
		{"hba", updatePGHBA, "# another access config\n", false},
		{"ident", updatePGIdent, "# another identity config\n", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := completeUpdateWitnessFixture(t)
			cell := f.store.cell
			raw, err := os.ReadFile(filepath.Join(f.copyDir, checkpointInventoryName))
			updateHoldCheck(t, err)
			var inventory checkpointInventory
			updateHoldCheck(t, json.Unmarshal(raw, &inventory))
			parent, err := openUpdateLandDir(nil, f.copyDir)
			updateHoldCheck(t, err)
			defer func() { _ = parent.Close() }()
			pg, err := openUpdateLandDir(parent, "pg")
			updateHoldCheck(t, err)
			defer func() { _ = pg.Close() }()
			system := f.witness.initial.pg.control.system
			switch row.name {
			case "auto_absent", "auto_added":
				inventory.Entries = slices.DeleteFunc(inventory.Entries, func(entry checkpointInventoryEntry) bool {
					return entry.Path == "pg/"+row.member
				})
			}
			switch {
			case row.name == "auto_absent" || row.name == "auto_removed":
				updateHoldCheck(t, os.Remove(filepath.Join(f.copyDir, "pg", row.member)))
			case row.member != "":
				updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, "pg", row.member), []byte(row.value), 0o600))
			default:
				tool := filepath.Join(cell.cfg.Binaries.PostgresDir, "pg_controldata")
				script, err := os.ReadFile(tool)
				updateHoldCheck(t, err)
				old := "shut down"
				if row.name == "wrong_system" {
					old = system
				}
				updateHoldCheck(t, os.WriteFile(tool, []byte(strings.Replace(string(script), old, row.value, 1)), 0o700))
			}
			want := error(errUpdateTicketCandidate)
			if row.clean {
				want = nil
			}
			if got := cell.verifyUpdateTicketCold(t.Context(), parent, pg, inventory, system); got != want {
				t.Fatalf("candidate proof = %v, want %v", got, want)
			}
		})
	}
}

const (
	updateStoppedInstallation = "stopped-fixture"
	updateStoppedEarlierBoot  = "linux:146ec105-b53c-4c08-9e01-d6c571254743"
)

func TestUpdateStoppedRecordOpenPreservesAtime(t *testing.T) {
	// A noatime mount masks removal of the flag in the filesystem tests.
	source, err := parser.ParseFile(token.NewFileSet(), "update_cold_linux.go", nil, 0)
	updateHoldCheck(t, err)
	for _, decl := range source.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "openUpdateColdReader" {
			continue
		}
		opens, noAtime := 0, false
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok && len(call.Args) == 3 && types.ExprString(call.Fun) == "os.OpenFile" {
				opens++
				noAtime = strings.Contains(types.ExprString(call.Args[1]), "syscall.O_NOATIME")
			}
			return true
		})
		if opens == 1 && noAtime {
			return
		}
	}
	t.Fatal("the stopped-record opener requires O_NOATIME")
}

func TestUpdateColdProjectionFollowsWalk(t *testing.T) {
	// A refused or cancelled walk leaves no folder. Other tests make folders in
	// /tmp beside this one, so read the order from the source.
	source, err := parser.ParseFile(token.NewFileSet(), "update_cold_linux.go", nil, 0)
	updateHoldCheck(t, err)
	var order []string
	for _, decl := range source.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "readUpdateColdPGTree" {
			continue
		}
		for _, statement := range fn.Body.List {
			if check, ok := statement.(*ast.IfStmt); ok && check.Init == nil {
				if _, ends := check.Body.List[len(check.Body.List)-1].(*ast.ReturnStmt); ends {
					order = append(order, types.ExprString(check.Cond))
				}
			}
			ast.Inspect(statement, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					order = append(order, types.ExprString(call.Fun))
				}
				return true
			})
		}
	}
	order = slices.DeleteFunc(order, func(step string) bool {
		return !slices.Contains([]string{"walkUpdateColdPG", "err != nil", "len(needed) != 0", "os.MkdirTemp"}, step)
	})
	if !slices.Equal(order, []string{"walkUpdateColdPG", "err != nil", "len(needed) != 0", "os.MkdirTemp", "err != nil"}) {
		t.Fatalf("the private folder does not follow the finished walk: %q", order)
	}
}

func TestUpdateColdProjection(t *testing.T) {
	cell, _ := unitCell(t)
	writeUpdateBarrierPG(t, cell)
	updateHoldCheck(t, os.Remove(cell.path("pg", "postgresql.auto.conf")))
	seen := filepath.Join(t.TempDir(), "seen")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s' \"$2\" > '%s.name' && /bin/cp -pR \"$2\" '%s' && printf '0\\n'\n", seen, seen)
	updateHoldCheck(t, os.WriteFile(filepath.Join(cell.cfg.Binaries.PostgresDir, "postgres"), []byte(script), 0o700))
	if _, err := cell.readUpdateColdPG(t.Context()); err != nil {
		t.Fatalf("stopped source without an automatic configuration was refused: %v", err)
	}
	for _, name := range []string{"PG_VERSION", "global/pg_control", updatePGMain, "postgresql.auto.conf", updatePGHBA, updatePGIdent} {
		want, err := os.ReadFile(cell.path("pg", name))
		if name != "postgresql.auto.conf" {
			updateHoldCheck(t, err)
		}
		info, err := os.Lstat(filepath.Join(seen, name))
		updateHoldCheck(t, err)
		got, err := os.ReadFile(filepath.Join(seen, name))
		updateHoldCheck(t, err)
		if info.Mode() != 0o600 || string(got) != string(want) {
			t.Fatalf("the programs read another %s with mode %v", name, info.Mode())
		}
	}
	dir, err := os.ReadFile(seen + ".name")
	updateHoldCheck(t, err)
	if _, err := os.Lstat(string(dir)); !filepath.IsAbs(string(dir)) || !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a finished reading kept its private folder")
	}
}

func TestUpdateColdMissingName(t *testing.T) {
	cell, _ := unitCell(t)
	writeUpdateBarrierPG(t, cell)
	updateHoldCheck(t, os.Remove(cell.path("pg", updatePGIdent)))
	if _, err := cell.readUpdateColdPG(t.Context()); err != errUpdatePGLayout {
		t.Fatalf("stopped source without a required file returned %v", err)
	}
}

func TestUpdateStoppedRecordBounds(t *testing.T) {
	cell := updateHoldPairFixture(t)
	path := cell.path("run", "postgres.json")
	want := ProcessRecord{PID: 24}
	updateHoldCheck(t, writeAtomic(path, want, nil))
	record := paddedUpdateLocalRecord(t, path, updateStoreMaxBytes)
	var got ProcessRecord
	updateHoldCheck(t, os.WriteFile(path, []byte(record), 0o600))
	if err := readUpdateColdRecord(t.Context(), path, &got); err != nil || got.PID != want.PID {
		t.Fatal("stopped-source record at the limit was refused")
	}
	updateHoldCheck(t, os.WriteFile(path, []byte(record+" "), 0o600))
	if err := readUpdateColdRecord(t.Context(), path, &got); err != errUpdateServiceUnverified {
		t.Fatal("oversized stopped-source record with a valid prefix was accepted")
	}
	if err := readJSON(t.Context(), path, &got); err != nil || got.PID != want.PID {
		t.Fatal("the shipped decoder changed its handling of a valid prefix")
	}
}

func TestUpdateStoppedKernelDeparture(t *testing.T) {
	t.Run("occupied_pid", func(t *testing.T) {
		if confirmUpdateDeparture(os.Getpid()) {
			t.Fatal("kernel admitted its own live PID")
		}
	})
	t.Run("absent_pid", func(t *testing.T) {
		const aboveLinuxPIDLimit = 1 << 30
		if !confirmUpdateDeparture(aboveLinuxPIDLimit) {
			t.Fatal("kernel did not confirm absent PID")
		}
	})
}

func TestUpdateStoppedProcessEvidence(t *testing.T) {
	boot, err := serviceBootID()
	updateHoldCheck(t, err)
	earlier := updateStoppedEarlierBoot
	if earlier == boot {
		earlier = "linux:146ec105-b53c-4c08-9e01-d6c571254744"
	}
	gone := func(int) (string, bool, error) { return "", false, nil }
	live := func(int) (string, bool, error) { return boot + ":14", true, nil }
	unreadable := func(int) (string, bool, error) { return "", false, os.ErrPermission }
	for _, row := range []struct {
		name    string
		start   string
		recBoot string
		edit    func(*ProcessRecord)
		inspect func(int) (string, bool, error)
		want    error
	}{
		{name: "departed", start: boot + ":14", inspect: gone},
		{name: "earlier_boot", start: earlier + ":14", recBoot: earlier, inspect: live},
		{name: "reused_pid", start: boot + ":13", recBoot: boot, inspect: live},
		{name: "live_matching_identity", start: boot + ":14", inspect: live, want: errUpdateProcessAlive},
		{name: "unreadable_identity", start: boot + ":14", inspect: unreadable, want: errUpdateProcessUnproven},
		{name: "pending_launch", start: boot + ":14", edit: func(r *ProcessRecord) { r.LaunchPending = true }, inspect: gone, want: errUpdateProcessPending},
		{name: "wrong_root", start: boot + ":14", edit: func(r *ProcessRecord) { r.Root += ".other" }, inspect: gone, want: errUpdateProcessUnproven},
		{name: "wrong_component", start: boot + ":14", edit: func(r *ProcessRecord) { r.Component = "other" }, inspect: gone, want: errUpdateProcessUnproven},
		{name: "wrong_installation", start: boot + ":14", edit: func(r *ProcessRecord) { r.InstallationID = "other" }, inspect: gone, want: errUpdateProcessUnproven},
		{name: "invalid_pid", start: boot + ":14", edit: func(r *ProcessRecord) { r.PID = 1 }, inspect: gone, want: errUpdateProcessUnproven},
		{name: "invalid_birth", start: boot + ":014", inspect: live, want: errUpdateProcessUnproven},
		{name: "inconsistent_boot", start: boot + ":14", recBoot: earlier, inspect: gone, want: errUpdateProcessUnproven},
		{name: "malformed_live_birth", start: boot + ":14", inspect: func(int) (string, bool, error) { return "unknown", true, nil }, want: errUpdateProcessUnproven},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, component := range []string{"postgres", "server", "worker"} {
				t.Run(component, func(t *testing.T) {
					c := updateHoldPairFixture(t)
					record := ProcessRecord{PID: 24, Component: component, Root: c.cfg.Root, StartTime: row.start, BootID: row.recBoot}
					if row.edit != nil {
						row.edit(&record)
					}
					recordPath := c.path("run", component+".json")
					updateHoldCheck(t, writeAtomic(recordPath, record, nil))
					assertUpdateStoppedObservation(t, c, row.inspect, updateHostLeaseAbsent, row.want, recordPath)
				})
			}
		})
	}
}

func TestUpdateStoppedHostLease(t *testing.T) {
	boot, err := serviceBootID()
	updateHoldCheck(t, err)
	start := boot + ":14"
	gone := func(int) (string, bool, error) { return "", false, nil }
	for _, row := range []struct {
		name    string
		edit    func(*serviceLeaseIdentity)
		inspect func(int) (string, bool, error)
		host    updateHostLeaseState
		want    error
	}{
		{name: "absent", host: updateHostLeaseAbsent, inspect: gone},
		{name: "stale", edit: func(*serviceLeaseIdentity) {}, host: updateHostLeaseStale, inspect: gone},
		{name: "active", edit: func(*serviceLeaseIdentity) {}, inspect: func(int) (string, bool, error) { return start, true, nil }, want: errUpdateProcessAlive},
		{name: "active_wrong_installation", edit: func(l *serviceLeaseIdentity) { l.InstallationID = "other" }, inspect: func(int) (string, bool, error) { return start, true, nil }, want: errUpdateHostUnproven},
		{name: "unreadable", edit: func(*serviceLeaseIdentity) {}, inspect: func(int) (string, bool, error) { return "", false, os.ErrPermission }, want: errUpdateHostUnproven},
		{name: "wrong_installation", edit: func(l *serviceLeaseIdentity) { l.InstallationID = "other" }, inspect: gone, want: errUpdateHostUnproven},
		{name: "wrong_owner", edit: func(l *serviceLeaseIdentity) { l.Owner = "other" }, inspect: gone, want: errUpdateHostUnproven},
		{name: "absent_boot", edit: func(l *serviceLeaseIdentity) { l.BootID = "" }, inspect: gone, want: errUpdateHostUnproven},
		{name: "wrong_version", edit: func(l *serviceLeaseIdentity) { l.Version = 2 }, inspect: gone, want: errUpdateHostUnproven},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := updateHoldPairFixture(t)
			updateHoldCheck(t, os.Mkdir(c.path("service"), 0o700))
			var paths []string
			if row.edit != nil {
				record := serviceLeaseIdentity{
					Version: 1, BootID: boot, StartIdentity: start, PID: 24,
					Owner: strconv.Itoa(os.Geteuid()), InstallationID: updateStoppedInstallation,
				}
				row.edit(&record)
				path := c.path("service", "lease.json")
				updateHoldCheck(t, writeAtomic(path, record, nil))
				paths = append(paths, path)
			}
			assertUpdateStoppedObservation(t, c, row.inspect, row.host, row.want, paths...)
		})
	}
}

// writeLiveHostLease records the test process as the living service host.
func writeLiveHostLease(t *testing.T, c *Cell, installation string) {
	t.Helper()
	birth, live, err := updateColdProcessIdentity(os.Getpid())
	updateHoldCheck(t, err)
	if !live {
		t.Fatal("test process has no live identity")
	}
	updateHoldCheck(t, os.MkdirAll(c.path("service"), 0o700))
	updateHoldCheck(t, writeAtomic(c.path("service", "lease.json"), serviceLeaseIdentity{
		Version: 1, BootID: linuxRecordBoot(birth), StartIdentity: birth, PID: os.Getpid(),
		Owner: strconv.Itoa(os.Geteuid()), InstallationID: installation,
	}, nil))
}

func TestUpdateStoppedServiceState(t *testing.T) {
	for _, row := range []struct {
		name       string
		faulted    bool
		desired    string
		failures   int
		revision   uint64
		transition bool
		want       error
	}{
		{name: "below_circuit", desired: "stopped", failures: 4, revision: 2},
		{name: "stale_circuit", desired: "stopped", failures: 5, revision: 1},
		{name: "circuit", desired: "stopped", failures: 5, revision: 2, want: errUpdateServiceCircuit},
		{name: "faulted", desired: "stopped", faulted: true, want: errUpdateServiceFault},
		{name: "maintenance", desired: "maintenance", want: errUpdateServiceMaint},
		{name: "transition", desired: "stopped", transition: true, want: errUpdateServiceTransition},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := updateHoldPairFixture(t)
			updateHoldCheck(t, os.Mkdir(c.path("service"), 0o700))
			d := ServiceDescriptor{
				Version: 1, Root: c.cfg.Root, UID: strconv.Itoa(os.Geteuid()), InstallationID: updateStoppedInstallation,
				Scope: "user", Runtime: "local", Adapter: "foreground", ResourceProfile: "unconfigured",
				Revision: 3, RepairRevision: 2, Payload: ServicePayload{Host: c.path("host"), Generation: "fixture"},
				DesiredState: row.desired, Faulted: row.faulted,
			}
			descriptor := c.path("service", "descriptor.json")
			updateHoldCheck(t, writeAtomic(descriptor, d, nil))
			paths := []string{descriptor}
			if row.failures != 0 {
				path := c.path("service", "supervisor.json")
				updateHoldCheck(t, writeAtomic(path, repairFaultFailures(row.failures, row.revision), nil))
				paths = append(paths, path)
			}
			if row.transition {
				path := c.path("service", "transition.json")
				updateHoldCheck(t, os.WriteFile(path, []byte("transition"), 0o600))
				paths = append(paths, path)
			}
			unexpected := func(int) (string, bool, error) {
				t.Error("observation attempted to inspect an unrecorded process")
				return "", false, os.ErrInvalid
			}
			assertUpdateStoppedObservation(t, c, unexpected, updateHostLeaseAbsent, row.want, paths...)
		})
	}
}

func assertUpdateStoppedObservation(t *testing.T, c *Cell, inspect func(int) (string, bool, error), host updateHostLeaseState, want error, paths ...string) {
	t.Helper()
	before := updateHoldTree(t, c)
	times := make([]syscall.Stat_t, len(paths))
	for i, path := range paths {
		info, err := os.Stat(path)
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.Chtimes(path, time.Unix(2, 0), info.ModTime()))
		updateHoldCheck(t, syscall.Lstat(path, &times[i]))
	}
	var launches [3]ProcessRecord
	observed, err := c.observeUpdateStopped(t.Context(), updateStoppedInstallation, inspect, &launches)
	if observed != host || !errors.Is(err, want) {
		t.Fatalf("stopped observation = (%d, %v), want (%d, %v)", observed, err, host, want)
	}
	for i, path := range paths {
		var stat syscall.Stat_t
		updateHoldCheck(t, syscall.Lstat(path, &stat))
		prior := times[i]
		if stat.Atim != prior.Atim || stat.Mtim != prior.Mtim || stat.Ctim != prior.Ctim {
			t.Error(strings.TrimPrefix(path, c.cfg.Root) + " timestamps changed")
		}
	}
	updateHoldUnchanged(t, c, before)
}

func holdUpdateColdSource(t *testing.T, c *Cell) (updateColdSource, *lockfile.Guard) {
	t.Helper()
	for _, name := range []string{updateHoldOwnerFile, updateHoldRunFile, updateHoldHostFile} {
		updateHoldCheck(t, os.WriteFile(c.path(name), nil, 0o600))
	}
	hold, err := c.HoldUpdate(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, hold.Close()) })
	host, err := lockfile.AcquireExisting(t.Context(), c.cfg.Root, updateHoldHostFile)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, host.Close()) })
	return updateColdSource{cell: c, hold: hold, installationID: updateStoppedInstallation, hostSession: updateColdTestHost(func(ctx context.Context, root string) error {
		return host.RevalidateAt(ctx, root, updateHoldHostFile)
	})}, host
}

type updateColdTestHost func(context.Context, string) error

func (f updateColdTestHost) RevalidateHostSession(ctx context.Context, root string) error {
	if f == nil {
		return nil
	}
	return f(ctx, root)
}

type updateColdTestNilPair struct{}

func (*updateColdTestNilPair) RevalidatePair(context.Context, string) error { return nil }

func TestUpdateStoppedRunDirectoryReplacement(t *testing.T) {
	cell, _ := unitCell(t)
	record := ProcessRecord{PID: 24, StartTime: updateStoppedEarlierBoot + ":14", Root: cell.cfg.Root, Component: "postgres"}
	updateHoldCheck(t, writeAtomic(cell.path("run", "postgres.json"), record, nil))
	var launches [3]ProcessRecord
	_, err := cell.observeUpdateStopped(t.Context(), updateStoppedInstallation, func(int) (string, bool, error) {
		updateHoldCheck(t, os.Rename(cell.path("run"), cell.path("prior-run")))
		updateHoldCheck(t, os.Mkdir(cell.path("run"), 0o700))
		return "", false, nil
	}, &launches)
	if !errors.Is(err, errUpdateProcessUnproven) {
		t.Fatalf("accepted a replaced run directory: %v", err)
	}
}

func TestUpdateColdRequiresHolds(t *testing.T) {
	for _, row := range []struct {
		name string
		cut  func(*testing.T, *updateColdSource, *lockfile.Guard)
	}{
		{"unheld_pair", func(t *testing.T, s *updateColdSource, _ *lockfile.Guard) {
			updateHoldCheck(t, s.hold.(*UpdateHold).Close())
		}},
		{"other_root", func(t *testing.T, s *updateColdSource, _ *lockfile.Guard) {
			other, _ := unitCell(t)
			proof, _ := holdUpdateColdSource(t, other)
			s.cell, s.hostSession = other, proof.hostSession
		}},
		{"missing_pair", func(_ *testing.T, s *updateColdSource, _ *lockfile.Guard) {
			s.hold = nil
		}},
		{"typed_nil_pair", func(_ *testing.T, s *updateColdSource, _ *lockfile.Guard) {
			s.hold = (*updateColdTestNilPair)(nil)
		}},
		{"missing_host_proof", func(_ *testing.T, s *updateColdSource, _ *lockfile.Guard) {
			s.hostSession = nil
		}},
		{"typed_nil_host", func(_ *testing.T, s *updateColdSource, _ *lockfile.Guard) {
			s.hostSession = updateColdTestHost(nil)
		}},
		{"other_host_root", func(t *testing.T, s *updateColdSource, _ *lockfile.Guard) {
			other, _ := unitCell(t)
			proof, _ := holdUpdateColdSource(t, other)
			s.hostSession = proof.hostSession
		}},
		{"released_host", func(t *testing.T, _ *updateColdSource, h *lockfile.Guard) {
			updateHoldCheck(t, h.Close())
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell, _ := unitCell(t)
			source, host := holdUpdateColdSource(t, cell)
			row.cut(t, &source, host)
			if _, err := source.observeUpdateCold(t.Context(), nil); !errors.Is(err, errUpdateColdHold) {
				t.Fatalf("unheld observation reached the source: %v", err)
			}
			if _, err := (updateColdObservation{source: source}).syncUpdateCold(t.Context(), false); !errors.Is(err, errUpdateColdHold) {
				t.Fatalf("unheld observation reached the launch proof: %v", err)
			}
		})
	}
}

func TestUpdateColdHoldRefusalIsValueFree(t *testing.T) {
	cell, _ := unitCell(t)
	source, _ := holdUpdateColdSource(t, cell)
	source.hostSession = updateColdTestHost(func(context.Context, string) error {
		return &os.PathError{Op: "stat", Path: cell.path(updateHoldHostFile), Err: os.ErrNotExist}
	})
	if err := source.checkUpdateColdHolds(t.Context()); err != errUpdateColdHold {
		t.Fatal("hold refusal exposed the underlying filesystem error")
	}
}

func TestUpdateColdRecheckRejectsDurablyEquivalentReplacement(t *testing.T) {
	cell, _ := unitCell(t)
	writeUpdateBarrierPG(t, cell)
	source, _ := holdUpdateColdSource(t, cell)
	before, err := source.observeUpdateCold(t.Context(), nil)
	updateHoldCheck(t, err)

	relation := cell.path("pg", "base", "100")
	replacement := cell.path("replacement")
	info, err := os.Stat(relation)
	updateHoldCheck(t, err)
	parent, err := os.Stat(filepath.Dir(relation))
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(replacement, []byte("relation"), info.Mode().Perm()))
	updateHoldCheck(t, os.Chtimes(replacement, info.ModTime(), info.ModTime()))
	updateHoldCheck(t, os.Rename(replacement, relation))
	updateHoldCheck(t, os.Chtimes(filepath.Dir(relation), parent.ModTime(), parent.ModTime()))

	after, err := source.observeUpdateCold(t.Context(), nil)
	updateHoldCheck(t, err)
	if before.pg.updateColdDurableDigest() != after.pg.updateColdDurableDigest() {
		t.Fatal("fixture replacement changed the durable identity")
	}
	if err := before.recheckUpdateCold(t.Context(), nil, true); err != errUpdateColdChanged {
		t.Fatalf("in-run recheck accepted a replacement with matching durable identity: %v", err)
	}
	if _, err := source.observeUpdateDisposalSource(t.Context(), nil, before.pg); err != errUpdateColdChanged {
		t.Fatalf("disposal accepted a replacement with matching durable identity: %v", err)
	}
}

func TestUpdateDisposalSourceReadsWithoutProjection(t *testing.T) {
	cell, _ := unitCell(t)
	writeUpdateBarrierPG(t, cell)
	source, _ := holdUpdateColdSource(t, cell)
	initial, err := source.observeUpdateDisposalSource(t.Context(), nil, updateColdPG{})
	updateHoldCheck(t, err)
	for _, tool := range []string{"pg_controldata", "postgres"} {
		updateHoldCheck(t, os.Remove(filepath.Join(cell.cfg.Binaries.PostgresDir, tool)))
	}
	prior := updateColdPG{control: initial.control}
	t.Run("fresh_holder", func(t *testing.T) {
		got, err := source.observeUpdateDisposalSource(t.Context(), nil, prior)
		if err != nil || got != initial {
			t.Fatalf("write-free reading differs from the original: %v", err)
		}
	})
	t.Run("inconsistent_control", func(t *testing.T) {
		wrong := prior
		wrong.control.state = "in production"
		if _, err := source.observeUpdateDisposalSource(t.Context(), nil, wrong); err != errUpdatePGControl {
			t.Fatalf("accepted control without a stopped source: %v", err)
		}
	})
	t.Run("different_control_bytes", func(t *testing.T) {
		path := cell.path("pg", "global", "pg_control")
		info, err := os.Stat(path)
		updateHoldCheck(t, err)
		changed := make([]byte, 8192)
		changed[0] = 1
		updateHoldCheck(t, os.WriteFile(path, changed, 0o600))
		updateHoldCheck(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
		got, err := source.observeUpdateDisposalSource(t.Context(), nil, prior)
		updateHoldCheck(t, err)
		if got.updateColdDurableDigest() == initial.updateColdDurableDigest() {
			t.Fatal("reused control tuple hid changed raw control bytes")
		}
	})
	t.Run("postmaster_pid", func(t *testing.T) {
		pid := cell.path("pg", "postmaster.pid")
		updateHoldCheck(t, os.WriteFile(pid, []byte("1\n"), 0o600))
		t.Cleanup(func() { updateHoldCheck(t, os.Remove(pid)) })
		if _, err := source.observeUpdateDisposalSource(t.Context(), nil, prior); err != errUpdatePGPID {
			t.Fatalf("accepted a source with a postmaster PID: %v", err)
		}
	})
}

func writeUpdateColdServiceRefusal(t *testing.T, f disposalFixture, want error) {
	t.Helper()
	cell := f.store.cell
	d := ServiceDescriptor{
		Version: 1, Root: cell.cfg.Root, UID: strconv.Itoa(os.Geteuid()), InstallationID: f.key.installation,
		Scope: "user", Runtime: "local", Adapter: "foreground", ResourceProfile: "unconfigured",
		Revision: 3, RepairRevision: 2, Payload: ServicePayload{Host: cell.path("host"), Generation: "fixture"},
		DesiredState: "stopped", Faulted: want == errUpdateServiceFault,
	}
	if want == errUpdateServiceMaint {
		d.DesiredState = "maintenance"
	}
	updateHoldCheck(t, writeAtomic(cell.path("service", "descriptor.json"), d, nil))
	switch want {
	case errUpdateServiceTransition:
		updateHoldCheck(t, os.WriteFile(cell.path("service", "transition.json"), []byte("transition"), 0o600))
	case errUpdateServiceCircuit:
		updateHoldCheck(t, writeAtomic(cell.path("service", "supervisor.json"), repairFaultFailures(5, d.RepairRevision), nil))
	}
}

func TestUpdateDisposalServiceState(t *testing.T) {
	for _, row := range []struct {
		name string
		want error
		cut  bool
	}{
		{"transition", errUpdateServiceTransition, false},
		{"fault", errUpdateServiceFault, false},
		{"five_failures", errUpdateServiceCircuit, false},
		{"maintenance", errUpdateServiceMaint, false},
		{"transition_after_unlink", errUpdateServiceTransition, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			f.seedCopy(t)
			if row.cut {
				f.ticket(t)
				f.cutFirstUnlink(t)
				f.renew(t)
			}
			writeUpdateColdServiceRefusal(t, f, row.want)
			prep, _, err := f.store.readUpdatePreparationSet(t.Context(), filepath.Dir(f.copyDir))
			updateHoldCheck(t, err)
			source := f.witness.initial.source
			if _, err := source.observeUpdateCold(t.Context(), &prep.Fence); err != row.want {
				t.Fatalf("fresh source admission returned %v, want %v", err, row.want)
			}
			f.runToTerminal(t, false)
			if _, err := os.Lstat(f.copyDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("abort left the private copy in place")
			}
			if err := f.store.cell.observeUpdateService(t.Context(), f.key.installation); err != row.want {
				t.Fatalf("abort changed the service refusal: got %v, want %v", err, row.want)
			}
		})
	}
}

func TestUpdateDisposalSourceStillRequiresExclusion(t *testing.T) {
	for _, row := range []struct {
		name string
		want error
	}{
		{"live_process", errUpdateProcessAlive},
		{"postmaster_pid", errUpdatePGPID},
		{"wrong_fence", errUpdateColdMaintenance},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			f.seedCopy(t)
			updateHoldCheck(t, f.apply(t, update.NextRecordAbort))
			c := f.store.cell
			prep, _, err := f.store.readUpdatePreparationSet(t.Context(), filepath.Dir(f.copyDir))
			updateHoldCheck(t, err)
			switch row.name {
			case "live_process":
				pid := os.Getpid()
				start, live, err := updateColdProcessIdentity(pid)
				updateHoldCheck(t, err)
				if !live {
					t.Fatal("fixture process has no live identity")
				}
				record := ProcessRecord{Root: c.cfg.Root, Component: "server", InstallationID: f.key.installation, PID: pid, StartTime: start}
				updateHoldCheck(t, writeAtomic(c.path("run", "server.json"), record, nil))
			case "postmaster_pid":
				updateHoldCheck(t, os.WriteFile(c.path("pg", "postmaster.pid"), nil, 0o600))
			case "wrong_fence":
				wrong := prep.Fence
				wrong.Since = wrong.Since.Add(time.Second)
				updateHoldCheck(t, writeAtomic(c.path("journal", "maintenance.json"), wrong, nil))
			}
			if _, err := f.store.cold.observeUpdateDisposalSource(t.Context(), &prep.Fence, updateColdPG{}); err != row.want {
				t.Fatalf("disposal source observation returned %v, want %v", err, row.want)
			}
			if err := f.apply(t, update.NextPublishDisposal); !errors.Is(err, errUpdateDisposalSource) {
				t.Fatalf("ticket publication returned %v without stopped, fenced source evidence", err)
			}
			if _, err := os.Lstat(filepath.Join(filepath.Dir(f.copyDir), updateDisposalName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("disposal ticket exists without stopped, fenced source evidence")
			}
			for _, path := range []string{c.path("pg", "PG_VERSION"), filepath.Join(f.copyDir, "pg", "unlisted-file")} {
				_, err := os.Lstat(path)
				updateHoldCheck(t, err)
			}
		})
	}
}

func TestUpdateColdSourceContinuity(t *testing.T) {
	for _, row := range []string{"flush_cut", "changed_after_flush", "changed_after_copy", "changed_before_activation", "wrong_fence", "unknown_barrier", "launch_after_census", "unchanged"} {
		t.Run(row, func(t *testing.T) {
			cell := updateColdNativeFixture(t)
			m, err := readManifest(t.Context(), cell.cfg.Root)
			updateHoldCheck(t, err)
			m.AccountID, m.LastVerifiedSchemaVersion = "acc_aaaaaaaaaaaaaaaa", 100
			m.PrincipalLayoutVersion, m.PrincipalRoles = PrincipalLayoutVersion, installerRoleNames()
			updateHoldCheck(t, writeAtomic(cell.path("manifest.json"), m, nil))
			updateHoldCheck(t, cell.makePassword())
			updateHoldCheck(t, cell.makePrincipalPasswords(t.Context(), m))
			source, _ := holdUpdateColdSource(t, cell)
			source.installationID = m.InstallationID
			updateHoldCheck(t, os.MkdirAll(cell.path("service"), 0o700))
			updateHoldCheck(t, writeAtomic(cell.path("service", "boot.json"), serviceBootRecord{source.installationID, updateStoppedEarlierBoot}, nil))
			fake := newCensusFake()
			fake.namespace = "nested"
			survey := cell.processSurvey(fake)
			fence := maintenanceFence{Generation: 42, OperationID: "cold-stop", Since: time.Now().UTC()}
			changeConfig := func() {
				updateColdNativeWrite(t, cell.path("pg", "postgresql.auto.conf"), []byte("# changed while staying disabled\n"))
			}
			var calls int
			original := syncFile
			t.Cleanup(func() { syncFile = original })
			syncFile = func(f *os.File) error {
				if f.Name() != "pg" && !strings.HasPrefix(f.Name(), "pg/") {
					return original(f)
				}
				calls++
				if row == "flush_cut" && calls == 2 {
					return os.ErrPermission
				}
				if err := original(f); err != nil {
					return err
				}
				if row == "changed_after_flush" && f.Name() == "pg" {
					changeConfig()
				}
				return nil
			}
			observation, err := source.observeUpdateCold(t.Context(), nil)
			updateHoldCheck(t, err)
			witness, err := observation.syncUpdateColdWith(t.Context(), survey, func() (string, error) {
				boot, err := serviceBootID()
				if row == "launch_after_census" && err == nil {
					record := ProcessRecord{PID: 1<<31 - 1, StartTime: boot + ":14", BootID: boot, Root: cell.cfg.Root, Component: "postgres"}
					updateHoldCheck(t, writeAtomic(cell.path("run", "postgres.json"), record, nil))
				}
				return boot, err
			}, row != "unknown_barrier")
			switch row {
			case "flush_cut":
				if err == nil || calls != 2 {
					t.Fatalf("flush cut was passed or retried: calls=%d error=%v", calls, err)
				}
				return
			case "changed_after_flush":
				if !errors.Is(err, errUpdateColdChanged) {
					t.Fatalf("changed source accepted after sync: %v", err)
				}
				return
			case "launch_after_census":
				if !errors.Is(err, errUpdateColdChanged) || witness.barrier != (updateBarrierRecord{}) {
					t.Fatalf("new launch after census was not refused: %v", err)
				}
				return
			case "unknown_barrier":
				if !errors.Is(err, errUpdateBarrierUnknown) || calls != 0 || witness.barrier != (updateBarrierRecord{}) {
					t.Fatalf("unknown barrier reached the sync or produced a witness: calls=%d error=%v", calls, err)
				}
				return
			}
			updateHoldCheck(t, err)
			if witness.barrier.Method != updateBarrierEarlierBoot || witness.barrier.SourceDigest != observation.pg.updateColdDurableDigest() {
				t.Fatal("synced source witness did not bind the admitted barrier and inventory")
			}
			updateHoldCheck(t, writeAtomic(cell.path("journal", "maintenance.json"), fence, nil))
			if row == "wrong_fence" {
				wrong := fence
				wrong.OperationID = "another-operation"
				if err := witness.checkUpdateColdAfterCopy(t.Context(), wrong); !errors.Is(err, errUpdateColdMaintenance) {
					t.Fatalf("wrong fence accepted at the copy boundary: %v", err)
				}
				return
			}
			if row == "changed_after_copy" {
				changeConfig()
				if err := witness.checkUpdateColdAfterCopy(t.Context(), fence); !errors.Is(err, errUpdateColdChanged) {
					t.Fatalf("changed source accepted after copy: %v", err)
				}
				return
			}
			updateHoldCheck(t, witness.checkUpdateColdAfterCopy(t.Context(), fence))
			if row == "changed_before_activation" {
				changeConfig()
				if err := witness.checkUpdateColdBeforeActivation(t.Context(), fence); !errors.Is(err, errUpdateColdChanged) {
					t.Fatalf("changed source accepted at the activation boundary: %v", err)
				}
				return
			}
			updateHoldCheck(t, witness.checkUpdateColdBeforeActivation(t.Context(), fence))
		})
	}
}

func TestUpdateColdPlanRebuildInNewProcess(t *testing.T) {
	const childRoot = "WITSELF_TEST_COLD_REBUILD_ROOT"
	if root := os.Getenv(childRoot); root != "" {
		cell, err := New(Config{Root: root, Timeout: time.Second})
		updateHoldCheck(t, err)
		cell.cfg.Binaries.PostgresDir = os.Getenv("WITSELF_TEST_COLD_REBUILD_PGBIN")
		generation, err := strconv.Atoi(os.Getenv("WITSELF_TEST_COLD_REBUILD_GENERATION"))
		updateHoldCheck(t, err)
		key := updateTxnKey{installation: "copy-installation", operation: os.Getenv("WITSELF_TEST_COLD_REBUILD_OPERATION"), generation: generation}
		store := openUpdateStoreFixture(t, cell)
		host, err := lockfile.AcquireExisting(t.Context(), root, updateHoldHostFile)
		updateHoldCheck(t, err)
		t.Cleanup(func() { updateHoldCheck(t, host.Close()) })
		source := updateColdSource{cell: cell, hold: store.hold, installationID: key.installation,
			hostSession: updateColdTestHost(func(ctx context.Context, root string) error {
				return host.RevalidateAt(ctx, root, updateHoldHostFile)
			})}
		reader, err := store.underUpdateColdSource(source)
		updateHoldCheck(t, err)
		rebuilt, err := reader.rebuildUpdateCopyPlan(t.Context(), key)
		updateHoldCheck(t, err)
		expected, err := os.ReadFile(os.Getenv("WITSELF_TEST_COLD_REBUILD_EXPECTED"))
		updateHoldCheck(t, err)
		if fmt.Sprintf("%#v\n%#v\n%#v", rebuilt.plan.entries, rebuilt.plan.source, rebuilt.barrier) != string(expected) {
			t.Fatal("the writer's plan or barrier differed in a new process")
		}
		seen, err := reader.readUpdateCopy(t.Context(), key, rebuilt)
		updateHoldCheck(t, err)
		phase, err := strconv.Atoi(os.Getenv("WITSELF_TEST_COLD_REBUILD_PHASE"))
		updateHoldCheck(t, err)
		if int(seen.phase) != phase {
			t.Fatalf("recovered copy phase = %v, want %d", seen.phase, phase)
		}
		if seen.phase == updateCopyWitnessed {
			updateHoldCheck(t, reader.verifyUpdateCopyBytes(t.Context(), key, rebuilt))
			updateHoldCheck(t, reader.verifyUpdateSourceBytes(t.Context(), key, rebuilt))
		}
		disposal := newDisposalFixtureFromCopy(t, updateCopyTestFixture{
			store: store, key: key, witness: rebuilt, copyDir: cell.path("journal", "updates", key.operation, updateCopyDirectory),
		})
		disposal.runToTerminal(t, false)
		return
	}
	for _, row := range []struct {
		name string
		want updateCopyPhase
	}{
		{"interrupted", updateCopyPartial},
		{"complete", updateCopyComplete},
		{"witnessed", updateCopyWitnessed},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking)
			runCopy := func() error { return f.store.copyUpdateCold(t.Context(), f.key, f.witness) }
			if row.want == updateCopyPartial {
				err := updateCopyTestHooks(func(stage string) error {
					if stage == "record-create" {
						return errUpdateCopyEffect
					}
					return nil
				}, nil, runCopy)
				if err != errUpdateCopyEffect {
					t.Fatal("the copy did not stop before inventory publication")
				}
			} else {
				updateHoldCheck(t, runCopy())
			}
			if row.want == updateCopyWitnessed {
				publishUpdateWitnessFixture(t, f)
			}

			expected := filepath.Join(t.TempDir(), "plan")
			updateHoldCheck(t, os.WriteFile(expected, fmt.Appendf(nil, "%#v\n%#v\n%#v",
				f.witness.plan.entries, f.witness.plan.source, f.witness.barrier), 0o600))
			updateHoldCheck(t, f.host.Close())
			updateHoldCheck(t, f.store.hold.Close())
			testBinary, err := os.Executable()
			updateHoldCheck(t, err)
			cmd := exec.CommandContext(t.Context(), testBinary, "-test.run=^TestUpdateColdPlanRebuildInNewProcess$")
			cmd.Env = []string{
				childRoot + "=" + f.store.cell.cfg.Root,
				"WITSELF_TEST_COLD_REBUILD_PGBIN=" + f.store.cell.cfg.Binaries.PostgresDir,
				"WITSELF_TEST_COLD_REBUILD_OPERATION=" + f.key.operation,
				"WITSELF_TEST_COLD_REBUILD_GENERATION=" + strconv.Itoa(f.key.generation),
				"WITSELF_TEST_COLD_REBUILD_EXPECTED=" + expected,
				"WITSELF_TEST_COLD_REBUILD_PHASE=" + strconv.Itoa(int(row.want)),
				"WITSELF_HOME=" + t.TempDir(),
				"DSH_HOME=" + t.TempDir(),
				"TMPDIR=" + t.TempDir(),
				"GOMAXPROCS=2",
			}
			if err := cmd.Run(); err != nil {
				t.Fatal("the new-process reader refused the stopped source or private copy")
			}
			if _, err := os.Lstat(f.copyDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("the new holder did not settle disposal of the private copy")
			}
		})
	}
}

func TestUpdateColdPlanRebuildIgnoresServiceAdmission(t *testing.T) {
	for _, name := range []string{"before_plan", "after_plan"} {
		t.Run(name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			f.fresh(t)
			source := &f.witness.initial.source
			if name == "before_plan" {
				writeUpdateColdServiceRefusal(t, f, errUpdateServiceTransition)
			} else {
				underlying := source.hostSession
				calls := 0
				source.hostSession = updateColdTestHost(func(ctx context.Context, path string) error {
					calls++
					// The fourth hold check starts the recheck after building the plan.
					if calls == 4 {
						writeUpdateColdServiceRefusal(t, f, errUpdateServiceTransition)
					}
					return underlying.RevalidateHostSession(ctx, path)
				})
			}
			f.bind(t)
			rebuilt, err := f.store.rebuildUpdateCopyPlan(t.Context(), f.key)
			if err != nil || rebuilt.plan == nil {
				t.Fatalf("plan reconstruction required service admission: %v", err)
			}
			if err := f.store.cell.observeUpdateService(t.Context(), f.key.installation); err != errUpdateServiceTransition {
				t.Fatalf("plan reconstruction did not leave the service transition in place: %v", err)
			}
		})
	}
}

func TestUpdateColdPlanRebuildRefusesLostSource(t *testing.T) {
	for _, name := range []string{"relation_name", "relation_size", "relation_mode", "relation_time", "relation_added",
		"relation_missing", "relation_hard_link", "relation_symlink", "configuration_bytes",
		"control_bytes", "control_identity", "control_state", "postgres_version", "prepared", "tablespace", "postmaster_pid",
		"launch_pending", "barrier", "fence", "copy_support_directory", "source_during_rebuild", "hold", "end_hold",
		"operation_replaced"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateCopyTestFixture(t, nil, 0)
			updateHoldCheck(t, os.Mkdir(f.copyDir, 0o700))
			c := f.store.cell
			relation := c.path(updateCopyTestRelation)
			switch name {
			case "relation_name":
				updateHoldCheck(t, os.Rename(relation, c.path("pg", "base", "101")))
			case "relation_size":
				updateHoldCheck(t, os.Truncate(relation, 1))
			case "relation_mode":
				updateHoldCheck(t, os.Chmod(relation, 0o644))
			case "relation_time":
				updateHoldCheck(t, os.Chtimes(relation, time.Unix(1, 0), time.Unix(1, 0)))
			case "relation_added":
				updateHoldCheck(t, os.WriteFile(c.path("pg", "base", "101"), nil, 0o600))
			case "relation_missing":
				updateHoldCheck(t, os.Remove(relation))
			case "relation_hard_link":
				updateHoldCheck(t, os.Link(relation, c.path("other")))
			case "relation_symlink":
				updateHoldCheck(t, os.Remove(relation))
				updateHoldCheck(t, os.Symlink("../PG_VERSION", relation))
			case "configuration_bytes":
				path := c.path("pg", "postgresql.conf")
				info, err := os.Stat(path)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(path, []byte("# b\n"), 0o600))
				updateHoldCheck(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
			case "control_bytes":
				path := c.path("pg", "global", "pg_control")
				info, err := os.Stat(path)
				updateHoldCheck(t, err)
				raw := make([]byte, 8192)
				raw[0] = 1
				updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
				updateHoldCheck(t, os.Chtimes(path, info.ModTime(), info.ModTime()))
			case "control_identity", "control_state":
				path := filepath.Join(c.cfg.Binaries.PostgresDir, "pg_controldata")
				raw, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				old, next := "0/12000", "0/12001"
				if name == "control_state" {
					old, next = "shut down", "in production"
				}
				updateHoldCheck(t, os.WriteFile(path, []byte(strings.Replace(string(raw), old, next, 1)), 0o700))
			case "postgres_version":
				updateHoldCheck(t, os.WriteFile(c.path("pg", "PG_VERSION"), []byte("17\n"), 0o600))
			case "prepared":
				updateHoldCheck(t, os.WriteFile(c.path("pg", "pg_twophase", "00000001"), nil, 0o600))
			case "tablespace":
				updateHoldCheck(t, os.WriteFile(c.path("pg", "pg_tblspc", "100"), nil, 0o600))
			case "postmaster_pid":
				updateHoldCheck(t, os.WriteFile(c.path("pg", "postmaster.pid"), nil, 0o600))
			case "launch_pending":
				record := ProcessRecord{Root: c.cfg.Root, Component: "postgres", InstallationID: f.key.installation, LaunchPending: true}
				updateHoldCheck(t, writeAtomic(c.path("run", "postgres.json"), record, nil))
			case "barrier":
				updateHoldCheck(t, os.Remove(filepath.Join(filepath.Dir(f.copyDir), "preparation.json")))
			case "fence":
				updateHoldCheck(t, os.Remove(c.path("journal", "maintenance.json")))
			case "copy_support_directory":
				updateHoldCheck(t, os.Rename(c.path("run", "credentials"), c.path("run", "credentials-away")))
			}
			f.fresh(t)
			source := f.witness.initial.source
			remainingCopy := f.copyDir
			switch name {
			case "hold":
				source.hostSession = updateColdTestHost(func(context.Context, string) error { return os.ErrPermission })
			case "source_during_rebuild", "end_hold", "operation_replaced":
				underlying := source.hostSession
				calls := 0
				source.hostSession = updateColdTestHost(func(ctx context.Context, path string) error {
					calls++
					// Revalidation brackets reconstructing the plan.
					if name == "source_during_rebuild" && calls == 4 {
						updateHoldCheck(t, os.Chtimes(relation, time.Unix(1, 0), time.Unix(1, 0)))
					}
					if name == "end_hold" && calls == 6 {
						return os.ErrPermission
					}
					if name == "operation_replaced" && calls == 6 {
						parent := filepath.Dir(f.copyDir)
						moved := parent + "-outside"
						updateHoldCheck(t, os.Rename(parent, moved))
						updateHoldCheck(t, os.Mkdir(parent, 0o700))
						remainingCopy = filepath.Join(moved, updateCopyDirectory)
					}
					return underlying.RevalidateHostSession(ctx, path)
				})
			}
			store, err := f.store.underUpdateColdSource(source)
			updateHoldCheck(t, err)
			witness, err := store.rebuildUpdateCopyPlan(t.Context(), f.key)
			if err != errUpdateColdChanged || witness.plan != nil {
				t.Fatal("the new holder recovered a plan without the same cold source evidence")
			}
			if info, err := os.Lstat(remainingCopy); err != nil || !info.IsDir() {
				t.Fatal("the failed reconstruction removed the interrupted copy")
			}
		})
	}
}

func TestUpdateColdBeforeSwitchAnswers(t *testing.T) {
	for _, row := range []struct {
		name    string
		restart bool
		want    updateColdSwitchState
	}{
		{"unchanged", false, updateColdSwitchUnchanged},
		{"unchanged_after_restart", true, updateColdSwitchUnchanged},
		{"started_candidate", false, updateColdSwitchUnchanged},
		{"started_candidate_after_restart", true, updateColdSwitchUnchanged},
		{"descriptor_bytes", false, updateColdSwitchChanged},
		{"descriptor_bytes_after_restart", true, updateColdSwitchChanged},
		{"descriptor_and_caller", false, updateColdSwitchLost},
		{"descriptor_and_caller_after_restart", true, updateColdSwitchLost},
		{"plan_digest_stale", false, updateColdSwitchLost},
		{"plan_digest_stale_after_restart", true, updateColdSwitchLost},
		{"preparation_replaced_between_reads", false, updateColdSwitchLost},
		{"preparation_replaced_between_reads_after_restart", true, updateColdSwitchLost},
		{"descriptor_none", false, updateColdSwitchUnchanged},
		{"descriptor_none_after_restart", true, updateColdSwitchUnchanged},
		{"descriptor_appeared", false, updateColdSwitchChanged},
		{"descriptor_absent", false, updateColdSwitchChanged},
		{"descriptor_unproved", false, updateColdSwitchLost},
		{"descriptor_none_unreadable", true, updateColdSwitchLost},
		{"manifest_bytes", false, updateColdSwitchChanged},
		{"manifest_bytes_after_restart", true, updateColdSwitchChanged},
		{"fence", false, updateColdSwitchChanged},
		{"fence_unproved", false, updateColdSwitchLost},
		{"service_transition", false, updateColdSwitchChanged},
		{"service_unproved", false, updateColdSwitchLost},
		{"coldness", false, updateColdSwitchLost},
		{"launch_pending", false, updateColdSwitchLost},
		{"source_control", true, updateColdSwitchLost},
		{"source_relation_after_restart", true, updateColdSwitchLost},
		{"durable_witness", true, updateColdSwitchLost},
		{"copy_absent", false, updateColdSwitchLost},
		{"copy_witness", false, updateColdSwitchLost},
		{"copy_manifest", false, updateColdSwitchLost},
		{"prior_barrier", false, updateColdSwitchLost},
		{"prior_host", false, updateColdSwitchLost},
		{"prior_launch", false, updateColdSwitchLost},
		{"prior_witness", false, updateColdSwitchLost},
		{"hold", false, updateColdSwitchLost},
		{"end_hold", false, updateColdSwitchLost},
		{"source_loss_precedes_descriptor_change", false, updateColdSwitchLost},
	} {
		t.Run(row.name, func(t *testing.T) {
			var descriptor ServiceDescriptor
			f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking, func(p *updatePreparationInput) {
				root := p.Initial.Scope.Root
				descriptor = ServiceDescriptor{
					Version: 1, Root: root, UID: strconv.Itoa(os.Geteuid()), InstallationID: p.Initial.Scope.InstallationID,
					Scope: "user", Runtime: "local", Adapter: "foreground", ResourceProfile: "unconfigured",
					Revision: 3, RepairRevision: 2, Payload: ServicePayload{Host: filepath.Join(root, "host"), Generation: "fixture"},
					DesiredState: "stopped",
				}
				path := filepath.Join(root, "service", "descriptor.json")
				switch row.name {
				case "descriptor_none", "descriptor_none_after_restart", "descriptor_appeared", "descriptor_none_unreadable":
					p.plan.PriorDescriptor = updatePlanNoPriorDescriptor
					return
				}
				updateHoldCheck(t, writeAtomic(path, descriptor, nil))
				raw, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				p.plan.PriorDescriptor = update.Digest(raw)
			})
			c := f.store.cell
			path := c.path("service", "descriptor.json")
			updateHoldCheck(t, f.store.copyUpdateCold(t.Context(), f.key, f.witness))
			_, err := f.store.publishUpdateCopyWitness(t.Context(), f.key, f.witness)
			updateHoldCheck(t, err)
			prior := &f.witness
			if row.restart {
				f.fresh(t)
				prior = nil
			}
			dir := filepath.Dir(f.copyDir)
			prep, plan, err := f.store.readUpdatePreparationSet(t.Context(), dir)
			updateHoldCheck(t, err)
			callerDescriptor := plan.PriorDescriptor
			source := f.witness.initial.source
			preparationReplaced := false
			switch row.name {
			case "started_candidate", "started_candidate_after_restart":
				updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, "pg", "postmaster.pid"), nil, 0o600))
			case "descriptor_appeared", "descriptor_none_unreadable":
				updateHoldCheck(t, writeAtomic(path, descriptor, nil))
				if row.name == "descriptor_none_unreadable" {
					updateHoldCheck(t, os.Chmod(path, 0o644))
				}
			case "descriptor_bytes", "descriptor_bytes_after_restart", "source_loss_precedes_descriptor_change":
				raw, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(path, append(raw, ' '), 0o600))
				if row.name == "source_loss_precedes_descriptor_change" {
					updateHoldCheck(t, os.WriteFile(c.path("pg", "postmaster.pid"), nil, 0o600))
				}
			case "descriptor_and_caller", "descriptor_and_caller_after_restart":
				raw, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				changed := append(raw, ' ')
				updateHoldCheck(t, os.WriteFile(path, changed, 0o600))
				callerDescriptor = update.Digest(changed)
			case "plan_digest_stale", "plan_digest_stale_after_restart":
				journal, err := os.ReadFile(filepath.Join(dir, updateOldJournalName))
				updateHoldCheck(t, err)
				plan.ServiceEnabled = !plan.ServiceEnabled
				changed, err := plan.updatePlanBytes(journal)
				updateHoldCheck(t, err)
				decoded, err := decodeUpdatePlan(changed, journal)
				updateHoldCheck(t, err)
				if !decoded.matchesUpdatePreparation(prep) || update.Digest(changed) == prep.BindingPlan {
					t.Fatal("replacement plan must fit the preparation except for the stale digest")
				}
				updateHoldCheck(t, os.WriteFile(filepath.Join(dir, updatePlanName), changed, 0o600))
			case "preparation_replaced_between_reads", "preparation_replaced_between_reads_after_restart":
				replacement := prep
				replacement.Witness.PID++
				changed, err := f.store.updatePreparationBytes(replacement)
				updateHoldCheck(t, err)
				underlying := source.hostSession
				calls := 0
				source.hostSession = updateColdTestHost(func(ctx context.Context, path string) error {
					calls++
					// The cold data check revalidates after withUpdateOperation read the first preparation.
					if calls == 2 {
						updateHoldCheck(t, os.WriteFile(filepath.Join(dir, updatePreparationName), changed, 0o600))
						stored, _, err := f.store.readUpdatePreparationSet(ctx, dir)
						updateHoldCheck(t, err)
						if stored.Witness != replacement.Witness {
							t.Fatal("second read did not admit the replacement preparation set")
						}
						preparationReplaced = true
					}
					return underlying.RevalidateHostSession(ctx, path)
				})
			case "descriptor_absent":
				updateHoldCheck(t, os.Remove(path))
			case "descriptor_unproved":
				updateHoldCheck(t, os.Chmod(path, 0o644))
			case "manifest_bytes", "manifest_bytes_after_restart":
				path := c.path("manifest.json")
				raw, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(path, append(raw, ' '), 0o600))
			case "copy_manifest":
				path := c.path("manifest.json")
				raw, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				changed := strings.Replace(string(raw), `"last_verified_schema_version":100`, `"last_verified_schema_version":101`, 1)
				if changed == string(raw) {
					t.Fatal("fixture did not change the manifest schema version")
				}
				updateHoldCheck(t, os.WriteFile(path, []byte(changed), 0o600))
				updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, "manifest.json"), []byte(changed), 0o600))
			case "fence":
				updateHoldCheck(t, os.Remove(c.path("journal", "maintenance.json")))
			case "fence_unproved":
				updateHoldCheck(t, os.WriteFile(c.path("journal", "maintenance.json"), []byte("{"), 0o600))
			case "service_transition":
				updateHoldCheck(t, os.WriteFile(c.path("service", "transition.json"), nil, 0o600))
			case "service_unproved":
				updateHoldCheck(t, os.WriteFile(c.path("service", "supervisor.json"), []byte("{"), 0o600))
			case "coldness":
				updateHoldCheck(t, os.WriteFile(c.path("pg", "postmaster.pid"), nil, 0o600))
			case "launch_pending":
				record := ProcessRecord{Root: c.cfg.Root, Component: "postgres", InstallationID: f.key.installation, LaunchPending: true}
				updateHoldCheck(t, writeAtomic(c.path("run", "postgres.json"), record, nil))
			case "source_control":
				raw := make([]byte, 8192)
				raw[0] = 1
				updateHoldCheck(t, os.WriteFile(c.path("pg", "global", "pg_control"), raw, 0o600))
			case "source_relation_after_restart":
				updateHoldCheck(t, os.Chtimes(c.path(updateCopyTestRelation), time.Unix(1, 0), time.Unix(1, 0)))
			case "durable_witness":
				updateHoldCheck(t, os.Remove(filepath.Join(filepath.Dir(f.copyDir), "preparation.json")))
			case "copy_absent":
				updateHoldCheck(t, os.Rename(f.copyDir, f.copyDir+"-outside"))
			case "copy_witness":
				updateHoldCheck(t, os.Remove(filepath.Join(f.copyDir, checkpointWitnessName)))
			case "prior_barrier":
				prior.barrier.Version++
			case "prior_host":
				prior.initial.host = updateHostLeaseStale
			case "prior_launch":
				prior.initial.launches[0].PID = 24
			case "prior_witness":
				prior.initial.pg.control.state = "in production"
			case "hold":
				source.hostSession = updateColdTestHost(func(context.Context, string) error { return os.ErrPermission })
			case "end_hold":
				underlying := source.hostSession
				calls := 0
				source.hostSession = updateColdTestHost(func(ctx context.Context, path string) error {
					calls++
					if calls == 3 {
						return os.ErrPermission
					}
					return underlying.RevalidateHostSession(ctx, path)
				})
			}
			store, err := f.store.underUpdateColdSource(source)
			updateHoldCheck(t, err)
			got := store.checkUpdateColdBeforeSwitch(t.Context(), f.key, prior, callerDescriptor)
			if strings.HasPrefix(row.name, "preparation_replaced_between_reads") && !preparationReplaced {
				t.Fatal("the preparation was not replaced between the protected reads")
			}
			if got != row.want {
				t.Fatalf("source check = %v, want %v", got, row.want)
			}
		})
	}
}

func TestUpdatePGMeasuredControlSettings(t *testing.T) {
	const sample = "max_connections setting: 83\nmax_worker_processes setting: 7\nmax_wal_senders setting: 5\nmax_prepared_xacts setting: 3\nmax_locks_per_xact setting: 42\n"
	want := updatePGSettings{connections: 83, workers: 7, walSenders: 5, prepared: 3, locks: 42}
	if got, err := parseUpdatePGSettings(sample); err != nil || got != want {
		t.Fatal("could not recover the five measured source values")
	}
	for _, row := range []struct{ name, value string }{
		{"missing", strings.Replace(sample, "max_worker_processes setting: 7\n", "", 1)},
		{"duplicate", sample + "max_connections setting: 73\n"},
		{"negative", strings.Replace(sample, ": 7", ": -7", 1)},
		{"not_numeric", strings.Replace(sample, ": 7", ": missing", 1)},
		{"out_of_range", strings.Replace(sample, ": 7", ": 2147483648", 1)},
		{"zero_connections", strings.Replace(sample, ": 83", ": 0", 1)},
		{"zero_locks", strings.Replace(sample, ": 42", ": 0", 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, err := parseUpdatePGSettings(row.value); got != (updatePGSettings{}) || err != errUpdatePGSetting {
				t.Fatal("unmeasured source setting was accepted")
			}
		})
	}
}

func TestUpdatePGWALSegmentParsing(t *testing.T) {
	const key = "Bytes per WAL segment: "
	for _, row := range []struct {
		name, value string
		want        uint64
	}{
		{"minimum", key + "1048576\n", 1 << 20},
		{"maximum", key + "1073741824\n", 1 << 30},
		{"missing", "Bytes per WAL block: 8192\n", 0},
		{"duplicate", key + "16777216\n" + key + "16777216\n", 0},
		{"noncanonical", key + "016777216\n", 0},
		{"non_numeric", key + "unknown\n", 0},
		{"below_minimum", key + "524288\n", 0},
		{"above_maximum", key + "2147483648\n", 0},
		{"not_power_of_two", key + "3145728\n", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := parseUpdateWALSegmentBytes(row.value); got != row.want {
				t.Fatalf("WAL segment size = %d, want %d", got, row.want)
			}
		})
	}
}

func TestUpdatePGMeasureWitness(t *testing.T) {
	cell, _ := unitCell(t)
	writeUpdateBarrierPG(t, cell)
	source, _ := holdUpdateColdSource(t, cell)
	ctx := t.Context()
	initial, err := source.observeUpdateCold(ctx, nil)
	updateHoldCheck(t, err)
	witness := updateColdWitness{initial: initial}
	if got, err := witness.measureUpdatePGSource(ctx); got != (updatePGInventory{}) || err != errUpdatePGSetting {
		t.Fatal("cold observation without the five measured startup values was accepted for private launch")
	}
	tool := filepath.Join(cell.cfg.Binaries.PostgresDir, "pg_controldata")
	file, err := os.OpenFile(tool, os.O_WRONLY|os.O_APPEND, 0)
	updateHoldCheck(t, err)
	_, err = file.WriteString("printf '%s\\n' 'max_connections setting: 83' 'max_worker_processes setting: 7' 'max_wal_senders setting: 5' 'max_prepared_xacts setting: 3' 'max_locks_per_xact setting: 42' 'Bytes per WAL segment: 33554432'\n")
	updateHoldCheck(t, err)
	updateHoldCheck(t, file.Close())
	want := updatePGInventory{system: initial.pg.control.system, walSegmentBytes: 32 << 20,
		settings: updatePGSettings{connections: 83, workers: 7, walSenders: 5, prepared: 3, locks: 42}}
	if got, err := witness.measureUpdatePGSource(ctx); got != want || err != nil {
		t.Fatal("the exact cold witness did not supply the measured startup settings and WAL segment size")
	}
	updateHoldCheck(t, os.WriteFile(cell.path("pg", "base", "100"), []byte("modified relation"), 0o600))
	if got, err := witness.measureUpdatePGSource(ctx); got != (updatePGInventory{}) || err != errUpdateColdChanged {
		t.Fatal("a different source passed the private startup measurement")
	}
}
