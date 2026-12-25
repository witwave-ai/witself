//go:build linux || darwin

package trust

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

// Only the overlaid test binary intercepts observations. In particular the
// executable open needs fewer descriptors than the preceding inventory walk,
// so a fixed limit cannot exhaust it without stopping the walk first.
var observeActivationCall func(string, error) error

type observationSite struct {
	file, statement, name string
	launch                Reason
}

func TestActivationObservationFailures(t *testing.T) {
	sites := []observationSite{
		{"channel_path.go", "info, err := os.Lstat(ancestor.name)", "owned", ""},
		{"channel_path.go", "_, err := os.Lstat(first)", "suffix", ""},
		{"payload.go", "info, err := os.Lstat(dir)", "generation", ReasonGenerationInvalid},
		{"extract.go", "entryInfo, infoErr := entry.Info()", "entry", ExtractEntryType},
		{"extract.go", "parent, err := root.Lstat(p)", "parent", ExtractEntryType},
		{"extract.go", "before, err := root.Lstat(name)", "before", ExtractEntryType},
		{"extract.go", "file, err := openInventoryPath(root, name)", "inventory-open", ExtractEntryType},
		{"extract.go", "actual, err := file.Stat()", "stat", ExtractEntryType},
		{"extract.go", "after, err := root.Lstat(name)", "after", ExtractEntryType},
		{"handoff.go", "info, err := os.Lstat(current)", "components", ReasonPayloadIdentity},
		{"activation.go", "f, err := openHostExecutable(name)", "host-open", ReasonPayloadIdentity},
		{"activation.go", "info, err := f.Stat()", "host-stat", ReasonPayloadIdentity},
		{"activation.go", "n, err := io.Copy(h, io.LimitReader(f, info.Size()+1))", "host-read", ReasonPayloadIdentity},
		{"activation.go", "after, err := os.Lstat(name)", "host-after", ReasonPayloadIdentity},
	}
	if observeActivationCall == nil {
		if flag.Arg(0) == "overlaid" {
			t.Fatal("the overlay did not reach the child")
		}
		runObservationBinary(t, sites)
		return
	}
	t.Run("host-limits", func(t *testing.T) { sweepActivationLimits(t, true) })
	t.Run("one-shot", func(t *testing.T) {
		op := newPendingPair(t)
		root, name, clock := op.input.root, op.generation.Name, op.input.clock
		pass := observeActivationCall
		defer func() { observeActivationCall = pass }()
		observeActivationCall = func(point string, err error) error {
			if point == "host-read" {
				observeActivationCall = pass
				return syscall.EIO
			}
			return err
		}
		p, r, err := Activate(t.Context(), root, name, clock)
		j, loadErr := loadHandoff(root)
		requireInstallationPublishFixture(t, loadErr)
		if err != ReasonActivationPendingRetry || p.Host != "" || r.Version != 0 || !funnelHandoffAt(j, name, "activating") {
			t.Fatal("one failed read allowed handoff in the same call")
		}
		if _, _, err := Activate(t.Context(), root, name, clock); err != nil {
			t.Fatal("fresh call could not activate after a single failed read")
		}
	})
	for _, point := range []string{"entry", "inventory-open-limit", "stat"} {
		t.Run("link after "+point, func(t *testing.T) { checkObservationLink(t, point) })
	}
	for _, point := range []string{"parent", "inventory-open-limit", "stat", "host-open-limit", "host-stat", "host-read"} {
		t.Run("replaced after "+point, func(t *testing.T) { checkObservationReplaced(t, point) })
	}
	t.Run("stage and retire", checkWriterObservation)
	t.Run("refresh", checkObservationRefresh)
	for _, site := range sites {
		t.Run(site.name, func(t *testing.T) {
			checkObservationFailure(t, site)
		})
	}
}

