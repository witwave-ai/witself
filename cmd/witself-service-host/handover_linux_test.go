package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const handoverInstallation = "lc_abcdefghijklmnop"

type hostHandoverFixture struct {
	stagedHost
	entry string
	old   servicebinding.Record
	next  trust.ActivationReceipt
}

func activateHostHandover(t *testing.T, binary string) hostHandoverFixture {
	t.Helper()
	f, alternate := stageHost(t, binary, true)
	entry := filepath.Join(f.root, "witself-service-host")
	prior, err := os.Readlink(entry)
	expected, relErr := filepath.Rel(f.root, f.host)
	if err != nil || relErr != nil || prior != expected {
		t.Fatal("original entry did not name the predecessor")
	}
	old := hostBinding(t, f.root)
	next := alternateHostGeneration(alternate)
	clock := trust.Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
	_, receipt, err := trust.Activate(t.Context(), f.root, next, clock)
	if err != nil {
		t.Fatal("could not activate the next generation")
	}
	if _, err := trust.Republish(t.Context(), f.root, handoverInstallation); err != nil {
		t.Fatal("could not republish the activated projections")
	}
	journal, err := trust.InspectHandoff(t.Context(), f.root)
	active, previous := journal.Generations[next], journal.Generations[f.generation]
	if err != nil || active.State != "activated" || previous.State != "superseded" ||
		active.Predecessor == nil || *active.Predecessor != (trust.HandoffPredecessor{Generation: old.Generation, Revision: old.ActivationRevision}) {
		t.Fatal("activation did not record the predecessor pair")
	}
	binding := hostBinding(t, f.root)
	if binding.Generation != next || binding.ActivationRevision != active.Revision {
		t.Fatal("republication did not bind the activated pair")
	}
	pointHandoverEntry(t, f.root, entry, f.host)
	return hostHandoverFixture{f, entry, old, receipt}
}

func alternateHostGeneration(server string) string {
	return filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(server))))
}

func pointHandoverEntry(t *testing.T, root, entry, host string) {
	t.Helper()
	relative, err := filepath.Rel(root, host)
	if err != nil || os.Remove(entry) != nil || os.Symlink(relative, entry) != nil {
		t.Fatal("could not point the entry at the fixture member")
	}
}

func setHandoverBinding(t *testing.T, f hostHandoverFixture, name string) {
	t.Helper()
	switch name {
	case "active_binding":
	case "predecessor_binding":
		writeHostBinding(t, f.root, f.old)
	case "binding_absent":
		if err := os.Remove(filepath.Join(f.root, "service", servicebinding.FileName)); err != nil {
			t.Fatal("could not remove the fixture binding")
		}
	default:
		t.Fatal("unknown binding case")
	}
}

func handoverEnvironment(t *testing.T, kind string) []string {
	t.Helper()
	switch kind {
	case "cli":
		return []string{"WITSELF_RUNTIME=local", localcell.ServiceInstallationEnvironment + "=" + handoverInstallation, "HOME=" + t.TempDir(), "USER=fixture user"}
	case "unit":
		return []string{"WITSELF_RUNTIME=local", localcell.ServiceInstallationEnvironment + "=" + handoverInstallation}
	default:
		t.Fatal("unknown start environment")
		return nil
	}
}

func requireHandoverRefusal(t *testing.T, f stagedHost, path string, environment []string, args []string, code int, stderr string) {
	t.Helper()
	before := fixtureTree(t, f.root)
	child := startStagedHostWith(t, path, environment, args, f.root)
	assertHostResult(t, child.wait(t), code, "", stderr)
	assertFixtureTree(t, f.root, before)
	if code != 7 {
		requireHostLockFree(t, f.root)
	}
}

func checkHandoverImage(t *testing.T, child *stagedProcess, image, argv0 string) {
	t.Helper()
	proc := filepath.Join("/proc", strconv.Itoa(child.command.Process.Pid))
	got, err := os.Readlink(filepath.Join(proc, "exe"))
	line, lineErr := os.ReadFile(filepath.Join(proc, "cmdline"))
	if err != nil || lineErr != nil || got != image || string(line) != argv0+"\x00" {
		t.Fatal("process did not retain its invocation while loading the expected member")
	}
}

