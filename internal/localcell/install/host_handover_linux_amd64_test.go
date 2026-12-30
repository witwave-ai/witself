package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
)

func TestHostHandoverNative(t *testing.T) {
	pg := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if pg == "" {
		t.Skip("NOT RUN: no PostgreSQL binaries")
	}
	t.Setenv("WITSELF_RUNTIME", "local")
	shortRootParent(t)
	t.Setenv("WITSELF_HANDOVER_TREE", "")
	req, set := fixture(t, pg)
	runHostHandover(t, req, set)
}

func runHostHandover(t *testing.T, req Request, set trust.ComponentSet) {
	tree := os.Getenv("WITSELF_HANDOVER_TREE")
	s, predecessorBinding := prepareHostHandover(t, req)
	entry := filepath.Join(s.root, repairEntryName)
	previous := s.activation
	stale, err := filepath.Rel(s.root, previous.Host)
	removeMust(t, err)
	if tree == "" {
		t.Run("first_activation", func(t *testing.T) { runHealthyHandover(t, s, stale, "unit", false, predecessorBinding) })
	}
	restoreHandoverDocuments(t, req.SetDir)
	stage, cancelStage := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancelStage()
	g := stageNativeHandover(stage, t, req, set, tree, 1)
	// Exercise the unrelated image while it is staged, within the two-generation
	// budget of the packed release fixture.
	t.Run("other", func(t *testing.T) {
		host := filepath.Join(s.root, "payload", g.Name, filepath.FromSlash(g.Host))
		requireNativeHandoverRefusal(t, s.root, host, nativeHandoverEnvironment(t, s, "unit"), "payload_identity_changed")
	})
	activateHostHandover(stage, t, s, g, req.Clock, stale, predecessorBinding)
	if tree != "" {
		requirePackedHost(t, tree, previous, s.activation)
	}
	active, err := filepath.Rel(s.root, s.activation.Host)
	removeMust(t, err)
	t.Run("previous_binding_and_entry", func(t *testing.T) {
		runHealthyHandover(t, s, stale, "unit", false, predecessorBinding)
	})
	setNativeHandoverEntry(t, entry, active)
	t.Run("previous_binding", func(t *testing.T) {
		runHealthyHandover(t, s, active, "unit", false, predecessorBinding)
	})
	_, err = trust.Republish(t.Context(), s.root, s.id, func(context.Context) error { return nil })
	removeMust(t, err)
	currentBinding := requireActivatedHandoverBinding(t, s.root)
	t.Run("own", func(t *testing.T) { runHealthyHandover(t, s, active, "unit", false, currentBinding) })
	setNativeHandoverEntry(t, entry, stale)
	t.Cleanup(func() { setNativeHandoverEntry(t, entry, active) })
	t.Run("previous", func(t *testing.T) {
		for _, kind := range []string{"cli", "unit"} {
			t.Run(kind, func(t *testing.T) { runHealthyHandover(t, s, stale, kind, false, currentBinding) })
		}
	})
	t.Run("marked", func(t *testing.T) {
		setNativeHandoverEntry(t, entry, active)
		t.Cleanup(func() { setNativeHandoverEntry(t, entry, stale) })
		runHealthyHandover(t, s, active, "unit", true, currentBinding)
	})
	t.Run("repeated", func(t *testing.T) {
		requireNativeHandoverEntry(t, entry, stale)
		environment := append(nativeHandoverEnvironment(t, s, "unit"), "WITSELF_HOST_HANDOVER=1")
		requireNativeHandoverRefusal(t, s.root, entry, environment, "handover_repeated")
	})
	t.Run("bad_marker", func(t *testing.T) {
		setNativeHandoverEntry(t, entry, active)
		t.Cleanup(func() { setNativeHandoverEntry(t, entry, stale) })
		for _, row := range []struct{ name, value string }{{"empty", ""}, {"other", "invalid"}} {
			t.Run(row.name, func(t *testing.T) {
				environment := append(nativeHandoverEnvironment(t, s, "unit"), "WITSELF_HOST_HANDOVER="+row.value)
				requireNativeHandoverRefusal(t, s.root, entry, environment, "handover_marker")
			})
		}
	})
	if tree == "" {
		t.Run("other_after_activation", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			defer cancel()
			g := stageNativeHandover(ctx, t, req, set, tree, 2)
			host := filepath.Join(s.root, "payload", g.Name, filepath.FromSlash(g.Host))
			requireNativeHandoverRefusal(t, s.root, host, nativeHandoverEnvironment(t, s, "unit"), "payload_identity_changed")
		})
	}
	t.Run("exec_failure", func(t *testing.T) {
		requireNativeHandoverEntry(t, entry, stale)
		info, err := os.Stat(s.activation.Host)
		removeMust(t, err)
		mode := info.Mode().Perm()
		removeMust(t, os.Chmod(s.activation.Host, mode&^0111))
		t.Cleanup(func() { removeMust(t, os.Chmod(s.activation.Host, mode)) })
		if tree == "" {
			requireNativeHandoverAttempt(t, s.activation.Host)
		}
		requireNativeHandoverRefusal(t, s.root, entry, nativeHandoverEnvironment(t, s, "unit"), "handover_failed")
	})
}

