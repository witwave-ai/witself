//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestInstallationHarnessAdmission(t *testing.T) {
	_, directory, key := harnessTrustFixture(t)
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("unavailable harness test parent")
	}
	root := filepath.Join(parent, "cell")
	for _, row := range []struct {
		group, action string
		extra         []string
	}{
		{"payload", "stage", nil},
		{"payload", "activate", []string{"--generation", "stable-1-0000000000000001"}},
		{"payload", "inspect", nil},
		{"payload", "retire", []string{"--generation", "stable-1-0000000000000001"}},
		{"channel", "receipt", []string{"--channel", "shell", "--revision", "1", "--installing-identity", strconv.Itoa(os.Geteuid())}},
		{"channel", "inspect", nil},
		{"channel", "preflight", []string{"--write-path", filepath.Join(root, "payload", "next")}},
	} {
		t.Run(row.group+"-"+row.action, func(t *testing.T) {
			args := trustHarnessArgs(row.group, row.action, root, directory, key, row.extra...)
			if output, err := trustHarnessRun(t, harnessTrustClock(), args); err != trust.ReasonStateIO || output != "" {
				t.Fatal("action accepted absent root or changed refusal")
			}
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal("missing-root action created its root")
			}
			if output, err := trustHarnessRun(t, harnessTrustClock(), args); err != trust.ReasonInstallationInvalid || output != "" {
				t.Fatal("action accepted uninitialized directory")
			}
			if os.Remove(root) != nil {
				t.Fatal("action populated an uninitialized directory")
			}
		})
	}
	var output bytes.Buffer
	create := []string{"installation", "create", "--root", root, "--id", "lc_abcdefghijklmnop"}
	for _, row := range []struct {
		name string
		args []string
	}{
		{"missing-root", []string{"installation", "create", "--id", "lc_abcdefghijklmnop"}},
		{"missing-id", create[:4]},
		{"extra-argument", append(create, "extra")},
	} {
		t.Run(row.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := run(t.Context(), row.args, &out); err == nil || err.Error() != "invalid_arguments" || out.Len() != 0 {
				t.Fatal("installation create did not reject invalid arguments before creation")
			}
			if _, err := os.Lstat(root); !os.IsNotExist(err) {
				t.Fatal("invalid creation arguments populated the root")
			}
		})
	}
	if run(t.Context(), create, &output) != nil || output.String() != `{"operation":"installation create","state":"done"}`+"\n" {
		t.Fatal("creation dispatch or result changed")
	}
	output.Reset()
	if err := run(t.Context(), create, &output); err != trust.ReasonInstallationInvalid || output.Len() != 0 {
		t.Fatal("repeated create lost refusal")
	}
	if _, err := trust.ReadInstallationTrust(root); err != nil {
		t.Fatal("creation refusal damaged the installation")
	}
}

func TestInstallationHarnessStaging(t *testing.T) {
	root, directory, key := harnessTrustFixture(t)
	clock := harnessTrustClock()
	args := trustHarnessArgs("payload", "stage", root, directory, key)
	name := filepath.Join(root, "trust", "trust-state.json")
	before, err := os.Stat(name)
	if err != nil {
		t.Fatal("missing initial trust")
	}
	guard, err := lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
	if err != nil {
		t.Fatal("could not hold host lock")
	}
	defer func() { _ = guard.Close() }()
	if _, err := trustHarnessRun(t, clock, args); err != trust.ReasonInstallationBusy {
		t.Fatal("stage ignored active host")
	}
	state, err := trust.ReadInstallationTrust(root)
	if err != nil || state.RootSequence != 0 || len(state.Installed) != 0 {
		t.Fatal("bundle acceptance escaped memory before writer admission")
	}
	if now, err := os.Stat(name); err != nil || !os.SameFile(before, now) {
		t.Fatal("refused stage replaced trust")
	}
	if guard.Close() != nil {
		t.Fatal("could not release host lock")
	}
	if _, err := trustHarnessRun(t, clock, args); err != nil {
		t.Fatal("stage after host close refused")
	}
	state, err = trust.ReadInstallationTrust(root)
	if err != nil || state.RootSequence == 0 || len(state.Installed) != 1 {
		t.Fatal("committed stage lost bundle authority")
	}
}

// Stop at the first cancellation check after the root itself exists.
type interruptedCreation struct {
	context.Context
	root   string
	cancel context.CancelFunc
}

func (c interruptedCreation) Err() error {
	if _, err := os.Lstat(c.root); err == nil {
		c.cancel()
	}
	return c.Context.Err()
}

func TestInstallationHarnessIncomplete(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("missing creation parent")
	}
	root := filepath.Join(parent, "cell")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var output bytes.Buffer
	err = run(interruptedCreation{ctx, root, cancel}, []string{"installation", "create", "--root", root, "--id", "lc_abcdefghijklmnop"}, &output)
	if err != trust.ReasonInstallationIncomplete || output.Len() != 0 {
		t.Fatal("creation interruption lost its refusal")
	}
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		t.Fatal("harness removed the partial installation")
	}
}