func checkHandoverLease(t *testing.T, root string, child *stagedProcess) {
	t.Helper()
	var lease struct {
		PID int `json:"pid"`
	}
	raw, err := os.ReadFile(filepath.Join(root, "service", "lease.json"))
	if err != nil || json.Unmarshal(raw, &lease) != nil || lease.PID != child.command.Process.Pid {
		t.Fatal("lease did not name the original process")
	}
}

func stopHandoverHost(t *testing.T, root string, child *stagedProcess, sig syscall.Signal) {
	t.Helper()
	if err := child.command.Process.Signal(sig); err != nil {
		t.Fatal("could not signal the fixture host")
	}
	requireHostShutdown(t, root, child)
}

func requireStoppedImage(t *testing.T, f stagedHost, child *stagedProcess, image, argv0 string) {
	t.Helper()
	waitForStopped(t, f, child)
	checkHandoverImage(t, child, image, argv0)
	checkHandoverLease(t, f.root, child)
}

func TestHostStartTable(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	binary := buildHost(t)
	for _, line := range []string{"01", "02", "03", "04", "05", "06", "07", "08", "09", "10", "11"} {
		t.Run(line, func(t *testing.T) {
			if line == "04" && os.Geteuid() == 0 {
				t.Skip("NOT RUN: L4 needs an ordinary user to deny image reads")
			}
			environment := hostEnvironment(t, "local")
			if line == "09" || line == "10" {
				f := activateHostHandover(t, binary)
				if line == "09" {
					requireHandoverRefusal(t, f.stagedHost, f.entry, append(environment, markerName+"=1"), nil, 6, startRefused+"handover_repeated\n")
					return
				}
				child := startStagedHostWith(t, f.entry, environment, nil, f.root)
				requireStoppedImage(t, f.stagedHost, child, f.next.Host, f.entry)
				stopHandoverHost(t, f.root, child, syscall.SIGTERM)
				return
			}
			f, alternate := stageHost(t, binary, line == "07" || line == "08" || line == "11")
			host, word := f.host, ""
			var args []string
			switch line {
			case "01":
				environment = append(environment, markerName+"=x")
				args, word = []string{"invalid"}, "handover_marker"
			case "02":
				host, word = binary, "location_invalid"
			case "03":
				guard, err := lockfile.AcquireExisting(t.Context(), f.root, ".service-host.lock")
				if err != nil {
					t.Fatal("could not hold the fixture lifetime lock")
				}
				defer func() { _ = guard.Close() }()
				requireHandoverRefusal(t, f, host, environment, nil, 7, hostBusy)
				return
			case "04":
				before := fixtureTree(t, f.root)
				info, err := os.Stat(host)
				if err != nil || os.Chmod(host, 0111) != nil {
					t.Fatal("could not make the fixture image unreadable")
				}
				t.Cleanup(func() { _ = os.Chmod(host, info.Mode().Perm()) })
				child := startStagedHostWith(t, host, environment, nil, f.root)
				assertHostResult(t, child.wait(t), 6, "", startRefused+"payload_identity_changed\n")
				if os.Chmod(host, info.Mode().Perm()) != nil {
					t.Fatal("could not restore the fixture image mode")
				}
				assertFixtureTree(t, f.root, before)
				requireHostLockFree(t, f.root)
				return
			case "05", "06":
				raw := "{"
				word = "state_invalid"
				if line == "06" {
					raw, word = "{\"version\":2,\"revision\":0,\"generations\":{}}", "handoff_transition_invalid"
				}
				if os.WriteFile(filepath.Join(f.root, "payload", "handoff.json"), []byte(raw), 0600) != nil {
					t.Fatal("could not change the fixture journal")
				}
			case "07", "08":
				editRefusalJournal(t, f, func(journal, active map[string]any) {
					next := journal["generations"].(map[string]any)[alternateHostGeneration(alternate)].(map[string]any)
					next["state"] = "activating"
					next["predecessor"] = map[string]any{"generation": f.generation, "activation_revision": active["activation_revision"]}
					if line == "08" {
						next["state"] = "faulted"
						revision, err := journal["revision"].(json.Number).Int64()
						if err != nil {
							t.Fatal("could not read the fixture journal revision")
						}
						journal["revision"] = revision + 2
					}
				})
				if line == "08" {
					child := startStagedHostWith(t, host, append(environment, markerName+"=1"), nil, f.root)
					requireStoppedImage(t, f, child, host, host)
					stopHandoverHost(t, f.root, child, syscall.SIGTERM)
					return
				}
				word = "handoff_transition_invalid"
			case "11":
				host = filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(alternate))), "service_host", "service_host", "witself-service-host")
				word = "payload_identity_changed"
			}
			requireHandoverRefusal(t, f, host, environment, args, 6, startRefused+word+"\n")
		})
	}
}

