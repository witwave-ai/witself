package install

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
)

func TestRemoveRecordHeld(t *testing.T) {
	for _, name := range []string{"repair", "registered", "earlier_start", "earlier_start_only", "interrupted_install"} {
		t.Run(name, func(t *testing.T) {
			var r RemoveRequest
			var manager *removeManager
			var pid int
			var calls []string
			const previous = "linux:previous:1"
			if name == "interrupted_install" {
				r, manager = removeFixture(t)
				pid = removalBystander(t)
				removeProcess(t, r.Root, "postgres", pid, previous)
				removeProcess(t, r.Root, "postmaster", pid, "")
				removeOpenOperation(t, r.Root, "install")
			} else {
				var d localcell.ServiceDescriptor
				r, manager, d = removeStopFixture(t)
				calls = []string{"inspect"}
				switch name {
				case "repair":
					pid = removeLivePostgres(t, r.Root)
				case "registered":
					manager.registered = true
				case "earlier_start", "earlier_start_only":
					removeBinding(t, r.Root, bindingTestRecord(t, d.Payload.Generation))
					if name == "earlier_start" {
						removeOpenOperation(t, r.Root, "start")
					}
					exited := exitedRemovalPID(t)
					removeProcess(t, r.Root, "postgres", exited, previous)
					removeProcess(t, r.Root, "postmaster", exited, "")
					removeProcess(t, r.Root, "server", exitedRemovalPID(t), previous)
				}
			}
			guard, err := lockfile.AcquireExisting(t.Context(), r.Root, removeMarker)
			removeMust(t, err)
			defer func() { removeMust(t, guard.Close()) }()

			removeKept(t, r, RemoveBusy, RemoveResult{AccountID: "account"})
			if pid != 0 && !removeLives(t, pid) {
				t.Fatal("busy removal ended a live process")
			}
			if !slices.Equal(manager.calls, calls) {
				t.Fatalf("busy removal asked the manager %q, want %q", manager.calls, calls)
			}
			removeMust(t, guard.Close())
			removeGone(t, r, "account")
			if name == "interrupted_install" && !removeLives(t, pid) {
				t.Fatal("retry ended the foreign process")
			}
		})
	}
}

func TestRemoveSecondRemoval(t *testing.T) {
	r, manager, _ := removeStopFixture(t)
	manager.registered = true
	var attempted bool
	manager.onRemove = func(localcell.ServiceDescriptor) {
		attempted = true
		manager.onRemove = nil
		firstCalls := len(manager.calls)
		removeKept(t, r, RemoveBusy, RemoveResult{AccountID: "account"})
		if calls := manager.calls[firstCalls:]; !slices.Equal(calls, []string{"inspect"}) {
			t.Fatalf("second removal asked the manager %q, want only inspect", calls)
		}
	}
	removeGone(t, r, "account")
	if !attempted {
		t.Fatal("first removal never reached unregistration")
	}
}

