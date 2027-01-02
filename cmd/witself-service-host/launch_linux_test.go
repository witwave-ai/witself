package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	startRefused = "witself-service-host: start refused: "
	hostBusy     = "witself-service-host: installation is busy\n"
	hostFailed   = "witself-service-host: service failed\n"
	entryRefused = startRefused + "entry_invalid\n" +
		"witself-service-host: if removal was interrupted, finish it with witself local remove\n" +
		"witself-service-host: otherwise, run witself local repair with the same root while stopped\n"
)

func TestHostFinish(t *testing.T) {
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	private := errors.New("private detail")
	for _, row := range []struct {
		name                string
		admitted, cancelled bool
		err                 error
		code                int
		stderr              string
	}{
		{"clean", true, false, nil, 0, ""},
		{"early", false, false, nil, 0, ""},
		{"cancelled", false, true, lockfile.ErrBusy, 0, ""},
		{"cancelled_entry", false, true, trust.ReasonEntryInvalid, 0, ""},
		{"admitted", true, false, private, 8, "native service host site=unknown\n" + hostFailed},
		{"admitted_entry", true, false, trust.ReasonEntryInvalid, 8, "native service host site=unknown\n" + hostFailed},
		{"shutdown", true, true, lockfile.ErrBusy, 8, "native service host site=unknown\n" + hostFailed},
		{"busy", false, false, errors.Join(trust.ReasonStateIO, lockfile.ErrBusy), 7, hostBusy},
		{"location", false, false, errors.Join(errLocation, trust.ReasonStateIO), 6, startRefused + "location_invalid\n"},
		{"trust", false, false, fmt.Errorf("private: %w", errors.Join(trust.ReasonStateIO, lockfile.ErrAbsent)), 6, startRefused + "state_io\n"},
		{"entry", false, false, fmt.Errorf("private: %w", trust.ReasonEntryInvalid), 6, entryRefused},
		{"update", false, false, localcell.ErrUpdateOpen, 6, updateRefused},
		{"update_reason", false, false, errors.Join(trust.ReasonEntryInvalid, localcell.ErrUpdateOpen), 6, updateRefused},
		{"update_absent", false, false, errors.Join(os.ErrNotExist, localcell.ErrUpdateOpen), 6, updateRefused},
		{"update_cancelled", false, true, localcell.ErrUpdateOpen, 0, ""},
		{"update_admitted", true, false, localcell.ErrUpdateOpen, 8, "native service host site=unknown\n" + hostFailed},
		{"absent", false, false, errors.Join(lockfile.ErrUnsafe, lockfile.ErrAbsent), 6, startRefused + "lock_absent\n"},
		{"unsafe", false, false, errors.Join(lockfile.ErrUnsafe, os.ErrNotExist), 6, startRefused + "lock_invalid\n"},
		{"unprepared", false, false, errors.Join(localcell.ErrServiceOwnershipConflict, os.ErrNotExist), 6, startRefused + "service_unprepared\n"},
		{"mismatch", false, false, fmt.Errorf("private: %w", localcell.ErrServiceOwnershipConflict), 6, startRefused + "service_mismatch\n"},
		{"invalid", false, false, private, 6, startRefused + "service_invalid\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			if row.cancelled {
				ctx = cancelled
			}
			var stderr bytes.Buffer
			code := finish(ctx, &stderr, row.admitted, row.err)
			if code != row.code || stderr.String() != row.stderr {
				t.Fatal("host result did not match exit status and safe diagnostic")
			}
		})
	}
}

func requireHostLockFree(t *testing.T, root string) {
	t.Helper()
	guard, err := lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
	if err != nil || guard.Close() != nil {
		t.Fatal("host lock unavailable after exit")
	}
}

func observeStopped(t *testing.T, fixture stagedHost, path string) *stagedProcess {
	t.Helper()
	child := startStagedHost(t, path, "local", nil, fixture.root)
	waitForStopped(t, fixture, child)
	return child
}

