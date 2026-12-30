package install

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
)

func TestRemoveAfterPredecessorStart(t *testing.T) {
	t.Run("orphaned", func(t *testing.T) {
		pg := os.Getenv("WITSELF_LOCALCELL_PGBIN")
		if pg == "" {
			skipPredecessorRemoval(t, "no PostgreSQL binaries")
		}
		shortRootParent(t)
		t.Setenv("WITSELF_RUNTIME", "local")
		req, set := fixture(t, pg)
		s, previous := prepareHostHandover(t, req)
		cleanupPredecessorOrphans(t, s)
		old, previousEntry := predecessorRemovalEntry(t, s)
		oldCfg, err := configuration(s.root, old)
		removeMust(t, err)
		cfg := activatePredecessorRemoval(t, s, req, set, previous, previousEntry)
		entry := filepath.Join(s.root, repairEntryName)
		host := startNativeHandover(t, entry, nativeHandoverEnvironment(t, s, "unit"))
		s.waitHealthy(t.Context(), "activated host started through the predecessor entry", 5*time.Minute)
		s.host(host.cmd.Process.Pid, false)
		s.recordChildren(t.Context())
		s.requireActivatedChildren(cfg.Binaries)
		requireNativeHandoverProjection(t, s.root, previousEntry, previous)

		removeMust(t, host.cmd.Process.Kill())
		waitNativeHandover(t, host)
		if host.err == nil || host.cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatal("the activated host was not killed")
		}
		serviceGuards(t, s.root, false, false)
		s.childrenLive(true)
		removeMust(t, os.Chmod(filepath.Join(oldCfg.Binaries.PostgresDir, "pg_ctl"), 0600))
		if trust.RecheckGeneration(s.root, old) == nil {
			t.Fatal("the damaged predecessor's programs still verify")
		}
		requireNativeHandoverProjection(t, s.root, previousEntry, previous)

		// Repairing a surviving child requires a reachable manager. The
		// foreground row has no unit, so only that manager observation is faked.
		manager := &removeManager{}
		saved := removeAdapter
		removeAdapter = func() localcell.ServiceAdapter { return manager }
		t.Cleanup(func() { removeAdapter = saved })
		marker := predecessorStopMarker(s.root)
		managedAbsent(t, marker)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		if _, err := Remove(ctx, RemoveRequest{Root: s.root, InstallationID: s.id}); err != nil {
			t.Fatalf("remove with a live postmaster and damaged predecessor: %v", err)
		}
		s.childrenLive(false)
		managedAbsent(t, s.root)
		requirePredecessorStop(t, marker, cfg.Binaries.PostgresDir)
	})

	t.Run("managed", func(t *testing.T) {
		if os.Getenv("WITSELF_HANDOVER_SYSTEMD") != "1" {
			skipPredecessorRemoval(t, "owner user manager opt-in required")
		}
		shortRootParent(t)
		pg := managedPreflight(t)
		req, set := fixture(t, pg)
		config, err := os.UserConfigDir()
		removeMust(t, err)
		s, _, _ := managedInstallation(t, req, buildServiceBinary(t, "witself"), "", config)
		s.local(0, "register")
		pid, _, _ := s.registered(false)
		s.recordChildren(t.Context())
		s.stopMainCleanly(t.Context(), pid)
		s.childrenLive(false)

		previous := nativeHandoverBinding(t, s.root)
		_, previousEntry := predecessorRemovalEntry(t, s)
		req.Root = s.root
		cfg := activatePredecessorRemoval(t, s, req, set, previous, previousEntry)
		s.manager(t.Context(), "start")
		s.waitHealthy(t.Context(), "registered activated host with the previous projections", 5*time.Minute)
		pid, _, _ = s.registered(true)
		fd, err := unix.PidfdOpen(pid, 0)
		removeMust(t, err)
		t.Cleanup(func() { removeMust(t, unix.Close(fd)) })
		s.recordChildren(t.Context())
		s.requireActivatedChildren(cfg.Binaries)
		requireNativeHandoverProjection(t, s.root, previousEntry, previous)
		if !managedAlive(t, fd) {
			t.Fatal("registered host exited before removal")
		}

		marker := predecessorStopMarker(s.root)
		managedAbsent(t, marker)
		s.remove()
		if managedAlive(t, fd) {
			t.Fatal("registered host survived removal")
		}
		s.childrenLive(false)
		requirePredecessorStop(t, marker, cfg.Binaries.PostgresDir)
	})
}

