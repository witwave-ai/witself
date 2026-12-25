//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
		{"payload", "discard", []string{"--generation", "stable-1-0000000000000001", "--claim-generation", "stable-2-0000000000000002", "--claim-revision", "1"}},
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

// A discard needs a pending activation that would replace another generation.
// An action that is not interrupted leaves none, so the test writes that journal
// itself.
func TestPayloadHarnessDiscard(t *testing.T) {
	const earlier = "stable-9-9999999999999999"
	root, directory, key := harnessTrustFixture(t)
	clock := harnessTrustClock()
	if _, err := trustHarnessRun(t, clock, trustHarnessArgs("payload", "stage", root, directory, key)); err != nil {
		t.Logf("trust cause=%s", harnessTrustDiagnostic(err))
		t.Fatal("stage refused")
	}
	path := filepath.Join(root, "payload", "handoff.json")
	type row map[string]any
	read := func() (journal struct {
		Version     int            `json:"version"`
		Revision    int            `json:"revision"`
		Generations map[string]row `json:"generations"`
	}) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil || json.Unmarshal(data, &journal) != nil {
			t.Fatal("cannot read the journal")
		}
		return journal
	}
	journal := read()
	var generation string
	for name := range journal.Generations {
		generation = name
	}
	discard := func(revision string) (string, error) {
		return trustHarnessRun(t, clock, trustHarnessArgs("payload", "discard", root, directory, key, "--generation", generation, "--claim-generation", earlier, "--claim-revision", revision))
	}
	if output, err := discard("2"); err != trust.ReasonNothingToDiscard || output != "" {
		t.Fatal("a staged generation was discarded")
	}

	// Both rows stand on the one installed record that the stage left.
	staged := journal.Generations[generation]
	journal.Generations[earlier] = row{
		"state": "activated", "activation_revision": 2, "update_binding": nil, "staging_anchor": staged["staging_anchor"],
		"predecessor": row{"generation": "", "activation_revision": 0},
		"receipt": trust.ActivationReceipt{
			Version: 1, Generation: earlier, Host: "host", Args: []string{}, ActivatedAt: clock.Now,
		},
	}
	staged["state"] = "activating"
	staged["predecessor"] = row{"generation": earlier, "activation_revision": 2}
	journal.Revision = 3
	data, err := json.Marshal(journal)
	if err != nil || os.WriteFile(path, data, 0600) != nil {
		t.Fatal("cannot write the pending activation")
	}
	// The harness does not ask the pending generation for anything.
	if tree := filepath.Join(root, "payload", generation); os.Chmod(tree, 0700) != nil || os.RemoveAll(tree) != nil {
		t.Fatal("cannot remove the pending generation")
	}

	// Every other action points to the discard and leaves the row pending.
	if output, err := trustHarnessRun(t, clock, trustHarnessArgs("payload", "inspect", root, directory, key)); err != trust.ReasonActivationPendingDiscard || output != "" {
		t.Logf("trust cause=%s", harnessTrustDiagnostic(err))
		t.Fatal("inspection did not point to the discard")
	}
	if output, err := discard("1"); err != trust.ReasonHandoffTransition || output != "" {
		t.Fatal("consent to another activation discarded this one")
	}
	if now, err := os.ReadFile(path); err != nil || !bytes.Equal(now, data) {
		t.Fatal("refused discard changed the journal")
	}
	output, err := discard("2")
	if err != nil || output != `{"operation":"payload discard","state":"done"}`+"\n" {
		t.Logf("trust cause=%s", harnessTrustDiagnostic(err))
		t.Fatal("discard refused or changed its result")
	}
	journal = read()
	if journal.Revision != 4 || journal.Generations[generation]["state"] != "faulted" || journal.Generations[earlier]["state"] != "activated" {
		t.Fatal("discard did not fault the pending row alone")
	}
	if output, err := discard("2"); err != trust.ReasonNothingToDiscard || output != "" {
		t.Fatal("second discard lost its refusal")
	}
}

func TestPayloadHarnessDiscardArguments(t *testing.T) {
	generation := []string{"--generation", "stable-2-0000000000000002"}
	claim := []string{"--claim-generation", "stable-1-0000000000000001", "--claim-revision", "1"}
	for _, row := range []struct {
		name, group, action string
		extra               []string
		want                string
	}{
		{"complete", "payload", "discard", slices.Concat(generation, claim), string(trust.ReasonStateIO)},
		{"no_generation", "payload", "discard", claim, "invalid_arguments"},
		{"no_claim", "payload", "discard", generation, "invalid_arguments"},
		{"no_claim_generation", "payload", "discard", slices.Concat(generation, claim[2:]), "invalid_arguments"},
		{"no_claim_revision", "payload", "discard", slices.Concat(generation, claim[:2]), "invalid_arguments"},
		{"claim_for_retire", "payload", "retire", slices.Concat(generation, claim), "invalid_arguments"},
		{"claim_for_channel", "channel", "inspect", claim, "invalid_arguments"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, directory, key := harnessTrustFixture(t)
			root := filepath.Join(filepath.Dir(directory), "absent")
			output, err := trustHarnessRun(t, harnessTrustClock(), trustHarnessArgs(row.group, row.action, root, directory, key, row.extra...))
			if err == nil || err.Error() != row.want || output != "" {
				t.Fatalf("got trust cause %s, want %s", harnessTrustDiagnostic(err), row.want)
			}
		})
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