func checkObservationFailure(t *testing.T, site observationSite) {
	op := newPendingPair(t)
	root, name, clock := op.input.root, op.generation.Name, op.input.clock
	if site.launch == "" {
		requireInstallationPublishFixture(t, WriteChannelReceipt(t.Context(), root, channelTestReceipt(channelTestRoot(t), "shell")))
	}
	var normal syscall.Rlimit
	requireInstallationPublishFixture(t, syscall.Getrlimit(syscall.RLIMIT_NOFILE, &normal))
	hits := 0
	fail := func(point string, err error) error {
		if point == site.name+"-limit" {
			low := normal
			low.Cur = 0
			requireInstallationPublishFixture(t, syscall.Setrlimit(syscall.RLIMIT_NOFILE, &low))
		}
		if point != site.name {
			return err
		}
		hits++
		if strings.HasSuffix(point, "-open") {
			requireInstallationPublishFixture(t, syscall.Setrlimit(syscall.RLIMIT_NOFILE, &normal))
			if !errors.Is(err, syscall.EMFILE) {
				t.Fatal("descriptor limit did not stop the open")
			}
			return err
		}
		// No portable filesystem fixture makes a live descriptor's Stat
		// fail with EIO. Supply the same wrapped error at each observation.
		return &os.PathError{Op: point, Err: syscall.EIO}
	}
	pass := observeActivationCall
	defer func() { observeActivationCall = pass }()
	// The settlement names only the way out, so the check is asked for its own
	// reason first.
	want := ReasonStateIO
	if site.launch == ExtractEntryType {
		want = ExtractFilesystem
	}
	observeActivationCall = fail
	err := withWriterSession(t.Context(), root, func(s *writerSession) error {
		_, _, err := checkActivation(t.Context(), s, name, clock, false)
		return err
	})
	if hits == 0 || err != want {
		t.Fatalf("%s: %d failures, the check gave %s, want %s", site.name, hits, reasonOf(err), want)
	}
	hits = 0
	p, r, err := Activate(t.Context(), root, name, clock)
	observeActivationCall = pass
	j, loadErr := loadHandoff(root)
	requireInstallationPublishFixture(t, loadErr)
	if hits == 0 || err != ReasonActivationPendingRetry || !funnelHandoffAt(j, name, "activating") || !reflect.DeepEqual(p, ServicePayload{}) || !reflect.DeepEqual(r, ActivationReceipt{}) {
		t.Fatalf("%s: %d failures, got %s and %s, want a retry and activating without receipt", site.name, hits, reasonOf(err), j.Generations[name].State)
	}
	t.Logf("%s: %d failures, still pending", site.name, hits)
	p, r, err = Activate(t.Context(), root, name, clock)
	if err != nil || p.Generation != name || r.Generation != name || VerifyPayloadIdentity(p, r) != nil {
		t.Fatal("normal retry failed")
	}
	if site.launch != "" {
		observeActivationCall = fail
		got, err := observeHostStart(t.Context(), root, name, p.Host)
		assertHostStartRefused(t, site.name, got, err, site.launch)
		if site.launch == ReasonPayloadIdentity && VerifyPayloadIdentity(p, r) != ReasonPayloadIdentity {
			t.Fatal("launch identity refusal changed")
		}
	}
}

// A directory exchanged for a link while it is read is damage, not a failure
// that passes, although os.Root names no system error for it. Exchange it at
// each read in turn, so that one of them is the read of a file inside it.
func checkObservationLink(t *testing.T, at string) {
	for read := 1; ; read++ {
		op := newPendingPair(t)
		root, g := op.input.root, op.generation
		parent := filepath.Dir(filepath.Join(root, "payload", g.Name, g.Host))
		pass, hits := observeActivationCall, 0
		observeActivationCall = func(point string, err error) error {
			if point == at {
				hits++
			}
			if point == at && hits == read {
				aside := filepath.Join(root, "aside")
				requireInstallationPublishFixture(t, os.Rename(parent, aside))
				requireInstallationPublishFixture(t, os.Symlink(aside, parent))
			}
			return err
		}
		p, r, err := Activate(t.Context(), root, g.Name, op.input.clock)
		observeActivationCall = pass
		j, loadErr := loadHandoff(root)
		requireInstallationPublishFixture(t, loadErr)
		if hits < read {
			if err != nil || read == 1 {
				t.Fatalf("%d reads, then %s", hits, reasonOf(err))
			}
			return
		}
		if j.Generations[g.Name].State == "activated" && err != nil && p.Host == "" {
			continue // refused at the last look, after the activation was recorded
		}
		if err != ReasonActivationPendingDiscard || p.Host != "" || r.Version != 0 || !funnelHandoffAt(j, g.Name, "activating") {
			t.Fatalf("exchange at read %d gave %s and %s", read, reasonOf(err), j.Generations[g.Name].State)
		}
	}
}

// Another file in place of a checked one is damage even with the same bytes,
// and so is a directory. No call fails when it happens.
func checkObservationReplaced(t *testing.T, at string) {
	op := newPendingPair(t)
	root, g := op.input.root, op.generation
	container := filepath.Join(root, "payload", g.Name)
	pass := observeActivationCall
	defer func() { observeActivationCall = pass }()
	observeActivationCall = func(point string, err error) error {
		if point != at {
			return err
		}
		observeActivationCall = pass
		switch at {
		case "host-open-limit":
			host := filepath.Join(container, g.Host)
			requireInstallationPublishFixture(t, os.Remove(host))
			requireInstallationPublishFixture(t, os.Mkdir(host, 0700))
		case "host-stat":
			requireInstallationPublishFixture(t, os.Truncate(filepath.Join(container, g.Host), 0))
		default:
			requireInstallationPublishFixture(t, filepath.WalkDir(container, func(path string, entry fs.DirEntry, err error) error {
				if err != nil || !entry.Type().IsRegular() || filepath.Dir(path) == container {
					return err
				}
				if at == "parent" {
					return errors.Join(os.Remove(path), os.Mkdir(path, 0700))
				}
				info, err := entry.Info()
				if err != nil {
					return err
				}
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if err := os.WriteFile(path+".new", data, info.Mode().Perm()); err != nil {
					return err
				}
				return os.Rename(path+".new", path)
			}))
		}
		return err
	}
	p, r, err := Activate(t.Context(), root, g.Name, op.input.clock)
	j, loadErr := loadHandoff(root)
	requireInstallationPublishFixture(t, loadErr)
	if err != ReasonActivationPendingDiscard || p.Host != "" || r.Version != 0 || !funnelHandoffAt(j, g.Name, "activating") {
		t.Fatalf("replacement gave %s and %s", reasonOf(err), j.Generations[g.Name].State)
	}
}