func requireNativeHandoverAttempt(t *testing.T, target string) {
	t.Helper()
	// The companion stages a copy of the native S bytes with a test-only T.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	const row = "TestHostHandoverExecutionAttempt"
	cmd := exec.CommandContext(ctx, "go", "test", "-v", "-count=1", "-timeout=90s", "-run", "^"+row+"$", "./cmd/witself-service-host")
	cmd.Dir = "../../.."
	cmd.Env = append(os.Environ(), "WITSELF_TEST_NATIVE_HANDOVER_TARGET="+target)
	out, err := cmd.Output()
	if err != nil || !bytes.Contains(out, []byte("\n--- PASS: "+row+" (")) {
		t.Fatal("native target did not pass the selection and replacement-attempt probe")
	}
}

func prepareHostHandover(t *testing.T, req Request) (*managedService, servicebinding.Record) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	got, err := Install(ctx, req)
	removeMust(t, err)
	entry := filepath.Join(req.Root, repairEntryName)
	priorLink, err := os.Readlink(entry)
	removeMust(t, err)
	if !filepath.IsLocal(priorLink) {
		t.Fatal("installation did not create a relative entry")
	}
	priorPair := serviceActiveRecord(t, req.Root)
	g, err := trust.LoadGeneration(req.Root, priorPair.Generation)
	removeMust(t, err)
	oldHost := filepath.Join(req.Root, "payload", g.Name, filepath.FromSlash(g.Host))
	relative, err := filepath.Rel(req.Root, oldHost)
	removeMust(t, err)
	if priorLink != relative {
		t.Fatal("installation entry did not name the initially activated member")
	}
	removeMust(t, serviceDefaults().prepare(ctx, req.Root, got.InstallationID))
	requireNativeHandoverProjection(t, req.Root, priorLink, priorPair)
	cfg, err := configuration(req.Root, g)
	removeMust(t, err)
	cell, err := localcell.New(cfg)
	removeMust(t, err)
	removeMust(t, cell.SetServiceDesiredState(ctx, "running"))
	unit, err := localcell.RenderSystemdUserUnit(serviceDescriptor(t, req.Root))
	removeMust(t, err)
	execLine := "ExecStart=" + strconv.Quote(strings.ReplaceAll(entry, "%", "%%"))
	if !strings.Contains(string(unit), "\n"+execLine+"\n") || strings.Count(string(unit), "\nExecStart=") != 1 {
		t.Fatal("rendered unit did not execute the entry as its only argument")
	}
	for path, field := range map[string]string{"payload/handoff.json": "version", removeMarker: "format"} {
		var record map[string]json.RawMessage
		removeMust(t, json.Unmarshal(fixtureBytes(t, filepath.Join(req.Root, path)), &record))
		if string(record[field]) != "2" {
			t.Fatal("fixture did not use the version-two records")
		}
	}
	initial, err := trust.InspectHandoff(ctx, req.Root)
	removeMust(t, err)
	row := initial.Generations[priorPair.Generation]
	if row.State != "activated" || row.Revision != priorPair.ActivationRevision || row.Receipt == nil || row.Receipt.Host != oldHost {
		t.Fatal("initial activation does not match the original pair and entry")
	}
	return &managedService{t: t, root: req.Root, id: got.InstallationID, cell: cell, activation: *row.Receipt}, priorPair
}

