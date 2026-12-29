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
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/localcell"
)

const identityDiffers = "localcell: installation identity differs\n"

func stagedInstallation(t *testing.T, fixture stagedHost) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fixture.root, "manifest.json"))
	var m localcell.Manifest
	if err != nil || json.Unmarshal(data, &m) != nil || m.InstallationID == "" {
		t.Fatal("could not read the fixture installation")
	}
	return m.InstallationID
}

// A present identity must name this root's installation. Only the command's
// own start path leaves it out, and its preparation compares the manifest.
func TestHostInstallationIdentity(t *testing.T) {
	// The observing control client is a local-runtime client too.
	t.Setenv("WITSELF_RUNTIME", "local")
	binary := buildHost(t)
	for _, row := range []string{"other", "empty", "same"} {
		t.Run(row, func(t *testing.T) {
			// Keep the fixture root within 86 bytes for the control socket
			// even when the gate supplies a long temporary directory.
			short, err := os.MkdirTemp("/tmp", "hi-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.RemoveAll(short); err != nil {
					t.Error(err)
				}
			})
			t.Setenv("TMPDIR", short)
			t.Setenv("GOTMPDIR", "")
			fixture, _ := stageHost(t, binary, false)
			installed := stagedInstallation(t, fixture)
			value := map[string]string{"other": "lc_abcdefghijklmnox", "empty": "", "same": installed}[row]
			if row != "same" && value == installed {
				t.Fatal("fixture identity collides with the row")
			}
			environment := append(hostEnvironment(t, "local"), localcell.ServiceInstallationEnvironment+"="+value)
			if row == "same" {
				child := startStagedHostWith(t, fixture.host, environment, nil, fixture.root)
				waitForStopped(t, fixture, child)
				if child.command.Process.Signal(syscall.SIGTERM) != nil {
					t.Fatal("could not signal the admitted host")
				}
				requireHostShutdown(t, fixture.root, child)
				return
			}
			before := fixtureTree(t, fixture.root)
			child := startStagedHostWith(t, fixture.host, environment, nil, fixture.root)
			assertHostResult(t, child.wait(t), 6, "", identityDiffers)
			assertFixtureTree(t, fixture.root, before)
			requireHostLockFree(t, fixture.root)
		})
	}
}

type unitPather interface {
	SystemdUnitPaths(localcell.ServiceIdentity) (unit, link string)
}

// A unit rendered for one installation, whose program belongs to a root that
// now holds another, must fail under the real user manager and leave the root
// as it was. The row writes one unit file of the current login and removes it.
func TestHostUnitOtherInstallation(t *testing.T) {
	adapter, ok := localcell.NewServiceAdapter().(unitPather)
	if !ok {
		t.Fatal("native adapter does not name systemd unit paths")
	}
	fixture, _ := stageHost(t, buildHost(t), false)
	installed := stagedInstallation(t, fixture)
	other, err := id.New("lc")
	if err != nil || other == installed {
		t.Fatal("could not choose another installation")
	}
	d := localcell.ServiceDescriptor{Version: 1, InstallationID: other, UID: strconv.Itoa(os.Getuid()), Root: fixture.root,
		Scope: "user", Adapter: "systemd-user", Runtime: "local", DesiredState: "running", ResourceProfile: "unconfigured", Revision: 1,
		Payload: localcell.ServicePayload{Generation: other + "-1", Host: filepath.Join(fixture.root, "witself-service-host"), Args: []string{}}}
	ctx, cancel := context.WithTimeout(t.Context(), 4*hostProcessLimit)
	defer cancel()
	plan, err := localcell.NewServiceAdapter().Plan(ctx, d)
	if errors.Is(err, localcell.ErrServiceManagerUnavailable) && ctx.Err() == nil {
		_, _ = fmt.Fprintln(os.Stderr, "NOT RUN TestHostUnitOtherInstallation: no user manager")
		t.Skip("no user manager")
	}
	if err != nil || !plan.Observation.Available || plan.Observation.Registered {
		if advice := localcell.ServiceDirectoryFailure(err).Message(); advice != "" {
			t.Fatal("user manager preflight failed:", advice)
		}
		t.Fatal("user manager preflight failed")
	}
	unit, _ := adapter.SystemdUnitPaths(d)
	label := filepath.Base(unit)
	rendered, err := localcell.RenderSystemdUserUnit(d)
	if err != nil {
		t.Fatal("could not render the unit")
	}
	created := missingDirectories(filepath.Dir(unit))
	systemctl := func(args ...string) error {
		command := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...)
		var output bytes.Buffer
		command.Stdout, command.Stderr = &output, &output
		return command.Run()
	}
	t.Cleanup(func() {
		_ = systemctl("stop", label)
		_ = systemctl("disable", label)
		_ = systemctl("reset-failed", label)
		_ = os.Remove(unit)
		_ = systemctl("daemon-reload")
		for i := len(created) - 1; i >= 0; i-- {
			_ = os.Remove(created[i])
		}
	})
	if os.MkdirAll(filepath.Dir(unit), 0700) != nil {
		t.Fatal("could not create the unit folder")
	}
	file, err := os.OpenFile(unit, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal("unit file already exists")
	}
	if _, err := file.Write(rendered); err != nil || file.Close() != nil {
		t.Fatal("could not write the unit file")
	}
	if systemctl("daemon-reload") != nil {
		t.Fatal("manager did not reload")
	}
	before := fixtureTree(t, fixture.root)
	_ = systemctl("start", label) // A simple unit can report its start before the program refuses.
	var state string
	for {
		out, err := exec.CommandContext(ctx, "systemctl", "--user", "show", label, "--property=ActiveState,Result,ExecMainStatus", "--no-pager").Output()
		state = string(out)
		if err == nil && bytes.Contains(out, []byte("ActiveState=failed\n")) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("unit for another installation did not end")
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !bytes.Contains([]byte(state), []byte("ExecMainStatus=6\n")) || !bytes.Contains([]byte(state), []byte("Result=exit-code\n")) {
		t.Fatal("unit for another installation did not end with the start refusal")
	}
	assertFixtureTree(t, fixture.root, before)
	requireHostLockFree(t, fixture.root)
	for _, step := range [][]string{{"disable", label}, {"reset-failed", label}} {
		if systemctl(step...) != nil {
			t.Fatal("could not clean the unit up")
		}
	}
	if os.Remove(unit) != nil || systemctl("daemon-reload") != nil {
		t.Fatal("could not remove the unit file")
	}
}

// missingDirectories lists the folders MkdirAll would create, outermost first.
func missingDirectories(dir string) []string {
	var missing []string
	for {
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			break
		}
		missing = append([]string{dir}, missing...)
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return missing
}