// A removal that ends early must let the record go itself. The test keeps the
// removal reachable, so that no garbage collection closes its files first.
func TestRemoveHoldReleased(t *testing.T) {
	for _, name := range []string{"cancelled", "adapter_error"} {
		t.Run(name, func(t *testing.T) {
			r, manager, _ := removeStopFixture(t)
			manager.registered = true
			var opened []*trust.Removal
			old := removeOpen
			t.Cleanup(func() { removeOpen = old })
			removeOpen = func(root string) (*trust.Removal, error) {
				removal, err := old(root)
				opened = append(opened, removal)
				return removal, err
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := RemoveCancelled
			manager.onRemove = func(localcell.ServiceDescriptor) {
				if err := removeRecordFree(t, r.Root); !errors.Is(err, lockfile.ErrBusy) {
					t.Errorf("record lock while the manager removes: got %v, want busy", err)
				}
				if name == "cancelled" {
					cancel()
				}
			}
			if name == "adapter_error" {
				want, manager.removeErr = RemoveFailed, errors.New("adapter detail")
			}
			got, err := Remove(ctx, r)
			if err != want || got.AccountID != "account" {
				t.Fatalf("the removal gave %v with %+v, want %v", err, got, want)
			}
			if err := removeRecordFree(t, r.Root); err != nil {
				t.Fatalf("a removal that ended early kept the record lock: %v", err)
			}
			if len(opened) != 1 || opened[0] == nil {
				t.Fatalf("the removal opened %d installations, want 1", len(opened))
			}
			runtime.KeepAlive(opened)
			manager.onRemove, manager.removeErr = nil, nil
			removeGone(t, r, "account")
		})
	}
}

// removeRecordFree tries the record's lock once and lets it go again.
func removeRecordFree(t *testing.T, root string) error {
	t.Helper()
	guard, err := lockfile.AcquireExisting(context.Background(), root, removeMarker)
	removeMust(t, guard.Close())
	return err
}

func removeHoldPipe(t *testing.T, path string) *os.File {
	t.Helper()
	removeMust(t, unix.Mkfifo(path, 0600))
	pipe, err := os.OpenFile(path, os.O_RDWR|unix.O_NONBLOCK, 0)
	removeMust(t, err)
	t.Cleanup(func() { removeMust(t, pipe.Close()) })
	return pipe
}

func TestRemoveHoldsDuringStop(t *testing.T) {
	r, _ := removeFixture(t)
	removeServiceRecord(t, r.Root, "systemd-user")
	cell, err := localcell.New(localcell.Config{Root: r.Root})
	removeMust(t, err)
	d, err := cell.ServiceDescriptor()
	removeMust(t, err)
	parent := filepath.Dir(r.Root)
	ready := removeHoldPipe(t, filepath.Join(parent, "pg-ctl-ready"))
	proceed := removeHoldPipe(t, filepath.Join(parent, "pg-ctl-proceed"))
	script := `#!/bin/sh
read -r pid < "$3/postmaster.pid" &&
printf 'ready\n' > "$3/../../pg-ctl-ready" &&
read -r proceed < "$3/../../pg-ctl-proceed" &&
kill "$pid"
`
	removeDescribe(t, d, removeStageImages(t, r.Root, map[string][]byte{
		"postgresql/bin/pg_ctl": []byte(script),
	}))
	pid := removeLivePostgres(t, r.Root)

	// Inside the 60 seconds that a stop may take. The whole removal gets more.
	removeMust(t, ready.SetReadDeadline(time.Now().Add(45*time.Second)))
	signal := make(chan error, 1)
	go func() {
		line, err := bufio.NewReader(ready).ReadString('\n')
		if err == nil && line != "ready\n" {
			err = fmt.Errorf("unexpected pg_ctl signal %q", line)
		}
		signal <- err
	}()
	defer func() { _ = ready.SetReadDeadline(time.Now()) }()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	done := make(chan struct{})
	var result RemoveResult
	var removeErr error
	go func() {
		defer close(done)
		result, removeErr = Remove(ctx, r)
	}()
	defer func() {
		cancel()
		<-done
	}()

	select {
	case <-done:
		t.Fatalf("removal ended before pg_ctl waited: %v with %+v", removeErr, result)
	case err := <-signal:
		if err != nil {
			t.Fatalf("pg_ctl did not reach its wait: %v", err)
		}
	}
	err = removeRecordFree(t, r.Root)
	if !errors.Is(err, lockfile.ErrBusy) {
		t.Fatalf("record lock during pg_ctl wait: got %v, want busy", err)
	}
	_, err = proceed.WriteString("proceed\n")
	removeMust(t, err)
	<-done
	if removeErr != nil || result.AccountID != "account" {
		t.Fatalf("removal after pg_ctl resumed: %v with %+v", removeErr, result)
	}
	if _, err := os.Lstat(r.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("root survived removal after pg_ctl resumed: %v", err)
	}
	if removeLives(t, pid) {
		t.Fatal("PostgreSQL survived removal after pg_ctl resumed")
	}
}

func TestRemoveReplaced(t *testing.T) {
	const replacementID = "lc_qrstuvwxyzabcdef"
	for _, name := range []string{"same_release", "other_release", "entries", "registered"} {
		t.Run(name, func(t *testing.T) {
			r, manager, d := removeStopFixture(t)
			parent := filepath.Dir(r.Root)
			generation := d.Payload.Generation
			removeOpenOperation(t, r.Root, "start")
			if name == "entries" {
				removeDescribe(t, d, removeEntryPayload(r.Root))
				removeBinding(t, r.Root, bindingTestRecord(t, generation))
			}

			var replacement map[string]removeEntry
			var postgres, server int
			manager.onInspect = func() {
				manager.onInspect = nil
				removeGone(t, r, "account")
				removeMust(t, trust.CreateInstallation(t.Context(), r.Root, replacementID))
				removeManifest(t, r.Root, replacementID)
				removeWrite(t, r.Root, ".owner.lock", nil)
				removeWrite(t, r.Root, "run/operation.lock", nil)
				stop := "#!/bin/sh\nread -r pid < \"$3/postmaster.pid\" && kill \"$pid\"\n"
				if name == "other_release" {
					stop += "# different release\n"
				}
				payload := removeStageImages(t, r.Root, map[string][]byte{"postgresql/bin/pg_ctl": []byte(stop)})
				if name == "other_release" {
					if payload.Generation == generation {
						t.Fatal("other release has A's generation name")
					}
				} else if payload.Generation != generation {
					t.Fatal("equal images gave different generation names")
				}
				b := d
				b.InstallationID = replacementID
				b.Payload = payload
				if name == "entries" {
					b.Payload = removeEntryPayload(r.Root)
					b.Payload.Generation = replacementID + "-1"
				}
				if name == "entries" || name == "other_release" {
					removeBinding(t, r.Root, bindingTestRecord(t, payload.Generation))
				}
				removeJSON(t, r.Root, removeDescriptor, b)
				postgres = removeLivePostgres(t, r.Root)
				server = removeLiveServer(t, r.Root)
				manager.registered = name == "registered"
				replacement = removeSnapshot(t, parent)
			}

			got, err := Remove(t.Context(), r)
			if replacement == nil {
				t.Fatal("inspection never installed B")
			}
			if err != RemoveFailed || got != (RemoveResult{AccountID: "account"}) {
				t.Fatalf("removal of replaced A returned %v with %+v, want failed with account only", err, got)
			}
			if !maps.Equal(replacement, removeSnapshot(t, parent)) {
				t.Fatal("removal of replaced A changed B's tree")
			}
			if !removeLives(t, postgres) {
				t.Fatal("removal of replaced A ended B's PostgreSQL")
			}
			if !removeLives(t, server) {
				t.Fatal("removal of replaced A ended B's server")
			}
			if slices.Contains(manager.calls, "remove") {
				t.Fatal("removal of replaced A asked the manager to remove")
			}
		})
	}
}

// The context cuts at the first Err under HoldRecord. The second case
// waits for Guard.Revalidate, which looks at the context after flock.
type removeHoldContext struct {
	context.Context
	cancel     context.CancelFunc
	afterFlock bool
	looked     bool
}

func (c *removeHoldContext) Err() error {
	if !c.looked {
		var pc [32]uintptr
		frames := runtime.CallersFrames(pc[:runtime.Callers(2, pc[:])])
		validating := false
		for {
			frame, more := frames.Next()
			validating = validating || strings.HasSuffix(frame.Function, "/lockfile.(*Guard).Revalidate")
			if strings.HasSuffix(frame.Function, "/trust.(*Removal).HoldRecord") && (!c.afterFlock || validating) {
				c.looked = true
				c.cancel()
				break
			}
			if !more {
				break
			}
		}
	}
	return c.Context.Err()
}

func TestRemoveHoldCancelled(t *testing.T) {
	for _, name := range []string{"before_flock", "after_flock"} {
		t.Run(name, func(t *testing.T) {
			r, manager, _ := removeStopFixture(t)
			pid := removeLivePostgres(t, r.Root)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cut := &removeHoldContext{Context: ctx, cancel: cancel, afterFlock: name == "after_flock"}
			removeKeptContext(cut, t, r, RemoveCancelled, RemoveResult{AccountID: "account"})
			if !cut.looked {
				t.Fatal("context never reached the selected look inside HoldRecord")
			}
			if !removeLives(t, pid) {
				t.Fatal("cancellation during HoldRecord ended PostgreSQL")
			}
			if !slices.Equal(manager.calls, []string{"inspect"}) {
				t.Fatalf("cancelled removal asked the manager %q, want only inspect", manager.calls)
			}
			guard, err := lockfile.AcquireExisting(t.Context(), r.Root, removeMarker)
			if err != nil {
				t.Fatalf("cancelled removal kept the record lock: %v", err)
			}
			removeMust(t, guard.Close())
			removeGone(t, r, "account")
		})
	}
}
