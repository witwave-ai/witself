//go:build linux || darwin

package trust

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

func TestPathFailure(t *testing.T) {
	dir := t.TempDir()
	regular := filepath.Join(dir, "file")
	link := filepath.Join(dir, "link")
	requireInstallationPublishFixture(t, os.WriteFile(regular, nil, 0600))
	requireInstallationPublishFixture(t, os.Symlink(regular, link))
	_, missing := os.Lstat(filepath.Join(dir, "absent"))
	_, parent := os.Lstat(filepath.Join(regular, "child"))
	_, loop := openHostExecutable(link)
	_, long := os.Lstat(filepath.Join(dir, strings.Repeat("a", 1024)))
	f, err := os.OpenFile(regular, os.O_WRONLY, 0)
	requireInstallationPublishFixture(t, err)
	_, read := f.Read(make([]byte, 1))
	requireInstallationPublishFixture(t, f.Close())
	_, closed := f.Stat()
	// A privileged test process can open a mode-zero file.
	requireInstallationPublishFixture(t, os.Chmod(regular, 0))
	f, denied := os.Open(regular)
	if denied == nil {
		requireInstallationPublishFixture(t, f.Close())
		denied = syscall.EACCES
	}
	requireInstallationPublishFixture(t, os.Symlink(filepath.Dir(dir), filepath.Join(dir, "outside")))
	inside, err := os.OpenRoot(dir)
	requireInstallationPublishFixture(t, err)
	_, escape := inside.Lstat("outside/any")
	requireInstallationPublishFixture(t, inside.Close())
	if pathFailure(escape, ExtractEntryType, ExtractFilesystem) != ExtractEntryType || errors.Is(escape, os.ErrNotExist) {
		t.Errorf("%v did not count as a changed payload", escape)
	}
	for _, tc := range []struct {
		err    error
		want   error
		reason Reason
	}{
		{ExtractEntryType, ExtractEntryType, ExtractEntryType},
		{missing, syscall.ENOENT, ExtractEntryType},
		{parent, syscall.ENOTDIR, ExtractEntryType},
		{loop, syscall.ELOOP, ExtractEntryType},
		{denied, syscall.EACCES, ExtractEntryType},
		{os.Link(dir, filepath.Join(dir, "directory-link")), syscall.EPERM, ExtractEntryType},
		{long, syscall.ENAMETOOLONG, ExtractFilesystem},
		{read, syscall.EBADF, ExtractFilesystem},
		{closed, os.ErrClosed, ExtractFilesystem},
		{syscall.EIO, syscall.EIO, ExtractFilesystem},
		{syscall.ENFILE, syscall.ENFILE, ExtractFilesystem},
		{nil, nil, ExtractEntryType},
	} {
		if !errors.Is(tc.err, tc.want) {
			t.Fatalf("did not produce %v", tc.want)
		}
		if got := pathFailure(tc.err, ExtractEntryType, ExtractFilesystem); got != tc.reason {
			t.Errorf("%v gave %s, want %s", tc.want, got, tc.reason)
		}
	}
}

func TestActivationPathFailures(t *testing.T) {
	root, g, _ := payloadFixture(t)
	long := strings.Repeat("a", 1024)
	if _, err := LoadGeneration(root, long); !errors.Is(err, ReasonStateIO) {
		t.Errorf("generation name too long returned %s", reasonOf(err))
	}
	if _, err := LoadGeneration(root, "missing"); err != ReasonGenerationInvalid {
		t.Errorf("missing generation returned %s", reasonOf(err))
	}
	host := filepath.Join(root, "payload", g.Name, g.Host)
	link := filepath.Join(root, "link")
	requireInstallationPublishFixture(t, os.Symlink(host, link))
	for _, tc := range []struct {
		name string
		want Reason
	}{
		{filepath.Join(root, long), ReasonStateIO},
		{filepath.Join(root, "missing"), ReasonPayloadIdentity},
		{link, ReasonPayloadIdentity},
		{filepath.Join(host, "child"), ReasonPayloadIdentity},
	} {
		if _, err := readHostIdentity(tc.name); err != tc.want {
			t.Errorf("identity returned %s, want %s", reasonOf(err), tc.want)
		}
		var privateErr error = ReasonStateIO
		if tc.name == filepath.Join(root, "missing") {
			privateErr = nil // private storage may have a missing suffix
		}
		if privatePathComponents(tc.name) != privateErr {
			t.Error("private path refusal changed")
		}
		p := ServicePayload{Generation: g.Name, Host: tc.name}
		r := ActivationReceipt{Version: 1, Generation: g.Name, Host: tc.name}
		if err := VerifyPayloadIdentity(p, r); err != ReasonPayloadIdentity {
			t.Errorf("launch returned %s", reasonOf(err))
		}
	}
}