// A refresh looks at the executable once more after its activation check. A
// change in between refuses, and the old receipt stays.
func checkObservationRefresh(t *testing.T) {
	op := newWriterOperation(t, "reconcile")
	root, g, clock := op.input.root, op.generation, op.input.clock
	_, _, err := Activate(t.Context(), root, g.Name, clock)
	requireInstallationPublishFixture(t, err)
	before := claimJournal(t, root)
	pass, opens := observeActivationCall, 0
	defer func() { observeActivationCall = pass }()
	observeActivationCall = func(point string, err error) error {
		if point == "host-open-limit" {
			if opens++; opens == 2 {
				requireInstallationPublishFixture(t, os.Truncate(filepath.Join(root, "payload", g.Name, g.Host), 0))
			}
		}
		return err
	}
	if _, _, err := Activate(t.Context(), root, g.Name, clock); opens != 2 || err != ReasonPayloadIdentity {
		t.Fatalf("refresh with %d looks at the executable gave %s", opens, reasonOf(err))
	}
	if !reflect.DeepEqual(claimJournal(t, root), before) {
		t.Fatal("refused refresh changed the journal")
	}
}

// Both writers refuse with one plain reason. A caller that looks for the first
// Reason in the chain must not read a passing failure as a damaged generation.
func checkWriterObservation(t *testing.T) {
	fail := func(point string, err error) error {
		if point == "generation" {
			return &os.PathError{Op: point, Err: syscall.EIO}
		}
		return err
	}
	for _, action := range []string{"stage", "retire"} {
		op := newWriterOperation(t, "retire")
		pass := observeActivationCall
		observeActivationCall = fail
		var err error
		if action == "stage" {
			next := op.generation
			next.Name += "-next"
			err = generationCapacity(op.input.root, next, DefaultPayloadBudget)
		} else {
			err = fixtureRetire(t.Context(), op.input.root, op.generation.Name, noGenerationProcess)
		}
		observeActivationCall = pass
		if err != ReasonStateIO {
			t.Fatalf("%s gave %s", action, reasonOf(err))
		}
	}
}

func runObservationBinary(t *testing.T, sites []observationSite) {
	dir := t.TempDir()
	files := map[string]string{}
	for _, site := range sites {
		body, ok := files[site.file]
		if !ok {
			b, err := os.ReadFile(site.file)
			requireInstallationPublishFixture(t, err)
			body = strings.ReplaceAll(string(b), "\r\n", "\n")
		}
		old := site.statement
		variable := "err"
		if site.name == "entry" {
			variable = "infoErr"
		}
		replace := fmt.Sprintf("%s; %s = observeActivationCall(%q, %s)", old, variable, site.name, variable)
		switch site.name {
		case "suffix":
			old = "if " + old + ";"
			replace = replace + "; if"
		case "components":
			replace = old + `; if invalid == ReasonPayloadIdentity { err = observeActivationCall("components", err) }`
		case "host-open", "inventory-open":
			replace = fmt.Sprintf("_ = observeActivationCall(%q, nil); ", site.name+"-limit") + replace
		}
		if strings.Count(body, old) != 1 {
			t.Fatalf("ambiguous observation %s", site.name)
		}
		files[site.file] = strings.Replace(body, old, replace, 1)
	}
	test, err := os.ReadFile("activation_observation_unix_test.go")
	requireInstallationPublishFixture(t, err)
	files["activation_observation_unix_test.go"] = string(test) + "\nfunc init(){ observeActivationCall = func(_ string, err error) error {return err} }\n"
	paths := map[string]string{}
	for file, body := range files {
		source, err := filepath.Abs(file)
		requireInstallationPublishFixture(t, err)
		path := filepath.Join(dir, file)
		requireInstallationPublishFixture(t, os.WriteFile(path, []byte(body), 0600))
		paths[source] = path
	}
	data, err := json.Marshal(map[string]any{"Replace": paths})
	requireInstallationPublishFixture(t, err)
	overlay := filepath.Join(dir, "overlay.json")
	requireInstallationPublishFixture(t, os.WriteFile(overlay, data, 0600))
	cmd := exec.CommandContext(t.Context(), "go", "test", "-count=1", "-timeout=3m", "-v", "-overlay="+overlay, "-run=^"+t.Name()+"$", ".", "-args", "overlaid")
	for _, name := range []string{"PATH", "PWD", "HOME", "GOCACHE", "GOMODCACHE", "GOPATH", "TMPDIR"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	cmd.Env = append(cmd.Env, "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "WITSELF_HOME="+t.TempDir(), "DSH_HOME="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()+"/"+sites[len(sites)-1].name) {
		t.Fatalf("observation binary failed: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}
