package localcell

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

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
		{name: "active", edit: func(*serviceLeaseIdentity) {}, inspect: func(int) (string, bool, error) { return start, true, nil }, want: errUpdateHostUnproven},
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
	if err := before.recheckUpdateCold(t.Context(), nil); err != errUpdateColdChanged {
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

func TestUpdateColdSourceContinuity(t *testing.T) {
	for _, row := range []string{"flush_cut", "changed_after_flush", "changed_after_copy", "changed_before_activation", "wrong_fence", "unknown_barrier", "launch_after_census", "unchanged"} {
		t.Run(row, func(t *testing.T) {
			cell := updateColdNativeFixture(t)
			updateHoldCheck(t, os.WriteFile(cell.path("run", "postgres.password"), []byte("fixture-password"), 0o600))
			source, _ := holdUpdateColdSource(t, cell)
			m, err := readManifest(t.Context(), cell.cfg.Root)
			updateHoldCheck(t, err)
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
	_, err = file.WriteString("printf '%s\\n' 'max_connections setting: 83' 'max_worker_processes setting: 7' 'max_wal_senders setting: 5' 'max_prepared_xacts setting: 3' 'max_locks_per_xact setting: 42'\n")
	updateHoldCheck(t, err)
	updateHoldCheck(t, file.Close())
	want := updatePGInventory{system: initial.pg.control.system, settings: updatePGSettings{connections: 83, workers: 7, walSenders: 5, prepared: 3, locks: 42}}
	if got, err := witness.measureUpdatePGSource(ctx); got != want || err != nil {
		t.Fatal("the exact cold witness did not supply its five measured startup values")
	}
	updateHoldCheck(t, os.WriteFile(cell.path("pg", "base", "100"), []byte("modified relation"), 0o600))
	if got, err := witness.measureUpdatePGSource(ctx); got != (updatePGInventory{}) || err != errUpdateColdChanged {
		t.Fatal("a different source passed the private startup measurement")
	}
}