func activateHostHandover(ctx context.Context, t *testing.T, s *managedService, g trust.Generation, clock trust.Clock, priorLink string, priorPair servicebinding.Record) localcell.Config {
	t.Helper()
	_, active, err := trust.Activate(ctx, s.root, g.Name, clock)
	removeMust(t, err)
	requireNativeHandoverProjection(t, s.root, priorLink, priorPair)
	journal, err := trust.InspectHandoff(ctx, s.root)
	removeMust(t, err)
	next, old := journal.Generations[g.Name], journal.Generations[priorPair.Generation]
	if next.State != "activated" || old.State != "superseded" || next.Receipt == nil || old.Receipt == nil ||
		next.Predecessor == nil || *next.Predecessor != (trust.HandoffPredecessor{Generation: priorPair.Generation, Revision: priorPair.ActivationRevision}) ||
		old.Revision != priorPair.ActivationRevision || old.Receipt.Host != s.activation.Host || next.Receipt.Host != active.Host {
		t.Fatal("settled journal did not preserve both receipts and the predecessor pair")
	}
	cfg, err := configuration(s.root, g)
	removeMust(t, err)
	s.cell, err = localcell.New(cfg)
	removeMust(t, err)
	serviceGuards(t, s.root, false, false)
	s.activation = *next.Receipt
	return cfg
}

func requirePackedHost(t *testing.T, tree string, previous, active trust.ActivationReceipt) {
	t.Helper()
	f, err := os.Open(filepath.Join(tree, "service_host", "witself-service-host"))
	removeMust(t, err)
	h := sha256.New()
	n, err := io.Copy(h, f)
	removeMust(t, errors.Join(err, f.Close()))
	digest := hex.EncodeToString(h.Sum(nil))
	if previous.Host == active.Host || n == 0 ||
		active.Identity.Digest != digest || active.Identity.Size != n ||
		previous.Identity.Digest != digest || previous.Identity.Size != n {
		t.Fatal("packed host differs from activation receipt")
	}
}

func stageNativeHandover(ctx context.Context, t *testing.T, req Request, set trust.ComponentSet, tree string, increments int) trust.Generation {
	t.Helper()
	for range increments {
		if set.ReleaseSequence == ^uint64(0) {
			t.Fatal("release sequence cannot be incremented")
		}
		set.ReleaseSequence++
	}
	if tree == "" {
		set.ReleaseTag = fmt.Sprintf("v1.2.%d", 3+increments)
	} else {
		const base = 1_000_000
		sequence := set.ReleaseSequence
		set.ReleaseTag = fmt.Sprintf("v%d.%d.%d", sequence/(base*base), sequence/base%base, sequence%base)
	}
	writeSet(t, req.SetDir, set)
	req.ReleaseTag = set.ReleaseTag
	return stageHandoverSet(ctx, t, req)
}

func stageHandoverSet(ctx context.Context, t *testing.T, req Request) trust.Generation {
	t.Helper()
	bundle, err := trust.ReadSetDirectory(req.SetDir, req.Root, req.Roots, req.Clock, req.ReleaseTag, "linux", "amd64", true)
	removeMust(t, err)
	g, err := trust.StageGeneration(ctx, bundle.Verifier, bundle.State, bundle.Set, bundle.Platform.Components, bundle.Archives, req.Root)
	removeMust(t, err)
	return g
}

func restoreHandoverDocuments(t *testing.T, dir string) {
	t.Helper()
	for _, leaf := range []string{"component-set.json", "component-set.json.sig.json"} {
		path := filepath.Join(dir, leaf)
		raw := fixtureBytes(t, path)
		info, err := os.Stat(path)
		removeMust(t, err)
		t.Cleanup(func() {
			fixtureWrite(t, path, raw)
			removeMust(t, os.Chmod(path, info.Mode().Perm()))
		})
	}
}

func nativeHandoverBinding(t *testing.T, root string) servicebinding.Record {
	t.Helper()
	binding, kind, err := readServiceBinding(root)
	if err != nil || kind != bindingRecord {
		t.Fatal("could not read the fixture binding")
	}
	return binding
}