func TestHostHandoverVectors(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	binary := buildHost(t)
	t.Run("own", func(t *testing.T) {
		for _, kind := range []string{"cli", "unit"} {
			for _, vector := range []string{"entry", "member"} {
				for _, marker := range []string{"absent", "one"} {
					t.Run(kind+"/"+vector+"/"+marker, func(t *testing.T) {
						f, _ := stageHost(t, binary, false)
						path := f.host
						if vector == "entry" {
							path = filepath.Join(f.root, "witself-service-host")
						}
						environment := handoverEnvironment(t, kind)
						if marker == "one" {
							environment = append(environment, markerName+"=1")
						}
						child := startStagedHostWith(t, path, environment, nil, f.root)
						requireStoppedImage(t, f, child, f.host, path)
						stopHandoverHost(t, f.root, child, syscall.SIGTERM)
					})
				}
			}
		}
	})
	t.Run("repeated", func(t *testing.T) {
		for _, kind := range []string{"cli", "unit"} {
			for _, vector := range []string{"entry", "member"} {
				t.Run(kind+"/"+vector, func(t *testing.T) {
					f := activateHostHandover(t, binary)
					path := f.entry
					if vector == "member" {
						path = f.host
					}
					requireHandoverRefusal(t, f.stagedHost, path, append(handoverEnvironment(t, kind), markerName+"=1"), nil, 6, startRefused+"handover_repeated\n")
				})
			}
		}
		t.Run("missing_target", func(t *testing.T) {
			f := activateHostHandover(t, binary)
			if os.Remove(f.next.Host) != nil {
				t.Fatal("could not remove the replacement target")
			}
			setHandoverBinding(t, f, "predecessor_binding")
			environment := []string{"WITSELF_RUNTIME=local", localcell.ServiceInstallationEnvironment + "=different", markerName + "=1"}
			requireHandoverRefusal(t, f.stagedHost, f.entry, environment, nil, 6, startRefused+"handover_repeated\n")
		})
	})
	t.Run("previous", func(t *testing.T) {
		signals := []struct {
			name  string
			value syscall.Signal
		}{{"term", syscall.SIGTERM}, {"int", syscall.SIGINT}, {"hup", syscall.SIGHUP}}
		for _, kind := range []string{"cli", "unit"} {
			for _, vector := range []string{"entry", "member"} {
				for _, sig := range signals {
					t.Run(kind+"-"+vector[:1]+"-"+sig.name, func(t *testing.T) {
						f := activateHostHandover(t, binary)
						path := f.entry
						if vector == "member" {
							path = f.host
						}
						child := startStagedHostWith(t, path, handoverEnvironment(t, kind), nil, f.root)
						requireStoppedImage(t, f.stagedHost, child, f.next.Host, path)
						stopHandoverHost(t, f.root, child, sig.value)
					})
				}
			}
		}
	})
}

