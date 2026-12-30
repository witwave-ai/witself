package main

import (
	"context"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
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
	return activateHostHandoverWithTarget(t, binary, "")
}

func activateHostHandoverWithTarget(t *testing.T, binary, target string) hostHandoverFixture {
	t.Helper()
	f, successors := stageHostWithAlternate(t, binary, target, nil, "v1.2.4")
	entry := filepath.Join(f.root, "witself-service-host")
	prior, err := os.Readlink(entry)
	expected, relErr := filepath.Rel(f.root, f.host)
	if err != nil || relErr != nil || prior != expected {
		t.Fatal("original entry did not name the predecessor")
	}
	old := hostBinding(t, f.root)
	next := successors[0]
	clock := trust.Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
	_, receipt, err := trust.Activate(t.Context(), f.root, next, clock)
	if err != nil {
		t.Fatal("could not activate the next generation")
	}
	if _, err := trust.Republish(t.Context(), f.root, handoverInstallation, func(context.Context) error { return nil }); err != nil {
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
		if hostBinding(t, f.root) != f.old {
			t.Fatal("written binding does not match the predecessor record")
		}
	case "wrong_predecessor_revision":
		record := f.old
		record.ActivationRevision++
		writeHostBinding(t, f.root, record)
	case "older_binding":
		record := f.old
		record.Generation = "stable-1-0000000000000001"
		writeHostBinding(t, f.root, record)
	case "binding_absent":
		path := filepath.Join(f.root, "service", servicebinding.FileName)
		if err := os.Remove(path); err != nil {
			t.Fatal("could not remove the fixture binding")
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("fixture binding is still present")
		}
	case "binding_damaged":
		if err := os.WriteFile(filepath.Join(f.root, "service", servicebinding.FileName), []byte("{"), 0600); err != nil {
			t.Fatal("could not damage the fixture binding")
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

func requireStoppedImage(t *testing.T, f stagedHost, child *stagedProcess, image, argv0 string) localcell.ServiceStatus {
	t.Helper()
	status := waitForStopped(t, f, child)
	checkHandoverImage(t, child, image, argv0)
	checkHandoverLease(t, f.root, child)
	return status
}

func TestHostStartTable(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	binary := buildHost(t)
	for _, line := range []string{"01", "02", "03", "04", "05", "06", "07", "08", "08_bound_fault", "09", "10", "11"} {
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
			f, alternate := stageHost(t, binary, line == "07" || line == "08" || line == "08_bound_fault" || line == "11")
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
			case "07", "08", "08_bound_fault":
				setHostHandoffTransition(t, f, alternate, line != "07", line == "08_bound_fault")
				if line != "07" {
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
		for _, row := range []struct {
			name                                           string
			missingTarget, wrongInstallation, staleBinding bool
		}{
			{"missing_target", true, false, false},
			{"wrong_installation", false, true, false},
			{"stale_binding", false, false, true},
			{"combined", true, true, true},
		} {
			t.Run(row.name, func(t *testing.T) {
				f := activateHostHandover(t, binary)
				if row.missingTarget && os.Remove(f.next.Host) != nil {
					t.Fatal("could not remove the replacement target")
				}
				if row.staleBinding {
					setHandoverBinding(t, f, "predecessor_binding")
				}
				installation := handoverInstallation
				if row.wrongInstallation {
					installation = "lc_abcdefghijklmnox"
				}
				environment := []string{"WITSELF_RUNTIME=local", localcell.ServiceInstallationEnvironment + "=" + installation, markerName + "=1"}
				requireHandoverRefusal(t, f.stagedHost, f.entry, environment, nil, 6, startRefused+"handover_repeated\n")
			})
		}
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
				damageLoadableTarget(t, f.next.Host, name == "size")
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
			makeHandoverTargetNonexecutable(t, f.next.Host)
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

func TestHostHandoverExecutionAttempt(t *testing.T) {
	// The native N7 row supplies its installed S to the same probe as P16.
	target := os.Getenv("WITSELF_TEST_NATIVE_HANDOVER_TARGET")
	f := activateHostHandoverWithTarget(t, copyStopProbe(t), target)
	makeHandoverTargetNonexecutable(t, f.next.Host)
	requireHandoverExecutionAttempt(t, f)
}

func damageLoadableTarget(t *testing.T, path string, grow bool) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		t.Fatal("could not read the target bytes")
	}
	if grow {
		raw = append(raw, 0)
	} else {
		// The final byte must be outside every ELF load segment.
		image, err := elf.Open(path)
		if err != nil {
			t.Fatal("could not inspect the target load segments")
		}
		defer func() { _ = image.Close() }()
		for _, program := range image.Progs {
			if program.Type == elf.PT_LOAD && program.Off+program.Filesz >= uint64(len(raw)) {
				t.Fatal("target has no trailer beyond its load segments")
			}
		}
		raw[len(raw)-1] ^= 1
	}
	if os.WriteFile(path, raw, 0755) != nil {
		t.Fatal("could not change the target bytes")
	}
	// The argument check runs after the kernel loads this file and before the
	// service host checks its installed payload.
	child := startStagedHostWith(t, path, handoverEnvironment(t, "unit"), []string{"invalid"})
	assertHostResult(t, child.wait(t), 3, "", "witself-service-host: invalid arguments\n")
}

func makeHandoverTargetNonexecutable(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || os.Chmod(path, info.Mode().Perm()&^0111) != nil {
		t.Fatal("could not make the checked target nonexecutable")
	}
	t.Cleanup(func() { _ = os.Chmod(path, info.Mode().Perm()) })
}

func requireHandoverExecutionAttempt(t *testing.T, f hostHandoverFixture) {
	t.Helper()
	environment := append(handoverEnvironment(t, "unit"), stopProbePrefix+"attempt",
		"WITSELF_TEST_ROOT="+f.root, "WITSELF_TEST_PREDECESSOR="+f.generation, "WITSELF_TEST_ACTIVATED="+f.next.Host)
	child := startStagedHostWith(t, f.entry, environment, nil, f.root)
	assertHostResult(t, child.wait(t), 0, "selected target and attempted replacement once\n", "")
	requireHostLockFree(t, f.root)
}

func hostHandoverAttemptProbe(executable string) int {
	ctx := context.Background()
	root := os.Getenv("WITSELF_TEST_ROOT")
	guard, err := lockfile.AcquireExisting(ctx, root, ".service-host.lock")
	if err != nil {
		return 91
	}
	defer func() { _ = guard.Close() }()
	start, err := trust.ObserveRunningHost(ctx, root, os.Getenv("WITSELF_TEST_PREDECESSOR"), executable, false)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "predecessor did not select a handover target:", refusalWord(err))
		return 92
	}
	if start.Handover == "" || start.Handover != os.Getenv("WITSELF_TEST_ACTIVATED") {
		return 93
	}
	attempts, attemptedTarget := 0, ""
	err = handOver(ctx, nil, start.Handover, func(target string, _, _ []string) error {
		attempts++
		attemptedTarget = target
		return syscall.EACCES
	})
	if err != trust.ReasonHandoverFailed || attempts != 1 || attemptedTarget != start.Handover {
		_, _ = fmt.Fprintln(os.Stderr, "replacement attempts for selected target:", attempts)
		return 94
	}
	_, _ = fmt.Fprintln(os.Stdout, "selected target and attempted replacement once")
	return 0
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