func skipPredecessorRemoval(t *testing.T, reason string) {
	t.Helper()
	_, _ = fmt.Fprintln(os.Stderr, "NOT RUN "+t.Name()+": "+reason)
	t.Skip(reason)
}

func predecessorRemovalEntry(t *testing.T, s *managedService) (trust.Generation, string) {
	t.Helper()
	old, err := trust.LoadGeneration(s.root, s.activation.Generation)
	removeMust(t, err)
	entry, err := filepath.Rel(s.root, s.activation.Host)
	removeMust(t, err)
	return old, entry
}

func activatePredecessorRemoval(t *testing.T, s *managedService, req Request, set trust.ComponentSet, previous servicebinding.Record, entry string) localcell.Config {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	for i := range set.Platforms[0].Components {
		component := &set.Platforms[0].Components[i]
		if component.Role == "postgresql" {
			instrumentPredecessorStop(ctx, t, req.SetDir, component)
			g := stageNativeHandover(ctx, t, req, set, "", 1)
			return activateHostHandover(ctx, t, s, g, req.Clock, entry, previous)
		}
	}
	t.Fatal("the fixture does not contain PostgreSQL")
	return localcell.Config{}
}

// The signed successor records a successful invocation of its real pg_ctl
// while the data directory still exists. The fixture keeps the marker beside
// the cell so the assertion can read it after the installation is deleted.
func instrumentPredecessorStop(ctx context.Context, t *testing.T, dir string, component *trust.Component) {
	t.Helper()
	const pgCtl = "postgresql/bin/pg_ctl"
	const wrapper = `#!/bin/sh
if [ "$1" != stop ]; then
	exec "${0%/*}/pg_ctl.real" "$@"
fi
"${0%/*}/pg_ctl.real" "$@" &&
test "$2" = -D &&
test -f "$3/PG_VERSION" &&
test ! -e "$3/postmaster.pid" &&
printf '%s\n' "$0" >> "$3/../../pg-ctl-stopped"
`
	orig, err := zip.OpenReader(filepath.Join(dir, component.Archive.Name))
	removeMust(t, err)
	defer func() { removeMust(t, orig.Close()) }()
	path := filepath.Join(dir, "postgresql-removal.zip")
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	removeMust(t, err)
	defer func() { removeMust(t, out.Close()) }()
	archive := zip.NewWriter(out)
	for _, member := range orig.File {
		if member.Name == pgCtl {
			header := &zip.FileHeader{Name: pgCtl, Method: zip.Store}
			header.SetMode(0755)
			dst, err := archive.CreateHeader(header)
			removeMust(t, err)
			_, err = io.WriteString(dst, wrapper)
			removeMust(t, err)
			original := *member
			original.Name = pgCtl + ".real"
			removeMust(t, archive.Copy(&original))
		} else {
			removeMust(t, archive.Copy(member))
		}
	}
	removeMust(t, archive.Close())
	component.Archive, component.Inventory, err = trust.InspectArchive(ctx, path, "zip")
	removeMust(t, err)
	component.Ownership.PrivatePayloadPaths = nil
	for _, entry := range component.Inventory {
		component.Ownership.PrivatePayloadPaths = append(component.Ownership.PrivatePayloadPaths, entry.Path)
	}
}

func predecessorStopMarker(root string) string {
	return filepath.Join(filepath.Dir(root), "pg-ctl-stopped")
}

func requirePredecessorStop(t *testing.T, marker, postgresDir string) {
	t.Helper()
	if raw, err := os.ReadFile(marker); err != nil || string(raw) != filepath.Join(postgresDir, "pg_ctl")+"\n" {
		t.Fatal("expected one successful stop by the activated pg_ctl before deleting PostgreSQL data")
	}
}

func cleanupPredecessorOrphans(t *testing.T, s *managedService) {
	t.Helper()
	t.Cleanup(func() {
		if _, err := os.Lstat(s.root); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if s.cell.RepairService(ctx) != nil {
				t.Error("could not stop the isolated cell during cleanup")
			}
		}
		for _, child := range s.children {
			if alive, err := managedProcessAlive(child.fd, 0); err != nil || alive {
				t.Error("recorded Postgres, server or worker process survived cleanup")
				if err := unix.PidfdSendSignal(child.fd, unix.SIGKILL, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
					t.Error("could not end the recorded fixture process")
				} else if alive, err := managedProcessAlive(child.fd, 5000); err != nil || alive {
					t.Error("could not verify that the recorded fixture process ended")
				}
			}
			if unix.Close(child.fd) != nil {
				t.Error("could not close the child process handle")
			}
		}
	})
}