func TestHostHandoverTarget(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	binary := buildHost(t)
	for _, name := range []string{"missing", "symlink", "equal_size", "size", "path", "argument", "renumber_target", "renumber_both"} {
		t.Run(name, func(t *testing.T) {
			f := activateHostHandover(t, binary)
			switch name {
			case "missing", "symlink":
				if os.Remove(f.next.Host) != nil || name == "symlink" && os.Symlink(f.host, f.next.Host) != nil {
					t.Fatal("could not replace the handover file")
				}
			case "equal_size", "size":
				raw, err := os.ReadFile(f.next.Host)
				if err != nil || len(raw) == 0 {
					t.Fatal("could not read the target bytes")
				}
				raw[0] ^= 1
				if name == "size" {
					raw = append(raw, 0)
				}
				if os.WriteFile(f.next.Host, raw, 0755) != nil {
					t.Fatal("could not change the target bytes")
				}
			case "path", "argument", "renumber_target", "renumber_both":
				editRefusalJournal(t, f.stagedHost, func(journal, previous map[string]any) {
					active := journal["generations"].(map[string]any)[f.next.Generation].(map[string]any)
					receipt := active["receipt"].(map[string]any)
					switch name {
					case "path":
						receipt["host"] = f.host
					case "argument":
						receipt["args"] = []string{""}
					default:
						renumber := func(receipt map[string]any) {
							identity := receipt["identity"].(map[string]any)
							for _, field := range []string{"device", "inode"} {
								value, err := strconv.ParseUint(identity[field].(json.Number).String(), 10, 64)
								if err != nil {
									t.Fatal("could not read the recorded image number")
								}
								identity[field] = value + 1
							}
						}
						renumber(receipt)
						if name == "renumber_both" {
							renumber(previous["receipt"].(map[string]any))
						}
					}
				})
			}
			if name == "renumber_target" || name == "renumber_both" {
				child := observeStopped(t, f.stagedHost, f.entry)
				requireStoppedImage(t, f.stagedHost, child, f.next.Host, f.entry)
				stopHandoverHost(t, f.root, child, syscall.SIGTERM)
				return
			}
			requireHandoverRefusal(t, f.stagedHost, f.entry, handoverEnvironment(t, "unit"), nil, 6, startRefused+"handover_failed\n")
		})
	}
}

func TestHostHandoverExecution(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	binary := buildHost(t)
	for _, name := range []string{"stderr", "closed_stderr"} {
		t.Run(name, func(t *testing.T) {
			f := activateHostHandover(t, binary)
			info, err := os.Stat(f.next.Host)
			if err != nil || os.Chmod(f.next.Host, info.Mode().Perm()&^0111) != nil {
				t.Fatal("could not make the checked target nonexecutable")
			}
			t.Cleanup(func() { _ = os.Chmod(f.next.Host, info.Mode().Perm()) })
			if name == "stderr" {
				requireHandoverRefusal(t, f.stagedHost, f.entry, handoverEnvironment(t, "unit"), nil, 6, startRefused+"handover_failed\n")
				return
			}
			before := fixtureTree(t, f.root)
			cmd := exec.Command(f.entry)
			cmd.Dir, cmd.Env = t.TempDir(), handoverEnvironment(t, "unit")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			cmd.WaitDelay = hostHangLimit
			child := &stagedProcess{command: cmd, done: make(chan struct{})}
			cmd.Stdout = &child.stdout
			reader, err := cmd.StderrPipe()
			if err != nil || reader.Close() != nil || cmd.Start() != nil {
				t.Fatal("could not start the host with a closed stderr reader")
			}
			go func() {
				child.err = cmd.Wait()
				close(child.done)
			}()
			t.Cleanup(func() { child.stop(t) })
			assertHostResult(t, child.wait(t), 6, "", "")
			assertFixtureTree(t, f.root, before)
			requireHostLockFree(t, f.root)
		})
	}
}

func requireHandoverBusy(t *testing.T, root string) {
	t.Helper()
	guard, err := lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
	if guard != nil {
		_ = guard.Close()
	}
	if !errors.Is(err, lockfile.ErrBusy) {
		t.Fatal("running replacement did not hold its own lifetime lock")
	}
}