func requireActivatedHandoverBinding(t *testing.T, root string) servicebinding.Record {
	t.Helper()
	binding, active := nativeHandoverBinding(t, root), serviceActiveRecord(t, root)
	if binding.Generation != active.Generation || binding.ActivationRevision != active.ActivationRevision {
		t.Fatal("republication did not move the binding to the activated pair")
	}
	return binding
}

func requireNativeHandoverEntry(t *testing.T, entry, relative string) {
	t.Helper()
	got, err := os.Readlink(entry)
	if err != nil || got != relative || !filepath.IsLocal(got) {
		t.Fatal("fixture entry differs from its expected relative target")
	}
}

func requireNativeHandoverProjection(t *testing.T, root, relative string, binding servicebinding.Record) {
	t.Helper()
	requireNativeHandoverEntry(t, filepath.Join(root, repairEntryName), relative)
	if nativeHandoverBinding(t, root) != binding {
		t.Fatal("fixture binding moved during the host start")
	}
}

func setNativeHandoverEntry(t *testing.T, entry, relative string) {
	t.Helper()
	removeMust(t, os.Remove(entry))
	removeMust(t, os.Symlink(relative, entry))
	requireNativeHandoverEntry(t, entry, relative)
}

func nativeHandoverEnvironment(t *testing.T, s *managedService, kind string) []string {
	t.Helper()
	environment := []string{"WITSELF_RUNTIME=local", localcell.ServiceInstallationEnvironment + "=" + s.id,
		"WITSELF_HOME=" + t.TempDir(), "DSH_HOME=" + t.TempDir()}
	if kind == "cli" {
		environment = append(environment, "HOME="+t.TempDir(), "USER=fixture")
	}
	return environment
}

type directHandoverProcess struct {
	cmd            *exec.Cmd
	done           chan struct{}
	err            error
	stdout, stderr bytes.Buffer
}

func startNativeHandover(t *testing.T, path string, environment []string) *directHandoverProcess {
	t.Helper()
	p := &directHandoverProcess{cmd: exec.Command(path), done: make(chan struct{})}
	p.cmd.Env, p.cmd.Dir = environment, t.TempDir()
	p.cmd.Stdout, p.cmd.Stderr = &p.stdout, &p.stderr
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p.cmd.WaitDelay = time.Minute
	removeMust(t, p.cmd.Start())
	go func() {
		p.err = p.cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		select {
		case <-p.done:
			return
		default:
		}
		t.Error("direct host needed forced cleanup")
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGTERM)
		select {
		case <-p.done:
		case <-time.After(time.Minute):
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
			select {
			case <-p.done:
			case <-time.After(time.Minute):
				t.Error("could not reap the isolated direct host")
			}
		}
	})
	return p
}

func waitNativeHandover(t *testing.T, p *directHandoverProcess) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(time.Minute):
		t.Fatal("direct host did not exit within a minute")
	}
}

func requireNativeHandoverRefusal(t *testing.T, root, path string, environment []string, reason string) {
	t.Helper()
	before := snapshotNativeHandover(t, root)
	p := startNativeHandover(t, path, environment)
	waitNativeHandover(t, p)
	if p.cmd.ProcessState.ExitCode() != 6 || p.stdout.Len() != 0 || p.stderr.String() != "witself-service-host: start refused: "+reason+"\n" {
		t.Fatal("direct host returned the wrong exit or streams")
	}
	if !maps.Equal(before, snapshotNativeHandover(t, root)) {
		t.Fatal("refused direct host changed the installation tree")
	}
	serviceGuards(t, root, false, false)
}

type nativeHandoverEntry struct {
	mode   fs.FileMode
	inode  uint64
	size   int64
	digest string
}

func snapshotNativeHandover(t *testing.T, root string) map[string]nativeHandoverEntry {
	t.Helper()
	tree := make(map[string]nativeHandoverEntry)
	removeMust(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		v := nativeHandoverEntry{mode: info.Mode(), inode: info.Sys().(*syscall.Stat_t).Ino, size: info.Size()}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			v.digest, err = os.Readlink(path)
		case info.Mode().IsRegular() && handoverSnapshotPrivate(rel):
			v.digest = info.ModTime().String()
		case info.Mode().IsRegular():
			var f *os.File
			f, err = os.Open(path)
			if err == nil {
				h := sha256.New()
				_, err = io.Copy(h, f)
				err = errors.Join(err, f.Close())
				v.digest = hex.EncodeToString(h.Sum(nil))
			}
		}
		tree[path] = v
		return err
	}))
	return tree
}

