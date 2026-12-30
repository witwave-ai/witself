package localcell

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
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
	observed, err := c.observeUpdateStopped(t.Context(), updateStoppedInstallation, inspect)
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
	return updateColdSource{cell: c, hold: hold, installationID: updateStoppedInstallation, revalidateHost: func(ctx context.Context, root string) error {
		if root != c.cfg.Root {
			return os.ErrInvalid
		}
		return host.Revalidate(ctx)
	}}, host
}

func TestUpdateColdRequiresHolds(t *testing.T) {
	for _, row := range []struct {
		name string
		cut  func(*testing.T, *updateColdSource, *lockfile.Guard)
	}{
		{"unheld_pair", func(t *testing.T, s *updateColdSource, _ *lockfile.Guard) {
			updateHoldCheck(t, s.hold.Close())
		}},
		{"other_root", func(t *testing.T, s *updateColdSource, _ *lockfile.Guard) {
			other, _ := unitCell(t)
			proof, _ := holdUpdateColdSource(t, other)
			s.cell, s.revalidateHost = other, proof.revalidateHost
		}},
		{"missing_host_proof", func(_ *testing.T, s *updateColdSource, _ *lockfile.Guard) {
			s.revalidateHost = nil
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
		})
	}
}

func TestUpdateColdSourceContinuity(t *testing.T) {
	for _, row := range []string{"flush_cut", "changed_after_flush", "changed_after_copy", "changed_before_activation", "wrong_fence", "unchanged"} {
		t.Run(row, func(t *testing.T) {
			cell := updateColdNativeFixture(t)
			source, _ := holdUpdateColdSource(t, cell)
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
			if !observation.lateLaunchProofMissing {
				t.Fatal("stopped observation claims the late-launch proof")
			}
			witness, err := observation.syncUpdateCold(t.Context())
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
			}
			updateHoldCheck(t, err)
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
