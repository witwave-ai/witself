package install

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
)

func releaseArchive(t *testing.T, source, dest string) {
	t.Helper()
	in, err := os.Open(source)
	removeMust(t, err)
	defer func() { removeMust(t, in.Close()) }()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	removeMust(t, err)
	_, copyErr := io.Copy(out, in)
	removeMust(t, out.Close())
	removeMust(t, copyErr)
}

func releaseHandoverSet(t *testing.T, manager bool) (Request, trust.ComponentSet) {
	t.Helper()
	tree, pack := os.Getenv("WITSELF_HANDOVER_TREE"), os.Getenv("WITSELF_HANDOVER_PACK")
	if tree == "" && pack == "" {
		t.Skip("NOT RUN: no unpacked release set")
	}
	for _, dir := range []string{tree, pack} {
		info, err := os.Lstat(dir)
		if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || err != nil || !info.IsDir() {
			t.Fatal("invalid release set directory")
		}
	}
	shortRootParent(t)
	t.Setenv("WITSELF_RUNTIME", "local")
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	if !manager {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("XDG_RUNTIME_DIR", "")
	}
	dir := t.TempDir()
	raw := fixtureBytes(t, filepath.Join(filepath.Dir(tree), "component-set.json"))
	set, err := trust.ParseComponentSet(raw)
	removeMust(t, err)
	if set.ReleaseTag != os.Getenv("TAG") || set.Source.Commit != os.Getenv("COMMIT") ||
		len(set.Platforms) != 1 || set.Platforms[0].OS != "linux" ||
		set.Platforms[0].Arch != "amd64" || len(set.Platforms[0].Components) != 5 {
		t.Fatal("wrong release set")
	}
	for _, component := range set.Platforms[0].Components {
		name := component.Archive.Name
		releaseArchive(t, filepath.Join(pack, name), filepath.Join(dir, name))
	}
	delegation := fixtureBytes(t, filepath.Join("..", "trust", "testdata", "vectors", "setup-delegation.json"))
	rootKey := fixtureKey(t, "root-a")
	key, err := trust.PublicKeyFromRSA(&rootKey.PublicKey)
	removeMust(t, err)
	sig, err := trust.SignDocument(delegation, "delegation", rootKey)
	removeMust(t, err)
	fixtureWrite(t, filepath.Join(dir, "delegation.json"), delegation)
	fixtureWrite(t, filepath.Join(dir, "delegation.json.sig.json"), sig)
	writeSet(t, dir, set)
	root := filepath.Join(shortTempDir(t), "cell")
	if manager {
		root = filepath.Join(filepath.Dir(tree), "cell")
		if _, err := os.Lstat(root); !os.IsNotExist(err) {
			t.Fatal("owner needs a fresh cell path")
		}
	} else {
		cleanupGeneration(t, root)
	}
	return Request{
		Root: root, SetDir: dir, Roots: []trust.PublicKey{key}, ReleaseTag: set.ReleaseTag,
		Clock:  trust.Clock{Trusted: true, Now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)},
		Expiry: time.Now().UTC().Truncate(time.Second).Add(48 * time.Hour),
	}, set
}

func TestHostHandoverRelease(t *testing.T) {
	req, set := releaseHandoverSet(t, false)
	runHostHandover(t, req, set)
}

func TestHostHandoverReleaseSystemd(t *testing.T) {
	if os.Getenv("WITSELF_HANDOVER_SYSTEMD") != "1" {
		t.Skip("NOT RUN: owner user manager required")
	}
	req, set := releaseHandoverSet(t, true)
	s, previous := prepareHostHandover(t, req, set, os.Getenv("WITSELF_HANDOVER_TREE"))
	p := plannedPaths(localcell.NewServiceAdapter(), serviceDescriptor(t, s.root))
	if !p.valid(s.id) || !p.absent() {
		t.Fatal("need fresh user unit paths")
	}
	s.unit, s.link = p.unit, p.link
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		_, err := Remove(ctx, RemoveRequest{Root: s.root, InstallationID: s.id})
		if err != nil || !p.absent() {
			t.Error("owner removal or unit cleanup failed")
		}
		for _, child := range s.children {
			if unix.Close(child.fd) != nil {
				t.Error("cannot close recorded child descriptor")
			}
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	_, err := Register(ctx, s.root)
	removeMust(t, err)
	s.manager(ctx, "stop")
	serviceGuards(t, s.root, false, false)
	entry := filepath.Join(s.root, repairEntryName)
	current, err := filepath.Rel(s.root, s.activation.Host)
	removeMust(t, err)
	repairEntryIs(t, s.root, current)
	old, err := filepath.Rel(s.root, previous.Host)
	removeMust(t, err)
	removeMust(t, os.Remove(entry))
	removeMust(t, os.Symlink(old, entry))
	active := serviceActiveRecord(t, s.root)
	binding, kind, err := readServiceBinding(s.root)
	if err != nil || kind != bindingRecord || binding.Generation != s.activation.Generation ||
		binding.Generation != active.Generation || binding.ActivationRevision != active.ActivationRevision {
		t.Fatal("need the active binding")
	}
	show := unitShow(ctx, s.id, "MainPID")
	if show == nil {
		t.Fatal("no user manager tool")
	}
	start := exec.CommandContext(ctx, show.Path, "--user", "--no-block", "start", filepath.Base(s.unit))
	start.Env = show.Env
	repairEntryIs(t, s.root, old)
	removeMust(t, start.Start())
	defer func() {
		if start.ProcessState == nil {
			_ = start.Wait()
		}
	}()
	pid := 0
	sample, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	for pid == 0 && sample.Err() == nil {
		pid = unitPID(sample, s.id)
	}
	if pid <= 1 {
		t.Fatal("missing initial main PID")
	}
	fd, err := unix.PidfdOpen(pid, 0)
	removeMust(t, err)
	defer func() { removeMust(t, unix.Close(fd)) }()
	exe := filepath.Join("/proc", strconv.Itoa(pid), "exe")
	before, err := os.Readlink(exe)
	if err != nil || before != previous.Host || !managedAlive(t, fd) {
		t.Fatal("missed the main process running T")
	}
	t.Logf("T main PID %d", pid)
	removeMust(t, start.Wait())
	health, end := context.WithTimeout(ctx, 5*time.Minute)
	defer end()
	serviceWait(health, t, "healthy activated host", func() bool {
		h, err := s.cell.Control(health, "health")
		return err == nil && h.Healthy && !h.WorkInFlight && h.State == "running" &&
			h.DesiredState == "running" && h.Generation == s.activation.Generation
	})
	after, _, _ := s.registered(true)
	if after != pid || !managedAlive(t, fd) {
		t.Fatal("handover changed the main process")
	}
	t.Logf("S main PID %d", after)
	repairEntryIs(t, s.root, old)
	again, kind, err := readServiceBinding(s.root)
	if err != nil || kind != bindingRecord || again != binding {
		t.Fatal("handover changed the binding")
	}
	serviceGuards(t, s.root, true, false)
	s.recordChildren(ctx)
	s.manager(ctx, "stop")
	if managedAlive(t, fd) {
		t.Fatal("main process survived stop")
	}
	s.childrenLive(false)
	serviceGuards(t, s.root, false, false)
}