func handoverSnapshotPrivate(rel string) bool {
	path := filepath.ToSlash(rel)
	return strings.HasSuffix(path, ".secret") || strings.HasSuffix(path, ".token") || path == "run/postgres.password" ||
		strings.HasPrefix(path, "run/credentials/") || strings.HasPrefix(path, "pg/")
}

func runHealthyHandover(t *testing.T, s *managedService, relative, kind string, marked bool, binding servicebinding.Record) {
	t.Helper()
	entry := filepath.Join(s.root, repairEntryName)
	environment := nativeHandoverEnvironment(t, s, kind)
	if marked {
		environment = append(environment, "WITSELF_HOST_HANDOVER=1")
	}
	requireNativeHandoverProjection(t, s.root, relative, binding)
	projections := managedSnapshot(t, []string{entry, filepath.Join(s.root, repairBinding)})
	g, err := trust.LoadGeneration(s.root, s.activation.Generation)
	removeMust(t, err)
	cfg, err := configuration(s.root, g)
	removeMust(t, err)
	proof := &managedService{t: t, root: s.root, cell: s.cell}
	t.Cleanup(func() {
		for _, child := range proof.children {
			if alive, err := managedProcessAlive(child.fd, 0); err != nil || alive {
				t.Error("recorded fixture child survived the direct host")
				if err := unix.PidfdSendSignal(child.fd, unix.SIGKILL, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
					t.Error("could not end the recorded fixture child")
				} else if alive, err := managedProcessAlive(child.fd, 5000); err != nil || alive {
					t.Error("could not verify the recorded fixture child ended")
				}
			}
			if err := unix.Close(child.fd); err != nil {
				t.Error("could not close direct child's process handle")
			}
		}
	})
	p := startNativeHandover(t, entry, environment)
	pid := p.cmd.Process.Pid
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	serviceWait(ctx, t, "healthy activated host", func() bool {
		select {
		case <-p.done:
			t.Fatal("direct host exited before reaching healthy state")
		default:
		}
		h, err := s.cell.Control(ctx, "health")
		return err == nil && h.Healthy && !h.WorkInFlight && h.State == "running" && h.DesiredState == "running" && h.Generation == s.activation.Generation
	})
	if socketPeer(ctx, s.root) != pid {
		t.Fatal("control peer did not name the original host process")
	}
	serviceLease(t, s.root, pid, s.id)
	serviceGuards(t, s.root, true, false)
	proc := filepath.Join("/proc", strconv.Itoa(pid))
	image := filepath.Join(proc, "exe")
	path, err := os.Readlink(image)
	removeMust(t, err)
	if path != s.activation.Host || string(fixtureBytes(t, filepath.Join(proc, "cmdline"))) != entry+"\x00" {
		t.Fatal("direct startup changed its invocation or loaded the wrong generation")
	}
	f, err := os.Open(image)
	removeMust(t, err)
	h := sha256.New()
	n, err := io.Copy(h, f)
	removeMust(t, errors.Join(err, f.Close()))
	if n != s.activation.Identity.Size || hex.EncodeToString(h.Sum(nil)) != s.activation.Identity.Digest {
		t.Fatal("loaded bytes did not match the activated receipt")
	}
	proof.recordChildren(ctx)
	proof.requireActivatedChildren(cfg.Binaries)
	managedUnchanged(t, projections, "host start")
	removeMust(t, syscall.Kill(-pid, syscall.SIGINT))
	waitNativeHandover(t, p)
	removeMust(t, p.err)
	if p.cmd.ProcessState.Pid() != pid || p.stdout.Len() != 0 {
		t.Fatal("direct shutdown did not complete in the original process")
	}
	proof.childrenLive(false)
	serviceGuards(t, s.root, false, false)
	managedUnchanged(t, projections, "host stop")
}