func waitForStopped(t *testing.T, fixture stagedHost, child *stagedProcess) localcell.ServiceStatus {
	t.Helper()
	if len(fixture.root) > 86 {
		t.Fatal("fixture root too long for control socket")
	}
	cell, err := localcell.New(localcell.Config{Root: fixture.root})
	if err != nil {
		t.Fatal("could not construct control client")
	}
	ctx, cancel := context.WithTimeout(t.Context(), hostHangLimit)
	defer cancel()
	for {
		if status, err := cell.Control(ctx, "observe"); err == nil && status.State == "stopped" {
			return status
		}
		select {
		case <-child.done:
			t.Fatal("host exited before reaching stopped state")
		case <-ctx.Done():
			t.Fatal("host did not reach stopped state")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func requireHostShutdown(t *testing.T, root string, child *stagedProcess) {
	t.Helper()
	result := child.wait(t)
	if result.code != 0 || result.stdout != "" {
		t.Fatal("host did not shut down cleanly")
	}
	if _, err := os.Lstat(filepath.Join(root, "service", "control.sock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("control socket survived shutdown")
	}
	requireHostLockFree(t, root)
}

func startHostWithoutReader(t *testing.T, fixture stagedHost) *stagedProcess {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), fixture.host)
	cmd.Dir = t.TempDir()
	cmd.Env = hostEnvironment(t, "local")
	cmd.WaitDelay = hostHangLimit
	child := &stagedProcess{command: cmd, done: make(chan struct{})}
	cmd.Stdout = &child.stdout
	reader, err := cmd.StderrPipe()
	if err != nil || reader.Close() != nil {
		t.Fatal("could not close the host stderr reader")
	}
	if cmd.Start() != nil {
		t.Fatal("could not start the host with a closed stderr reader")
	}
	go func() {
		child.err = cmd.Wait()
		close(child.done)
	}()
	t.Cleanup(func() {
		if !child.waitForExit() {
			t.Fatal("could not reap the service host with a closed stderr reader")
		}
		assertNoStagedProcesses(t, []string{fixture.root})
	})
	return child
}

func TestHostClosedStderr(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	binary := buildHost(t)
	t.Run("shutdown", func(t *testing.T) {
		fixture, _ := stageHost(t, binary, false)
		child := startHostWithoutReader(t, fixture)
		waitForStopped(t, fixture, child)
		if child.command.Process.Signal(syscall.SIGTERM) != nil {
			t.Fatal("could not signal the host with a closed stderr reader")
		}
		requireHostShutdown(t, fixture.root, child)
	})
	t.Run("unprepared", func(t *testing.T) {
		fixture, _ := stageHost(t, binary, false)
		if os.Remove(filepath.Join(fixture.root, "service", "descriptor.json")) != nil {
			t.Fatal("could not remove descriptor")
		}
		child := startHostWithoutReader(t, fixture)
		assertHostResult(t, child.wait(t), 6, "", "")
	})
}

func TestHostSignals(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	fixture, _ := stageHost(t, buildHost(t), false)
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			child := observeStopped(t, fixture, fixture.host)
			data, err := os.ReadFile(filepath.Join(fixture.root, "service", "lease.json"))
			var lease struct {
				PID int `json:"pid"`
			}
			if err != nil || json.Unmarshal(data, &lease) != nil || lease.PID != child.command.Process.Pid {
				t.Fatal("lease did not name the running service host")
			}
			assertHostResult(t, runHost(t, fixture.host, "local"), 7, "", hostBusy)
			if _, err := trust.InspectHandoff(t.Context(), fixture.root); err != trust.ReasonInstallationBusy {
				t.Fatal("handoff inspection did not refuse the running host")
			}
			if child.command.Process.Signal(sig) != nil {
				t.Fatal("could not signal stopped host")
			}
			requireHostShutdown(t, fixture.root, child)
		})
	}
	t.Run("repeated", func(t *testing.T) {
		child := observeStopped(t, fixture, fixture.host)
		ctx, cancel := context.WithTimeout(t.Context(), hostHangLimit)
		defer cancel()
		var owner *lockfile.Guard
		for {
			var err error
			owner, err = lockfile.AcquireExisting(ctx, fixture.root, ".owner.lock")
			if !errors.Is(err, lockfile.ErrBusy) {
				if err != nil {
					t.Fatal("could not hold operation lock during shutdown")
				}
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		defer func() { _ = owner.Close() }()
		for i := 0; i < 11; i++ {
			if child.command.Process.Signal(syscall.SIGTERM) != nil {
				t.Fatal("host exited during repeated signals with shutdown blocked")
			}
			time.Sleep(50 * time.Millisecond)
		}
		guard, err := lockfile.AcquireExisting(ctx, fixture.root, ".service-host.lock")
		if guard != nil {
			_ = guard.Close()
		}
		if !errors.Is(err, lockfile.ErrBusy) {
			t.Fatal("host lock was not busy while shutdown was blocked")
		}
		if child.exited() || owner.Close() != nil {
			t.Fatal("host did not wait for the operation lock")
		}
		requireHostShutdown(t, fixture.root, child)
	})
}

func TestHostSymlink(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	fixture, _ := stageHost(t, buildHost(t), false)
	link := filepath.Join(t.TempDir(), "host")
	if os.Symlink(fixture.host, link) != nil {
		t.Fatal("could not link staged host")
	}
	child := observeStopped(t, fixture, link)
	if child.command.Process.Signal(syscall.SIGTERM) != nil {
		t.Fatal("could not signal host started through link")
	}
	requireHostShutdown(t, fixture.root, child)
}

func TestHostLeaseWriteFailure(t *testing.T) {
	fixture, _ := stageHost(t, buildHost(t), false)
	if os.Mkdir(filepath.Join(fixture.root, "service", "lease.json"), 0700) != nil {
		t.Fatal("could not block the lease write")
	}
	result := runHost(t, fixture.host, "local")
	if result.code != 8 || result.stdout != "" {
		t.Fatal("lease write failure did not report an admitted service failure")
	}
	const tail = "native service host site=lease_write\n" + hostFailed
	if result.stderr != tail && !strings.HasSuffix(result.stderr, "\n"+tail) {
		t.Fatal("lease write failure did not end with the expected diagnostics")
	}
	requireHostLockFree(t, fixture.root)
}

func TestHostMissingSecret(t *testing.T) {
	fixture, _ := stageHost(t, buildHost(t), false)
	if os.Remove(filepath.Join(fixture.root, "service", "control.secret")) != nil {
		t.Fatal("could not remove control secret")
	}
	assertHostResult(t, runHost(t, fixture.host, "local"), 8, "", "native service host site=control_secret\n"+hostFailed)
	requireHostLockFree(t, fixture.root)
}

func TestHostRefusals(t *testing.T) {
	binary := buildHost(t)
	for _, row := range []struct {
		name   string
		code   int
		stderr string
	}{
		{"copy", 6, startRefused + "location_invalid\n"},
		{"staged", 6, startRefused + "payload_identity_changed\n"},
		{"member", 6, startRefused + "entry_digest_mismatch\n"},
		{"absent", 6, startRefused + "lock_absent\n"},
		{"busy", 7, hostBusy},
		{"unprepared", 6, startRefused + "service_unprepared\n"},
		{"installation", 6, startRefused + "service_mismatch\n"},
		{"generation", 6, startRefused + "service_mismatch\n"},
		{"binding-missing", 6, startRefused + "service_mismatch\n"},
		{"binding-revision", 6, startRefused + "service_mismatch\n"},
		{"binding-damaged", 6, startRefused + "service_mismatch\n"},
		{"binding-foreign", 6, startRefused + "service_mismatch\n"},
		{"member-descriptor", 6, startRefused + "service_mismatch\n"},
		{"host", 6, startRefused + "service_mismatch\n"},
		{"argument", 6, startRefused + "service_mismatch\n"},
		{"invalid", 6, startRefused + "service_invalid\n"},
		{"unsafe", 6, startRefused + "lock_invalid\n"},
		{"structure", 6, startRefused + "installation_invalid\n"},
		{"staged-unreadable", 6, startRefused + "payload_identity_changed\n"},
		{"unreadable", 6, startRefused + "state_invalid\n"},
		{"longer", 6, startRefused + "payload_identity_changed\n"},
		{"renumbered", 6, startRefused + "service_unprepared\n"},
		{"pending", 6, startRefused + "handoff_transition_invalid\n"},
		{"faulted", 6, startRefused + "service_unprepared\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			withAlternate := row.name == "staged" || row.name == "staged-unreadable" ||
				row.name == "pending" || row.name == "faulted"
			fixture, alternate := stageHost(t, binary, withAlternate)
			host := fixture.host
			descriptor := filepath.Join(fixture.root, "service", "descriptor.json")
			binding := filepath.Join(fixture.root, "service", servicebinding.FileName)
			alternateDir := filepath.Dir(filepath.Dir(filepath.Dir(alternate)))
			alternateHost := filepath.Join(alternateDir, "service_host", "service_host", "witself-service-host")
			switch row.name {
			case "copy":
				host = filepath.Join(fixture.root, "witself-service-host")
				data, err := os.ReadFile(fixture.host)
				if err != nil || os.Remove(host) != nil || os.WriteFile(host, data, 0700) != nil {
					t.Fatal("could not copy staged host")
				}
			case "staged":
				host = alternateHost
			case "member":
				data, err := os.ReadFile(fixture.server)
				if err != nil || len(data) == 0 {
					t.Fatal("could not read staged server")
				}
				data[0] ^= 1
				if os.WriteFile(fixture.server, data, 0700) != nil {
					t.Fatal("could not change server member")
				}
			case "absent":
				if os.Remove(filepath.Join(fixture.root, ".service-host.lock")) != nil {
					t.Fatal("could not remove host lock")
				}
			case "busy":
				guard, err := lockfile.AcquireExisting(t.Context(), fixture.root, ".service-host.lock")
				if err != nil {
					t.Fatal("could not hold host lock")
				}
				defer func() { _ = guard.Close() }()
			case "unprepared":
				if os.Remove(descriptor) != nil {
					t.Fatal("could not remove descriptor")
				}
			case "invalid":
				if os.WriteFile(descriptor, []byte("{"), 0600) != nil {
					t.Fatal("could not truncate descriptor")
				}
			case "generation", "binding-revision":
				record := hostBinding(t, fixture.root)
				if row.name == "generation" {
					record.Generation = "stable-9-0000000000000009"
				} else {
					record.ActivationRevision++
				}
				writeHostBinding(t, fixture.root, record)
			case "binding-missing":
				if os.Remove(binding) != nil {
					t.Fatal("could not remove the binding")
				}
			case "binding-damaged":
				if os.WriteFile(binding, []byte("{"), 0600) != nil {
					t.Fatal("could not damage the binding")
				}
			case "binding-foreign":
				if os.Remove(binding) != nil || os.Symlink("missing", binding) != nil {
					t.Fatal("could not replace the binding with a link")
				}
			case "unsafe":
				if os.Chmod(filepath.Join(fixture.root, ".service-host.lock"), 0644) != nil {
					t.Fatal("P2 could not make the host lock unsafe")
				}
			case "structure":
				if os.Remove(filepath.Join(fixture.root, "trust", "trust-state.json")) != nil {
					t.Fatal("P3 could not remove the trust state")
				}
			case "staged-unreadable", "unreadable":
				if row.name == "staged-unreadable" {
					host = alternateHost
				}
				for _, record := range []string{"channel/receipt.json", "trust/trust-state.json"} {
					if os.WriteFile(filepath.Join(fixture.root, record), []byte(`{"format_version":99}`), 0600) != nil {
						t.Fatalf("P4 %s could not replace a private record", row.name)
					}
				}
			case "longer":
				image, err := os.OpenFile(host, os.O_WRONLY|os.O_APPEND, 0)
				if err != nil {
					t.Fatal("P5 could not open the host image to append")
				}
				n, writeErr := image.Write([]byte{0})
				if closeErr := image.Close(); n != 1 || writeErr != nil || closeErr != nil {
					t.Fatal("P5 could not append one byte to the host image")
				}
			case "renumbered":
				editRefusalJournal(t, fixture, func(_, active map[string]any) {
					identity := active["receipt"].(map[string]any)["identity"].(map[string]any)
					for _, field := range []string{"device", "inode"} {
						number, err := strconv.ParseUint(identity[field].(json.Number).String(), 10, 64)
						if err != nil {
							t.Fatal("P6 could not read the stored file number")
						}
						identity[field] = number + 1
					}
				})
				if os.Remove(descriptor) != nil {
					t.Fatal("P6 could not remove the descriptor")
				}
			case "pending", "faulted":
				setHostHandoffTransition(t, fixture, alternate, row.name == "faulted", row.name == "faulted")
				if row.name == "faulted" && os.Remove(descriptor) != nil {
					t.Fatal("P9 could not remove the descriptor")
				}
			default:
				changeHostDescriptor(t, fixture, row.name)
			}
			if row.name == "pending" {
				if err := os.WriteFile(filepath.Join(fixture.root, "channel", "receipt.json"), []byte(`{"format_version":99}`), 0600); err != nil {
					t.Fatal("could not damage the channel receipt for early refusal")
				}
			}
			before := fixtureTree(t, fixture.root)
			assertHostResult(t, runHost(t, host, "local"), row.code, "", row.stderr)
			assertFixtureTree(t, fixture.root, before)
			if _, err := os.Lstat(filepath.Join(fixture.root, "service", "lease.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("refused service host published a lease")
			}
			if row.name != "busy" && row.name != "absent" && row.name != "unsafe" {
				requireHostLockFree(t, fixture.root)
			}
		})
	}
}

func editRefusalJournal(t *testing.T, fixture stagedHost, edit func(journal, active map[string]any)) {
	t.Helper()
	path := filepath.Join(fixture.root, "payload", "handoff.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s could not read the fixture journal", t.Name())
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var journal map[string]any
	if decoder.Decode(&journal) != nil {
		t.Fatalf("%s could not decode the fixture journal", t.Name())
	}
	active := journal["generations"].(map[string]any)[fixture.generation].(map[string]any)
	edit(journal, active)
	data, err := json.Marshal(journal)
	if err != nil || os.WriteFile(path, data, 0600) != nil {
		t.Fatalf("%s could not write the fixture journal", t.Name())
	}
}

func changeHostDescriptor(t *testing.T, fixture stagedHost, field string) {
	t.Helper()
	path := filepath.Join(fixture.root, "service", "descriptor.json")
	data, err := os.ReadFile(path)
	var d localcell.ServiceDescriptor
	if err != nil || json.Unmarshal(data, &d) != nil {
		t.Fatal("could not read descriptor")
	}
	switch field {
	case "installation":
		d.InstallationID = "lc_abcdefghijklmnox"
		manifest := filepath.Join(fixture.root, "manifest.json")
		data, err := os.ReadFile(manifest)
		var m localcell.Manifest
		if err != nil || json.Unmarshal(data, &m) != nil {
			t.Fatal("could not read manifest")
		}
		m.InstallationID = d.InstallationID
		data, err = json.Marshal(m)
		if err != nil || os.WriteFile(manifest, data, 0600) != nil {
			t.Fatal("could not change manifest identity")
		}
	case "host":
		d.Payload.Host = fixture.server
	case "member-descriptor":
		d.Payload.Host, d.Payload.Generation = fixture.host, fixture.generation
	case "argument":
		d.Payload.Args = []string{"unexpected"}
	default:
		t.Fatal("unknown descriptor change")
	}
	data, err = json.Marshal(d)
	if err != nil || os.WriteFile(path, data, 0600) != nil {
		t.Fatal("could not change descriptor")
	}
}

func setHostHandoffTransition(t *testing.T, f stagedHost, alternate string, faulted, bound bool) {
	t.Helper()
	editRefusalJournal(t, f, func(journal, active map[string]any) {
		next := journal["generations"].(map[string]any)[alternateHostGeneration(alternate)].(map[string]any)
		next["state"] = "activating"
		next["predecessor"] = map[string]any{
			"generation": f.generation, "activation_revision": active["activation_revision"],
		}
		if faulted {
			next["state"] = "faulted"
			revision, err := strconv.ParseUint(journal["revision"].(json.Number).String(), 10, 64)
			if err != nil {
				t.Fatal("could not read the fixture journal revision")
			}
			journal["revision"] = revision + 2
		}
		if bound {
			next["update_binding"] = strings.Repeat("d", 64)
		}
	})
}

func writeHostBinding(t *testing.T, root string, record servicebinding.Record) {
	t.Helper()
	raw, ok := servicebinding.Encode(record)
	if !ok || os.WriteFile(filepath.Join(root, "service", servicebinding.FileName), raw, 0600) != nil {
		t.Fatal("could not write fixture binding")
	}
}

func TestHostThroughInstallationEntry(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	binary := buildHost(t)
	for _, name := range []string{"entry", "member", "member_without_entry"} {
		t.Run(name, func(t *testing.T) {
			fixture, _ := stageHost(t, binary, false)
			entry := filepath.Join(fixture.root, "witself-service-host")
			program := entry
			if name != "entry" {
				program = fixture.host
			}
			if name == "member_without_entry" {
				if os.Remove(entry) != nil {
					t.Fatal("could not remove the fixture entry")
				}
				requireHandoverRefusal(t, fixture, program, hostEnvironment(t, "local"), nil, 6, entryRefused)
				return
			}
			child := observeStopped(t, fixture, program)
			checkHandoverImage(t, child, fixture.host, program)
			stopHandoverHost(t, fixture.root, child, syscall.SIGTERM)
		})
	}
}

func TestHostStaleInstallationEntry(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	binary := buildHost(t)
	mismatch := startRefused + "service_mismatch\n"
	entries := []struct{ name, state string }{
		{"S", "active"}, {"T", "predecessor"}, {"O", "wrong"}, {"M", "absent"}, {"F", "foreign"},
	}
	for _, binding := range []struct {
		name, state string
		refusals    [5]string
	}{
		{"S", "active_binding", [5]string{"", "", entryRefused, entryRefused, entryRefused}},
		{"T", "predecessor_binding", [5]string{"", "", entryRefused, entryRefused, entryRefused}},
		{"O", "older_binding", [5]string{mismatch, mismatch, entryRefused, entryRefused, entryRefused}},
		{"M", "binding_absent", [5]string{mismatch, mismatch, entryRefused, entryRefused, entryRefused}},
		{"D", "binding_damaged", [5]string{mismatch, mismatch, entryRefused, entryRefused, entryRefused}},
	} {
		for i, entry := range entries {
			t.Run(binding.name+entry.name, func(t *testing.T) {
				f := activateHostHandover(t, binary)
				setHandoverBinding(t, f, binding.state)
				setTestHostEntry(t, f, entry.state)
				if refusal := binding.refusals[i]; refusal != "" {
					for _, host := range []struct{ name, path string }{{"S", f.next.Host}, {"T", f.host}} {
						t.Run(host.name, func(t *testing.T) {
							requireHandoverRefusal(t, f.stagedHost, host.path, hostEnvironment(t, "local"), nil, 6, refusal)
						})
					}
					return
				}
				requireProjectionHost(t, f, f.entry)
			})
		}
	}
	t.Run("wrong_predecessor_revision", func(t *testing.T) {
		f := activateHostHandover(t, binary)
		setHandoverBinding(t, f, "wrong_predecessor_revision")
		requireHandoverRefusal(t, f.stagedHost, f.entry, hostEnvironment(t, "local"), nil, 6, mismatch)
	})
	t.Run("dangling_TT", func(t *testing.T) {
		f := activateHostHandover(t, binary)
		setHandoverBinding(t, f, "predecessor_binding")
		if os.Remove(f.host) != nil {
			t.Fatal("could not make the predecessor entry dangling")
		}
		requireProjectionHost(t, f, f.next.Host)
	})
	t.Run("two_switches", func(t *testing.T) {
		clock := trust.Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
		var active trust.ActivationReceipt
		var before [2]string
		f, _ := stageHostWithAlternate(t, binary, "", func(root, name string) {
			if active.Generation == "" {
				before = readHostProjections(t, root)
			}
			_, next, err := trust.Activate(t.Context(), root, name, clock)
			if err != nil {
				t.Fatalf("could not commit a fixture successor: %v", err)
			}
			active = next
		}, "v1.2.4", "v1.2.5")
		entry := filepath.Join(f.root, "witself-service-host")
		if readHostProjections(t, f.root) != before {
			t.Fatal("activation moved a projection in the two-switch fixture")
		}
		environment := hostEnvironment(t, "local")
		requireHandoverRefusal(t, f, entry, environment, nil, 6, startRefused+"payload_identity_changed\n")
		requireHandoverRefusal(t, f, active.Host, environment, nil, 6, entryRefused)
		pointHandoverEntry(t, f.root, entry, active.Host)
		requireHandoverRefusal(t, f, entry, environment, nil, 6, mismatch)
		if _, err := trust.Republish(t.Context(), f.root, handoverInstallation, func(context.Context) error { return nil }); err != nil {
			t.Fatal("could not republish the two-switch fixture while stopped")
		}
		requireProjectionHost(t, hostHandoverFixture{stagedHost: f, entry: entry, next: active}, entry)
	})
}

func setTestHostEntry(t *testing.T, f hostHandoverFixture, state string) {
	t.Helper()
	switch state {
	case "active":
		pointHandoverEntry(t, f.root, f.entry, f.next.Host)
	case "predecessor":
	case "wrong":
		pointHandoverEntry(t, f.root, f.entry, f.host+"-other")
	case "absent":
		if os.Remove(f.entry) != nil {
			t.Fatal("could not remove the fixture entry")
		}
	case "foreign":
		if os.Remove(f.entry) != nil || os.WriteFile(f.entry, nil, 0700) != nil {
			t.Fatal("could not replace the fixture entry with a regular file")
		}
	default:
		t.Fatal("unknown fixture entry state")
	}
}

func requireProjectionHost(t *testing.T, f hostHandoverFixture, program string) {
	t.Helper()
	before := readHostProjections(t, f.root)
	child := startStagedHost(t, program, "local", nil, f.root)
	status := requireStoppedImage(t, f.stagedHost, child, f.next.Host, program)
	if status.Generation != f.next.Generation {
		t.Fatal("supervisor reported a generation other than the activated generation")
	}
	requireHandoverBusy(t, f.root)
	if readHostProjections(t, f.root) != before {
		t.Fatal("the running host changed the entry or binding")
	}
	stopHandoverHost(t, f.root, child, syscall.SIGTERM)
	if readHostProjections(t, f.root) != before {
		t.Fatal("host shutdown changed the entry or binding")
	}
}

func readHostProjections(t *testing.T, root string) [2]string {
	t.Helper()
	entry, err := os.Readlink(filepath.Join(root, "witself-service-host"))
	binding, bindingErr := os.ReadFile(filepath.Join(root, "service", servicebinding.FileName))
	if err != nil || bindingErr != nil {
		t.Fatal("could not snapshot the fixture entry and binding")
	}
	return [2]string{entry, string(binding)}
}