func TestInterruptedActivationDamage(t *testing.T) {
	for _, damage := range []string{"missing", "file link", "parent link", "directory", "mode zero", "byte", "second name"} {
		t.Run(damage, func(t *testing.T) {
			op := newPendingPair(t)
			root, g := op.input.root, op.generation
			before := claimJournal(t, root)
			host := filepath.Join(root, "payload", g.Name, g.Host)
			aside := filepath.Join(root, "aside")
			switch damage {
			case "missing":
				requireInstallationPublishFixture(t, os.Remove(host))
			case "file link":
				requireInstallationPublishFixture(t, os.Rename(host, aside))
				requireInstallationPublishFixture(t, os.Symlink(aside, host))
			case "parent link":
				parent := filepath.Dir(host)
				requireInstallationPublishFixture(t, os.Rename(parent, aside))
				requireInstallationPublishFixture(t, os.Symlink(aside, parent))
			case "directory":
				requireInstallationPublishFixture(t, os.Remove(host))
				requireInstallationPublishFixture(t, os.Mkdir(host, 0700))
			case "mode zero":
				requireInstallationPublishFixture(t, os.Chmod(host, 0))
			case "byte":
				requireInstallationPublishFixture(t, os.WriteFile(host, []byte("Data"), 0755))
			case "second name":
				requireInstallationPublishFixture(t, os.Link(host, host+".extra"))
			}
			p, r, err := Activate(t.Context(), root, g.Name, op.input.clock)
			if err != ReasonActivationPendingDiscard || !reflect.DeepEqual(p, ServicePayload{}) || !reflect.DeepEqual(r, ActivationReceipt{}) {
				t.Fatalf("damaged activation returned %s or handed off a payload", reasonOf(err))
			}
			if j := claimJournal(t, root); !reflect.DeepEqual(j, before) {
				t.Fatalf("damage left %s or another journal", j.Generations[g.Name].State)
			}
		})
	}
}

func TestActivationDescriptorLimits(t *testing.T) {
	if flag.Arg(0) != "descriptor-sweep" {
		exe, err := os.Executable()
		requireInstallationPublishFixture(t, err)
		cmd := exec.CommandContext(t.Context(), exe, "-test.run=^"+t.Name()+"$", "-test.v", "--", "descriptor-sweep")
		cmd.Env = []string{"WITSELF_HOME=" + t.TempDir(), "DSH_HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir()}
		out, err := cmd.CombinedOutput()
		if err != nil || !bytes.Contains(out, []byte("--- PASS: "+t.Name())) {
			t.Fatalf("descriptor sweep: %v\n%s", err, out)
		}
		t.Logf("%s", out)
		return
	}
	sweepActivationLimits(t, false)
}

func sweepActivationLimits(t *testing.T, hostOnly bool) {
	var normal syscall.Rlimit
	requireInstallationPublishFixture(t, syscall.Getrlimit(syscall.RLIMIT_NOFILE, &normal))
	failures := 0
	// Existing descriptors remain usable even with a soft limit of zero.
	for limit := uint64(0); limit <= normal.Cur; limit++ {
		op := newPendingPair(t)
		root, name, clock := op.input.root, op.generation.Name, op.input.clock
		pending := claimJournal(t, root)
		low := normal
		low.Cur = limit
		hit := false
		pass := observeActivationCall
		if hostOnly {
			observeActivationCall = func(point string, err error) error {
				switch point {
				case "host-open-limit":
					requireInstallationPublishFixture(t, syscall.Setrlimit(syscall.RLIMIT_NOFILE, &low))
				case "host-open":
					requireInstallationPublishFixture(t, syscall.Setrlimit(syscall.RLIMIT_NOFILE, &normal))
					hit = errors.Is(err, syscall.EMFILE)
				}
				return err
			}
		} else {
			requireInstallationPublishFixture(t, syscall.Setrlimit(syscall.RLIMIT_NOFILE, &low))
		}
		p, receipt, err := Activate(t.Context(), root, name, clock)
		requireInstallationPublishFixture(t, syscall.Setrlimit(syscall.RLIMIT_NOFILE, &normal))
		observeActivationCall = pass
		j, loadErr := loadHandoff(root)
		requireInstallationPublishFixture(t, loadErr)
		record := j.Generations[name]
		t.Logf("limit %d: %s, %s", limit, reasonOf(err), record.State)
		if err == nil {
			if p.Generation != name || receipt.Generation != name || record.State != "activated" || !reflect.DeepEqual(record.Receipt, &receipt) || failures == 0 {
				t.Fatal("sweep missed exhaustion or durable activation")
			}
			t.Logf("%d steps, %d left pending by the check", limit+1, failures)
			return
		}
		// A lower limit stops the call before the check of the pending
		// generation. None may be taken for damage.
		if err == ReasonActivationPendingRetry && (!hostOnly || hit) {
			failures++
		} else if hostOnly || err == ReasonActivationPendingDiscard {
			t.Fatalf("limit %d gave %s, want a retry", limit, reasonOf(err))
		}
		if !reflect.DeepEqual(j, pending) || !reflect.DeepEqual(p, ServicePayload{}) || !reflect.DeepEqual(receipt, ActivationReceipt{}) {
			t.Fatalf("limit %d left %s and another journal or handed off a payload", limit, record.State)
		}
		p, receipt, err = Activate(t.Context(), root, name, clock)
		j, loadErr = loadHandoff(root)
		requireInstallationPublishFixture(t, loadErr)
		if err != nil || p.Generation != name || receipt.Generation != name || VerifyPayloadIdentity(p, receipt) != nil ||
			j.Generations[name].State != "activated" || !reflect.DeepEqual(j.Generations[name].Receipt, &receipt) {
			t.Fatalf("normal retry after limit %d failed (%s)", limit, reasonOf(err))
		}
	}
	t.Fatal("activation never succeeded")
}

// A changed path stays a damaged declaration, whatever the name now holds.
func TestChannelAncestryRecheck(t *testing.T) {
	other := channelTestRoot(t)
	missing := filepath.Join(other, "missing")
	a, err := observeChannelAncestry(missing)
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, a.recheck())
	requireInstallationPublishFixture(t, os.Symlink(other, missing))
	if a.recheck() != ReasonChannelReceiptInvalid {
		t.Fatal("changed declaration lost its refusal")
	}
	existing, err := observeChannelAncestry(other)
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, os.Remove(missing))
	aside := other + "-aside"
	requireInstallationPublishFixture(t, os.Rename(other, aside))
	requireInstallationPublishFixture(t, os.Mkdir(other, 0700))
	if existing.recheck() != ReasonChannelReceiptInvalid {
		t.Fatal("replacement ancestor lost its refusal")
	}
	requireInstallationPublishFixture(t, os.Remove(other))
	requireInstallationPublishFixture(t, os.Remove(aside))
	if existing.recheck() != ReasonChannelReceiptInvalid {
		t.Fatal("missing ancestor lost its refusal")
	}
}
