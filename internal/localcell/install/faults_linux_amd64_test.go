package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/runtimeconfig"
	"github.com/witwave-ai/witself/internal/store"
)

// Build a second copy of this test binary. Only the copy observes internal
// boundaries. A failed action goes through the real journal and rollback,
// including pg_ctl's interval without a process record.
type rowCheck func(context.Context, pgx.Tx, store.FirstOwner, Request) error

var attachObserver func(func(string) error, rowCheck)
var attachFirstOwnerCommit func(func())
var attachLaunches func(proofLaunchHook)

func instrumentedBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{}
	edit := func(name, old, replace string) {
		t.Helper()
		path, err := filepath.Abs(name)
		if err != nil {
			t.Fatal("source path")
		}
		input := path
		if modified, ok := files[path]; ok {
			input = modified
		}
		body := strings.ReplaceAll(string(fixtureBytes(t, input)), "\r\n", "\n")
		if old == "" {
			body += "\n" + replace + "\n"
		} else {
			if strings.Count(body, old) != 1 {
				t.Fatalf("overlay requires exactly one source match in %s", filepath.Base(name))
			}
			body = strings.Replace(body, old, replace, 1)
		}
		output := filepath.Join(dir, strconv.Itoa(len(files))+"-"+filepath.Base(path))
		fixtureWrite(t, output, []byte(body))
		files[path] = output
	}
	edit("../files.go", "", "var ObserveInstallation func(string)error")
	edit("../trust/installation.go", "", "var ObserveInstallation func(string)error")
	edit("faults_linux_amd64_test.go", "", `func init(){
 attachObserver=func(observe func(string)error,check rowCheck){
 inspectOwner=check
 localcell.ObserveInstallation=observe
 trust.ObserveInstallation=observe
 }
 attachFirstOwnerCommit=func(observe func()){localcell.ObserveFirstOwnerCommit=observe}
 attachLaunches=func(launch proofLaunchHook){localcell.RecordLaunch=launch}
 }`)
	point := func(file, where, event string) {
		edit(file, where, `if err:=ObserveInstallation("`+event+`");err!=nil{return err};`+where)
	}
	for _, site := range []struct{ needle, label string }{
		{"root, err := lockfile.InstallationPhysicalPath", "root"},
		{"location, refusal := inspectRoot", "look"},
		{"expiry := r.Expiry.UTC()", "expiry"},
		{"b, err := trust.ReadSetDirectory", "set"},
		{"archive, inventory, err := trust.InspectArchive", "archive"},
		{"g, err := b.GenerationMetadata()", "map"},
		{"if !glibcAtLeast", "glibc"},
		{"installationID, err := id.New", "id"},
		{"return Result{InstallationID:", "return"},
	} {
		edit("install_linux_amd64.go", site.needle, `_ = localcell.ObserveInstallation("`+site.label+`");`+site.needle)
	}
	edit("install_linux_amd64.go", "host.uid() == 0", `func()int{_=localcell.ObserveInstallation("user");return host.uid()}()==0`)
	edit("install_linux_amd64.go", "host.free(location)", `func()uint64{_=localcell.ObserveInstallation("space");return host.free(location)}()`)
	edit("install_linux_amd64.go", "var err error", `var err error; if err=localcell.ObserveInstallation("transaction");err!=nil{return err}`)
	edit("install_linux_amd64.go", "owner, err = store.CreateFirstOwner(ctx, tx, r.Expiry)", `owner, err = store.CreateFirstOwner(ctx, tx, r.Expiry)
 if err==nil{err=inspectOwner(ctx,tx,owner,r)}`)
	// The overlay adds the observer to a non-test source. Its implementation
	// is assigned by the test initializer.
	edit("install_linux_amd64.go", "", `var inspectOwner func(context.Context,pgx.Tx,store.FirstOwner,Request)error`)

	edit("../trust/installation_create_unix.go", "os.Geteuid(), nil, nil)", "os.Geteuid(), ObserveInstallation, nil)")
	point("../trust/channel.go", "previous, err := ReadChannelReceipt(root)", "receipt")
	point("../trust/payload.go", "if err := persistGenerationTrust", "stage")
	point("../trust/payload.go", "return extractGeneration(ctx, s, g, archives)", "extract")
	point("../trust/payload.go", "if err := extractVerified(ctx, archive,", "unpack")
	edit("../trust/activation.go", "p, a, err := checkActivation(ctx, s, generation, clock, r.State == \"activated\")", `if err:=ObserveInstallation("activate");err!=nil{return ServicePayload{},ActivationReceipt{},err}
 p, a, err := checkActivation(ctx, s, generation, clock, r.State == "activated")`)
	edit("../trust/writer_session_unix.go", "check := s.revalidate(context.Background())", `check:=s.revalidate(context.Background())
 if err:=ObserveInstallation("close");err!=nil{check=err}`)
	point("../lifecycle.go", "recorded := c.hasInstallationRecord()", "layout")
	point("../lifecycle.go", "pgVersion, err := c.reportedVersion", "versions")
	point("../lifecycle.go", `return c.journal(ctx, operation, "operation", "started")`, "begin")
	edit("../files.go", "if err := fn(); err != nil {", `if err:=func()error{
 if operation=="install"{if err:=ObserveInstallation(step);err!=nil{return err}}
 return fn()
 }();err!=nil{`)
	// Without an owner's records the hook does nothing.
	edit("../commands.go", "", `var RecordLaunch = func(root, program, tool string)(func(string,int),error){return func(string,int){},nil}`)
	// Signal cancellation with the child running, then wait via the original
	// exec.Cmd. A removed WithoutCancel kills the waiting child. The records
	// are no observer event: the intent precedes Start, the identity precedes
	// the first observer, and the postmaster's precedes its crash boundary.
	edit("../commands.go", "if err := cmd.Run(); err != nil {", `if err:=func()error{
 if tool!="initdb"&&(tool!="pg_ctl"||args[0]!="start"){return cmd.Run()}
 launched,err:=RecordLaunch(c.cfg.Root,cmd.Path,tool)
 if err!=nil{return err}
 if err:=cmd.Start();err!=nil{launched("failed",0);return err}
 launched("identity",cmd.Process.Pid)
 if tool=="initdb"{
 _=ObserveInstallation("initdb_pid "+strconv.Itoa(cmd.Process.Pid))
 err:=cmd.Wait()
 launched("returned",0)
 if err==nil{_=ObserveInstallation("initdb_finished")}
 return err
 }
 _=ObserveInstallation("pg_ctl")
 err=cmd.Wait()
 pid,_:=c.postmaster(context.Background())
 launched("postmaster",pid)
 launched("returned",0)
 return err
 }();err!=nil{`)
	edit("../files.go", `return c.journal(ctx, operation, step, "done")`, `if err:=c.journal(ctx,operation,step,"done");err!=nil{return err}
 return ObserveInstallation("done "+operation+" "+step)`)
	// Only the O1 committed mode observes the successful return from Commit.
	const firstOwnerStep = "type FirstOwnerStep func(context.Context, pgx.Tx) error"
	edit("../installer_principals.go", firstOwnerStep, firstOwnerStep+"\n\nvar ObserveFirstOwnerCommit func()")
	edit("../installer_principals.go", "return tx.Commit(ctx)", `if err:=tx.Commit(ctx);err!=nil{return err}
 if ObserveFirstOwnerCommit!=nil{ObserveFirstOwnerCommit()}
 return nil`)
	point("../postgres_unix.go", "pid, err := c.postmaster(context.Background())", "postmaster")
	point("../lifecycle.go", "m.Installed = true\n\tif options.FirstOwner == nil", "publish_manifest")
	edit("../lifecycle.go", "result.Manifest, err = readManifest(ctx, c.cfg.Root)", `result.Manifest, err = readManifest(ctx, c.cfg.Root)
 _=ObserveInstallation("read_manifest")`)
	const last = `return c.journal(context.Background(), "install", "operation", "done")`
	const check = "if err := ctx.Err(); err != nil {\n\t\treturn err\n\t}\n\t"
	edit("../lifecycle.go", check+last, `_=ObserveInstallation("manifest_written");`+check+`
 if err:=ObserveInstallation("last");err!=nil{return err}
 if err:=c.journal(context.Background(),"install","operation","done");err!=nil{return err}
 return ObserveInstallation("completed")`)
	raw, err := json.Marshal(map[string]any{"Replace": files})
	if err != nil {
		t.Fatal("cannot encode overlay")
	}
	overlay := filepath.Join(dir, "overlay.json")
	fixtureWrite(t, overlay, raw)
	binary := filepath.Join(dir, "instrumented")
	cmd := exec.CommandContext(t.Context(), "go", "test", "-c", "-overlay="+overlay, "-o", binary, ".")
	for _, name := range []string{"PATH", "HOME", "GOCACHE", "GOMODCACHE", "GOPATH", "TMPDIR", "WITSELF_HOME", "DSH_HOME"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	cmd.Env = append(cmd.Env, "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local")
	if cmd.Run() != nil {
		t.Fatal("cannot build instrumented installation test")
	}
	return binary
}

// Called after the last write, before commit, in the instrumented binary
// only. No test needs to read the cluster's password files.
func checkOwnerRows(ctx context.Context, tx pgx.Tx, owner store.FirstOwner, r Request) error {
	fail := errors.New("invalid initial rows")
	if end := owner.Window.Admission.Add(24 * time.Hour); owner.Window.Deadline != r.Expiry.UTC() && owner.Window.Deadline != end || owner.Window.Deadline.After(r.Expiry) || owner.Window.Deadline.After(end) {
		return fail
	}
	var exact bool
	err := tx.QueryRow(ctx, `SELECT (SELECT count(*)=1 FROM accounts WHERE is_default AND status='active')
 AND (SELECT count(*)=1 FROM operators WHERE is_root)
 AND (SELECT count(*)=1 FROM realms WHERE name='default')
 AND (SELECT count(*)=1 FROM agents WHERE name='default')
 AND (SELECT count(*)=1 FROM realm_avatar_styles)
 AND (SELECT count(*)=1 FROM agent_avatar_profiles)
 AND (SELECT count(*)=3 FROM account_events)
 AND (SELECT count(*)=2 AND count(DISTINCT kind)=2 AND bool_and(expires_at IS NOT NULL AND expires_at=$1 AND kind IN ('operator','agent')) FROM tokens)
 AND current_setting('log_min_error_statement')='panic' AND current_setting('log_min_messages')='panic'`, owner.Window.Deadline).Scan(&exact)
	if err != nil || !exact {
		return fail
	}
	return nil
}

func proofProcess(t *testing.T, binary, input, mode string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestManagedInstall$", "-test.timeout=15m", input, mode)
	cmd.Env = []string{"WITSELF_HOME=" + t.TempDir(), "DSH_HOME=" + t.TempDir()}
	return cmd
}

const (
	proofChildTimeout = 15 * time.Minute // Matches the child flag in proofProcess.
	proofMarkerWait   = 30 * time.Second
)

type proofContender struct {
	cmd  *exec.Cmd
	done chan struct{}

	// Only the test and its cleanup callbacks access these fields.
	state         *os.ProcessState
	killAttempted bool
}

func (c *proofContender) observeWait() bool {
	select {
	case <-c.done:
		c.state = c.cmd.ProcessState
		return true
	default:
		return false
	}
}

func (c *proofContender) waitUntil(deadline time.Time) {
	if c.observeWait() || !time.Now().Before(deadline) {
		return
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case <-c.done:
	case <-timer.C:
	}
	c.observeWait()
}

func (c *proofContender) stopAndWait(deadline time.Time) {
	if c.observeWait() {
		return
	}
	c.killAttempted = true
	_ = c.cmd.Process.Kill() // Wait remains authoritative if natural exit races with Kill.
	c.waitUntil(deadline)
}

type proofPair struct {
	contenders      [2]*proofContender
	cleanupDeadline time.Time

	// With an owner the pair's launchers join its records.
	owner *proofOwner
	modes [2]string
}

func (p *proofPair) cleanupLimit(t *testing.T) time.Time {
	if p.cleanupDeadline.IsZero() {
		p.cleanupDeadline = proofLimit(t, proofMarkerWait)
	}
	return p.cleanupDeadline
}

func (p *proofPair) run(t *testing.T, prepare func(int) (*exec.Cmd, error)) error {
	t.Helper()
	deadline := time.Now().Add(proofChildTimeout)
	if outer, ok := t.Deadline(); ok {
		if reserve := outer.Add(-proofMarkerWait); reserve.Before(deadline) {
			deadline = reserve
		}
	}
	for i := range p.contenders {
		if !time.Now().Before(deadline) {
			return context.DeadlineExceeded
		}
		cmd, err := prepare(i)
		if err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			return context.DeadlineExceeded
		}
		if err := capProofChild(cmd, time.Until(deadline)); err != nil {
			return err
		}
		var c *proofContender
		if p.owner != nil {
			c, err = p.owner.start(t, p.modes[i], cmd, p.cleanupLimit)
		} else {
			c, err = startContender(t, cmd, p.cleanupLimit, nil)
		}
		if err != nil {
			return err
		}
		p.contenders[i] = c
	}
	var codes []int
	for _, c := range p.contenders {
		c.waitUntil(deadline)
		if c.state == nil {
			t.Fatal("proof contender wait did not establish terminal state")
		}
		codes = append(codes, c.state.ExitCode())
	}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{0, 42}) {
		t.Fatalf("unexpected contender results %v", codes)
	}
	return nil
}

func makeProofFolder(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "lcs-")
	removeMust(t, err)
	return dir
}

func (p *proofPair) cleanFolder(t *testing.T, dir string) {
	t.Helper()
	t.Cleanup(func() {
		if err := p.removeFolder(dir); err != nil {
			t.Error(err)
		}
	})
}

func (p *proofPair) removeFolder(dir string) error {
	for i, c := range p.contenders {
		if c != nil && c.state == nil {
			return fmt.Errorf("proof contender %d terminal state unresolved; retained proof folder %s", i+1, dir)
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return errors.New("could not remove the short temporary folder")
	}
	return nil
}

func nativeProof(t *testing.T, r Request) {
	t.Helper()
	binary := instrumentedBinary(t)
	// Every root below, in this process and its children, has this parent. The
	// caller already used TempDir, so a new TMPDIR would not shorten it.
	dir := makeProofFolder(t)
	owner := newProofOwner(t, dir)
	r.Root = filepath.Join(dir, "cell")
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal("cannot encode public request")
	}
	input := filepath.Join(dir, "input")
	fixtureWrite(t, input, raw)
	t.Run("unpacking", func(t *testing.T) {
		owner.admit(t)
		req := r
		req.Root = filepath.Join(dir, "l'été 50%")
		source := filepath.Join(dir, "unpack")
		data, err := json.Marshal(req)
		removeMust(t, err)
		fixtureWrite(t, source, data)
		t.Cleanup(func() { owner.settle(t) })
		cmd := owner.process(t, binary, source, "unpacking")
		cmd.Stdout = os.Stdout
		installer := owner.begin(t, "unpacking", cmd)
		waitForMarker(t, source+".held")
		if _, err := os.Lstat(filepath.Join(req.Root, "manifest.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("installer already published a manifest")
		}
		record, err := trust.OpenRemoval(req.Root)
		removeMust(t, err)
		remove := RemoveRequest{Root: req.Root, InstallationID: record.ID()}
		removeMust(t, record.Close())
		got, err := refusedInstall(t, owner, req, Unfinished)
		requireRefusal(t, got, err, Unfinished, "")
		removeUnchanged(t.Context(), t, remove, RemoveBusy, "")
		fixtureWrite(t, source+".resume", nil)
		if !owner.join(t, installer).Success() {
			t.Fatal("installer failed after unpacking")
		}
		checkStopped(t, activeCell(t, req.Root))
		removeGone(t, remove, "")
	})
	for i, cut := range []string{"sync published", "initdb_running", "postmaster", "done install postgres", "done install principal_verified", "done install first_owner", "last"} {
		t.Run(cut, func(t *testing.T) {
			owner.admit(t) // The input below is shared by every cut.
			req := r
			req.Root = filepath.Join(dir, "cut"+strconv.Itoa(i))
			raw, err := json.Marshal(req)
			if err != nil {
				t.Fatal("cannot encode crash request")
			}
			source := filepath.Join(dir, "cut")
			fixtureWrite(t, source, raw)
			interruptedInstall(t, owner, binary, source, cut, req)
		})
	}
	for _, mode := range []string{"suspend_bootstrap", "boundaries", "commit_error", "cancel_initdb", "record_error", "cancel_created_nothing", "cancel_after_manifest"} {
		t.Run(mode, func(t *testing.T) {
			t.Cleanup(func() { owner.settle(t) })
			cmd := owner.process(t, binary, input, mode)
			cmd.Stdout = os.Stdout
			if !owner.run(t, mode, cmd).Success() {
				t.Fatal("installation boundary failed")
			}
		})
	}
	cmd := owner.process(t, binary, input, "faults")
	cmd.Stdout = os.Stdout
	if !owner.run(t, "faults", cmd).Success() {
		t.Fatal("instrumented installation tests failed")
	}
	if !owner.settle(t) {
		t.FailNow()
	}
	// Both processes complete preflight before either can create the root.
	pair := proofPair{owner: owner, modes: [2]string{"left", "right"}}
	if err := pair.run(t, func(i int) (*exec.Cmd, error) {
		cmd := owner.process(t, binary, input, pair.modes[i])
		cmd.Stdout = os.Stdout
		return cmd, nil
	}); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("proof contender work exhausted its time budget")
		}
		t.Fatal("start contender")
	}
	cell, err := localcell.New(localcell.Config{Root: r.Root})
	if err != nil {
		t.Fatal("winner missing")
	}
	checkStopped(t, cell)
	installJournal(t, r.Root, true)
	got, err := refusedInstall(t, owner, r, AlreadyInstalled)
	requireRefusal(t, got, err, AlreadyInstalled, "")
	if !owner.settle(t) {
		t.FailNow()
	}
	// Abruptly exit a different process during start of the installed winner.
	interruptedStart(t, owner, binary, input, r)
}

// refusedInstall asks for a refusal that comes before anything is launched.
func refusedInstall(t *testing.T, owner *proofOwner, r Request, reason Reason) (Result, error) {
	t.Helper()
	return proofDirect(t, owner, proofCall{name: "refused install", root: r.Root, refused: func(err error) bool {
		var refusal *Error
		return errors.As(err, &refusal) && refusal.Reason == reason
	}}, func(ctx context.Context) (Result, error) { return Install(ctx, r) })
}

// proofReadiness is the product's bound for a step that may migrate first.
func proofReadiness(cfg localcell.Config) time.Duration {
	wait := cfg.MigrationWait
	if wait == 0 {
		wait = runtimeconfig.DefaultMigrationWait
	}
	return cfg.Timeout + wait
}

// proofInstallWaits lists the configured waits for admission. The owner
// bounds the call separately. The JOIN2 pull request describes the steps
// that cancellation does not shorten.
func proofInstallWaits(cfg localcell.Config) []time.Duration {
	return []time.Duration{proofReadiness(cfg), cfg.Timeout, cfg.Timeout, cfg.Timeout}
}

// proofRecoveryWaits are those of a repair, of a start with its six steps and
// its rollback, and of a stop.
func proofRecoveryWaits(cfg localcell.Config) []time.Duration {
	repair, stop := proofReadiness(cfg), cfg.Timeout
	start := []time.Duration{cfg.Timeout, cfg.Timeout, proofReadiness(cfg), cfg.Timeout, cfg.Timeout, cfg.Timeout, cfg.Timeout}
	return append(start, repair, stop)
}

const (
	proofJoinChildTest = "-test.run=^TestProofContenderJoinChild$"
	proofJoinChildMode = "proof-contender-join-child"
)

func TestProofContenderJoin(t *testing.T) {
	for _, name := range []string{"second_setup", "second_start"} {
		t.Run(name, func(t *testing.T) {
			testProofContenderEarlyJoin(t, name)
		})
	}
	t.Run("ordinary", func(t *testing.T) {
		pair, dir := proofJoinFixture(t)
		t.Cleanup(func() {
			for _, c := range pair.contenders {
				if c == nil || c.state == nil || c.killAttempted {
					t.Error("ordinary: contender cleanup did not observe an already completed wait without signaling")
				}
			}
		})
		outcomes := []int{0, 42}
		if err := pair.run(t, func(i int) (*exec.Cmd, error) {
			return proofJoinChild(t, dir, i, strconv.Itoa(outcomes[i])), nil
		}); err != nil {
			t.Fatal("ordinary: could not start the controlled pair")
		}
	})
	t.Run("uncertain", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatalf("set uncertain proof directory permissions: %v", err)
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 ||
			info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
			t.Fatal("uncertain: expected an owned private directory")
		}
		pair := proofPair{contenders: [2]*proofContender{{done: make(chan struct{})}}}
		retention := pair.removeFolder(dir)
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Fatal("uncertain: unproven contender folder was removed")
		}
		if retention == nil || !strings.Contains(retention.Error(), dir) {
			t.Fatal("uncertain: retention diagnostic did not identify the folder")
		}
	})
}

func proofJoinFixture(t *testing.T) (*proofPair, string) {
	t.Helper()
	dir := makeProofFolder(t)
	t.Cleanup(func() {
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Error("proof join fixture was not removed after cleanup")
		}
	})
	pair := new(proofPair)
	pair.cleanFolder(t, dir)
	return pair, dir
}

func testProofContenderEarlyJoin(t *testing.T, name string) {
	t.Helper()
	read, hold, err := os.Pipe()
	removeMust(t, err)
	t.Cleanup(func() {
		_ = hold.Close()
		_ = read.Close()
	})

	pair, dir := proofJoinFixture(t)
	faultReached := false
	t.Cleanup(func() {
		first := pair.contenders[0]
		if first == nil {
			return
		}
		if faultReached {
			if first.state == nil {
				t.Errorf("%s: missing registered terminal join", name)
			} else if !first.killAttempted || first.state.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Errorf("%s: held contender was not ended by registered cleanup", name)
			}
			if info, err := os.Stat(dir); err != nil || !info.IsDir() {
				t.Errorf("%s: fixture disappeared before the registered join could be checked", name)
			}
		}
		// Keep the pipe held until after this fallback. Record the failed
		// assertion above before observing or ending an unjoined child.
		if first.state == nil {
			first.stopAndWait(pair.cleanupLimit(t))
		}
	})

	setupFailure := errors.New("injected second contender setup failure")
	absent := filepath.Join(dir, "absent-executable")
	var second *exec.Cmd
	err = pair.run(t, func(i int) (*exec.Cmd, error) {
		if i == 0 {
			cmd := proofJoinChild(t, dir, i, "hold")
			cmd.Stdin = read
			return cmd, nil
		}
		if pair.contenders[0] == nil || pair.contenders[0].cmd.Process == nil {
			t.Fatal("first contender did not start before second setup")
		}
		waitForMarker(t, filepath.Join(dir, "ready-0"))
		if name == "second_setup" {
			return nil, setupFailure
		}
		second = exec.CommandContext(t.Context(), absent)
		return second, nil
	})
	switch name {
	case "second_setup":
		if !errors.Is(err, setupFailure) || second != nil {
			t.Fatal("second_setup: injected setup failure was not observed before second start")
		}
	case "second_start":
		var startErr *os.PathError
		if second == nil || second.Process != nil || second.ProcessState != nil ||
			!errors.As(err, &startErr) || startErr.Op != "fork/exec" ||
			startErr.Path != absent || !errors.Is(startErr, syscall.ENOENT) {
			t.Fatal("second_start: expected ENOENT from starting the absent executable")
		}
	}
	if pair.contenders[1] != nil {
		t.Fatal("failed second contender entered wait bookkeeping")
	}
	faultReached = true
}

func proofJoinChild(t *testing.T, dir string, index int, outcome string) *exec.Cmd {
	t.Helper()
	binary, err := os.Executable()
	removeMust(t, err)
	// The pair caps this timeout when it launches the child.
	cmd := exec.CommandContext(t.Context(), binary, proofJoinChildTest,
		"-test.timeout="+proofChildTimeout.String(), "--", proofJoinChildMode, dir, strconv.Itoa(index), outcome)
	cmd.Env = proofHomes(t, dir, index)
	return cmd
}

func TestProofContenderJoinChild(t *testing.T) {
	args := os.Args
	if len(args) != 8 || args[1] != proofJoinChildTest || args[3] != "--" || args[4] != proofJoinChildMode {
		return
	}
	dir, indexArg, outcome := args[5], args[6], args[7]
	index, err := strconv.Atoi(indexArg)
	if err != nil || index < 0 || index > 1 {
		t.Fatal("invalid proof contender index")
	}
	fixtureWrite(t, filepath.Join(dir, "ready-"+indexArg), nil)
	if outcome == "hold" {
		var b [1]byte
		_, _ = os.Stdin.Read(b[:])
		t.Fatal("held proof contender received input or lost its parent pipe")
	}
	code, err := strconv.Atoi(outcome)
	if err != nil || code < 0 || code > 125 {
		t.Fatal("invalid proof contender exit code")
	}
	waitForMarker(t, filepath.Join(dir, "ready-"+strconv.Itoa(1-index)))
	if code != 0 {
		os.Exit(code)
	}
}

func runInstrumented(t *testing.T) {
	observe := func(fn func(string) error) { attachObserver(fn, checkOwnerRows) }
	t.Helper()
	input, mode := os.Args[len(os.Args)-2], os.Args[len(os.Args)-1]
	var r Request
	if json.Unmarshal(fixtureBytes(t, input), &r) != nil {
		t.Fatal("invalid input")
	}
	adoptProofLaunches(t)
	if mode == "start" {
		observe(func(step string) error {
			if step == "done start postgres" {
				proofCut()
				os.Exit(73)
			}
			return nil
		})
		cell := activeCell(t, r.Root)
		returned := proofAttempt(t, r.Root)
		_ = cell.Start(t.Context())
		returned()
		t.Fatal("did not exit during start")
	}
	switch mode {
	case "unpacking":
		held := false
		observe(func(step string) error {
			if step == "unpack" && !held {
				held = true
				fixtureWrite(t, input+".held", nil)
				waitForMarker(t, input+".resume")
			}
			return nil
		})
		returned := proofAttempt(t, r.Root)
		got, err := Install(t.Context(), r)
		returned()
		if !held || err != nil || got.AgentToken.Reveal() == "" || got.OperatorToken.Reveal() == "" {
			t.Fatalf("installer failed to return both credentials after unpacking: %v", err)
		}
		return
	case "suspend_bootstrap":
		r.Root += mode
		testSuspendedBootstrap(t, r, Install)
		return
	case "boundaries", "commit_error", "cancel_initdb", "record_error", "cancel_created_nothing", "cancel_after_manifest":
		r.Root += mode
		testInstallationBoundary(t, r, mode)
		return
	case o1Committed, o1BeforeCommit, o1AfterDone:
		halfmadeO1Cut(t, input, mode, r)
		return
	case "faults", "left", "right":
	default:
		observe(func(step string) error {
			if step == mode || mode == "initdb_running" && strings.HasPrefix(step, "initdb_pid ") {
				if mode == "initdb_running" {
					fixtureWrite(t, input+".pid", []byte(strings.TrimPrefix(step, "initdb_pid ")))
				}
				// Kill this installer without running deferred rollback or release.
				proofCut()
				if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
					t.Fatal("kill installer")
				}
			}
			return nil
		})
		returned := proofAttempt(t, r.Root)
		_, _ = Install(t.Context(), r)
		returned()
		t.Fatal("did not exit at install boundary")
	}
	if mode == "left" || mode == "right" {
		observe(func(step string) error {
			// Both have observed ENOENT. Keep the winner's directory empty
			// until the other mkdir and its second inspection have finished.
			if step == "mkdir ." {
				fixtureWrite(t, input+mode, nil)
				if mode == "left" {
					waitForMarker(t, input+"right")
				} else {
					waitForMarker(t, input+"empty")
				}
			}
			if mode == "left" && step == "mkdir payload" {
				fixtureWrite(t, input+"empty", nil)
				waitForMarker(t, input+"lost")
			}
			return nil
		})
		returned := proofAttempt(t, r.Root)
		got, err := Install(t.Context(), r)
		returned()
		if mode == "right" {
			fixtureWrite(t, input+"lost", nil)
		}
		if err == nil && got.AgentToken.Reveal() != "" && got.OperatorToken.Reveal() != "" {
			return
		}
		var refused *Error
		if got == (Result{}) && errors.As(err, &refused) && (refused.Reason == Busy || refused.Reason == AlreadyInstalled) {
			fmt.Println("contender refused:", refused.Reason)
			os.Exit(42)
		}
		t.Fatalf("invalid race result: %v", err)
	}
	creation := []string{"mkdir .", "mkdir payload", "mkdir trust", "mkdir channel",
		"lock .handoff.lock", "lock .trust-state.lock", "lock .channel-receipt.lock", "lock .service-host.lock",
		"write payload/handoff.json", "sync payload/handoff.json", "write trust/trust-state.json", "sync trust/trust-state.json", "write channel/receipt.json", "sync channel/receipt.json",
		"sync payload", "sync trust", "sync channel", "sync .", "sync ..", "create marker", "write marker", "sync marker", "close marker", "publish", "sync published"}
	checks := strings.Fields("root look expiry set archive archive archive archive archive map glibc user space id")
	steps := strings.Fields("receipt stage extract activate layout versions begin manifest password initdb configure postgres pg_ctl postmaster database principal_credentials principals principal_migrations principal_grants principal_verified first_owner transaction stop publish_manifest last close")
	// Keep the installation marker rename distinct from manifest publication.
	expected := append(slices.Concat(checks, creation, steps), "return")
	for i, cut := range append(slices.Concat(creation, steps), "cancel_stage", "cancel_stop", "success") {
		t.Run(strings.ReplaceAll(cut, "/", "_"), func(t *testing.T) {
			req := r
			req.Root = filepath.Join(filepath.Dir(r.Root), fmt.Sprint(i))
			returned := proofAttempt(t, req.Root)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var seen []string
			hit := false
			observe(func(step string) error {
				if (cut == "cancel_stage" && step == "stage") || (cut == "cancel_stop" && step == "done install stop") {
					hit = true
					cancel()
					return nil
				}
				if step == "unpack" || strings.HasPrefix(step, "initdb_") || step == "read_manifest" || step == "manifest_written" || step == "completed" || strings.HasPrefix(step, "done ") {
					return nil
				}
				seen = append(seen, step)
				if step == "first_owner" {
					_, refusal := inspectRoot(ctx, req.Root)
					if refusal == nil || refusal.Reason != Busy {
						t.Error("open locked install not busy")
					}
				}
				if step == cut {
					hit = true
					if step == "pg_ctl" {
						cancel()
						return nil
					}
					return errors.New("injected failure")
				}
				return nil
			})
			got, err := Install(ctx, req)
			returned()
			observe(func(string) error { return nil })
			cell, openErr := localcell.New(localcell.Config{Root: req.Root})
			if openErr != nil {
				t.Fatal("cannot inspect installation")
			}
			if cut == "success" {
				if err != nil || !slices.Equal(seen, expected) || got.AgentToken.Reveal() == "" || got.OperatorToken.Reveal() == "" {
					t.Fatalf("order or initial rows failed at %v", seen)
				}
				installJournal(t, req.Root, true)
				checkStopped(t, cell)
				return
			}
			if !hit {
				t.Fatal("did not reach requested failure")
			}
			if cut == "mkdir ." {
				requireRefusal(t, got, err, RequestInvalid, "")
				return
			}
			requireRefusal(t, got, err, Failed, "")
			checkStopped(t, cell)
			if cut == "mkdir payload" {
				returned = proofAttempt(t, req.Root)
				again, err := Install(t.Context(), req)
				returned()
				if err != nil || again.InstallationID == "" {
					t.Fatal("empty root was not reusable")
				}
				return
			}
			if cut == "close" {
				returned = proofAttempt(t, req.Root)
				again, err := Install(t.Context(), req)
				returned()
				requireRefusal(t, again, err, AlreadyInstalled, "")
				return
			}
			returned = proofAttempt(t, req.Root)
			again, err := Install(t.Context(), req)
			returned()
			reason := Unfinished
			if _, statErr := os.Lstat(filepath.Join(req.Root, removeMarker)); errors.Is(statErr, os.ErrNotExist) {
				reason = Unreadable
			}
			requireRefusal(t, again, err, reason, "")
			returned = proofAttempt(t, req.Root)
			if cell.Start(t.Context()) == nil {
				t.Fatal("failed installation started") // Its record stays open.
			}
			returned()
			if cut == "pg_ctl" && !slices.Contains(seen, "postmaster") {
				t.Fatal("cancelled pg_ctl before process publication")
			}
		})
	}
}

func activeCell(t *testing.T, root string) *localcell.Cell {
	t.Helper()
	cell, err := localcell.New(activeConfiguration(t, root))
	if err != nil {
		t.Fatal("cannot open cell")
	}
	return cell
}

func activeConfiguration(t *testing.T, root string) localcell.Config {
	t.Helper()
	j, err := trust.InspectHandoff(t.Context(), root)
	if err != nil || len(j.Generations) != 1 {
		t.Fatal("no active generation after exit")
	}
	for name := range j.Generations {
		g, err := trust.LoadGeneration(root, name)
		if err != nil {
			t.Fatal("cannot open generation")
		}
		cfg, err := configuration(root, g)
		if err != nil {
			t.Fatal("cannot map generation")
		}
		return cfg
	}
	t.Fatal("missing generation")
	return localcell.Config{}
}

func cleanupPostmaster(t *testing.T, r Request, cfg localcell.Config) {
	t.Helper()
	// Ensure a failing assertion cannot strand this fixture's postmaster.
	t.Cleanup(func() {
		data := filepath.Join(r.Root, "pg")
		if _, err := os.Stat(filepath.Join(data, "postmaster.pid")); os.IsNotExist(err) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, filepath.Join(cfg.Binaries.PostgresDir, "pg_ctl"), "stop", "-D", data, "-m", "fast", "-w")
		cmd.Env = []string{"LC_ALL=C"}
		if cmd.Run() != nil {
			t.Error("cannot stop test postmaster")
		}
	})
}

func interruptedInstall(t *testing.T, owner *proofOwner, binary, input, cut string, r Request) {
	t.Helper()
	t.Cleanup(func() { owner.settle(t) })
	if owner.run(t, cut, owner.process(t, binary, input, cut)).Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatal("did not reach crash boundary")
	}
	if cut == "sync published" {
		record, err := trust.OpenRemoval(r.Root)
		removeMust(t, err)
		id := record.ID()
		removeMust(t, record.Close())
		removeGone(t, RemoveRequest{Root: r.Root, InstallationID: id}, "")
		return
	}
	if cut == "initdb_running" {
		pid, err := strconv.Atoi(string(fixtureBytes(t, input+".pid")))
		removeMust(t, err)
		// initdb itself is not a daemon. Let the orphan finish initializing
		// the cluster before exercising removal of the interrupted step.
		waitForExit(t, pid)
	}
	cell, cfg := activeCell(t, r.Root), activeConfiguration(t, r.Root)
	state, err := cell.Inspect(t.Context())
	if err != nil || state.Interrupted == nil || state.Interrupted.Operation != "install" || state.Manifest == nil || state.Manifest.Installed != (cut == "last") || !strings.Contains(state.InstallState, "must remove") {
		t.Fatal("wrong crash state")
	}
	capture := func() map[string]string {
		out := map[string]string{}
		for _, name := range []string{"manifest.json", "journal/operations.jsonl", ".witself-installation.json", "channel/receipt.json", "trust/trust-state.json", "payload/handoff.json"} {
			out[name] = string(fixtureBytes(t, filepath.Join(r.Root, name)))
		}
		return out
	}
	before := capture()
	got, err := refusedInstall(t, owner, r, Unfinished)
	requireRefusal(t, got, err, Unfinished, "")
	for _, probe := range []struct {
		name string
		run  func(context.Context) error
	}{
		{"refused start", cell.Start},
		{"refused repair", cell.Repair},
		{"refused reinstall", func(ctx context.Context) error {
			return cell.Reinstall(ctx, localcell.ReinstallOptions{InstallationID: state.Manifest.InstallationID})
		}},
		{"refused cell install", func(ctx context.Context) error { return cell.Install(ctx, localcell.InstallOptions{}) }},
	} {
		// A command that got further than a refusal has written its journal.
		refused := func(err error) bool {
			for name, value := range before {
				if raw, readErr := os.ReadFile(filepath.Join(r.Root, name)); readErr != nil || string(raw) != value {
					return false
				}
			}
			return err != nil
		}
		if _, err := proofDirect(t, owner, proofCall{name: probe.name, root: r.Root, refused: refused}, func(ctx context.Context) (struct{}, error) {
			return struct{}{}, probe.run(ctx)
		}); err == nil {
			t.Fatal("adopted crashed installation")
		}
	}
	for name, value := range capture() {
		if before[name] != value {
			t.Fatal("crash refusal changed state")
		}
	}
	request := RemoveRequest{Root: r.Root, InstallationID: state.Manifest.InstallationID}
	pg := state.Processes["postgres"]
	wantLive := cut != "last" && cut != "initdb_running"
	if pg.Alive != wantLive || pg.Alive && pg.Matches != (cut != "postmaster") {
		t.Fatal("wrong postmaster state at interruption")
	}
	if cut == "done install postgres" {
		// Recheck the entire generation, even when pg_ctl itself is unchanged.
		j, err := trust.InspectHandoff(t.Context(), r.Root)
		removeMust(t, err)
		for name := range j.Generations {
			path := filepath.Join(r.Root, "payload", name, "app", "app", "witself")
			original := fixtureBytes(t, path)
			fixtureWrite(t, path, []byte("altered"))
			if _, err := Remove(t.Context(), request); err != RemoveBusy {
				t.Fatal("altered generation allowed stop")
			}
			if _, alive := removeChildIdentity(t, pg.PID); !alive {
				t.Fatal("altered generation stopped postmaster")
			}
			fixtureWrite(t, path, original)
		}
	}
	removeGone(t, request, state.Manifest.AccountID)
	if pg.Alive {
		if _, alive := removeChildIdentity(t, pg.PID); alive {
			t.Fatal("postmaster survived removal")
		}
	}
	if cut == "postmaster" {
		again, err := proofDirect(t, owner, proofCall{name: "fresh install", root: r.Root, roles: []string{"postgres"}, waits: proofInstallWaits(cfg)},
			func(ctx context.Context) (Result, error) { return Install(ctx, r) })
		if err != nil || again.InstallationID == request.InstallationID {
			t.Fatal("fresh installation after removal failed")
		}
		removeGone(t, RemoveRequest{Root: r.Root, InstallationID: again.InstallationID}, "")
	}
}

func interruptedStart(t *testing.T, owner *proofOwner, binary, input string, r Request) {
	t.Helper()
	cell, cfg := activeCell(t, r.Root), activeConfiguration(t, r.Root)
	// The owner asks this Stop first if a recorded postmaster is still live. It
	// reports a refusal and goes on, since an open start refuses every Stop.
	owner.product[r.Root] = cell.Stop
	t.Cleanup(func() {
		if !owner.settle(t) || t.Failed() {
			return
		}
		ctx, cancel := context.WithDeadline(context.Background(), proofLimit(t, time.Minute))
		defer cancel()
		if err := cell.Stop(ctx); err != nil {
			t.Errorf("cannot stop the recovered cell: %v", err)
		}
	})
	if owner.run(t, "start", owner.process(t, binary, input, "start")).ExitCode() != 73 {
		t.Fatal("start did not reach crash boundary")
	}
	state, err := cell.Inspect(t.Context())
	if err != nil || state.Interrupted == nil || state.Interrupted.Operation != "start" || !state.Processes["postgres"].Alive {
		t.Fatal("missing start interruption")
	}
	if _, err := proofDirect(t, owner, proofCall{
		name: "repair, start and stop", root: r.Root, roles: []string{"postgres", "server", "worker"}, waits: proofRecoveryWaits(cfg),
	}, func(ctx context.Context) (struct{}, error) {
		if cell.Repair(ctx) != nil || cell.Start(ctx) != nil || cell.Stop(ctx) != nil {
			return struct{}{}, errors.New("recovery refused")
		}
		return struct{}{}, nil
	}); err != nil {
		t.Fatal("record prevented ordinary start recovery")
	}
	checkStopped(t, cell)
}

func waitForMarker(t *testing.T, path string) {
	t.Helper()
	until := time.Now().Add(proofMarkerWait)
	for time.Now().Before(until) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("contender did not reach creation barrier")
}

func waitForExit(t *testing.T, pid int) {
	t.Helper()
	until := time.Now().Add(30 * time.Second)
	for time.Now().Before(until) {
		if _, alive := removeChildIdentity(t, pid); !alive {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("initialization process still alive")
}

func testInstallationBoundary(t *testing.T, r Request, mode string) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hit := false
	check := checkOwnerRows
	if mode == "commit_error" {
		check = func(ctx context.Context, tx pgx.Tx, owner store.FirstOwner, r Request) error {
			if err := checkOwnerRows(ctx, tx, owner, r); err != nil {
				return err
			}
			// Both inserts succeed. Only COMMIT checks the deferred constraint.
			_, err := tx.Exec(ctx, `CREATE TEMP TABLE duplicate_at_commit (n int UNIQUE DEFERRABLE INITIALLY DEFERRED);
 INSERT INTO duplicate_at_commit VALUES (1),(1)`)
			hit = err == nil
			return err
		}
	}
	var initPID, postmaster int
	finished := false
	read := make(chan struct{}, 1)
	resume := make(chan struct{})
	answer := make(chan *Error, 1)
	attachObserver(func(step string) error {
		switch mode {
		case "cancel_created_nothing":
			if step == "mkdir ." {
				hit = true
				cancel()
			}
		case "cancel_after_manifest":
			if step == "manifest_written" {
				hit = true
				cancel()
			}
		case "cancel_initdb":
			if pid, ok := strings.CutPrefix(step, "initdb_pid "); ok {
				var err error
				initPID, err = strconv.Atoi(pid)
				removeMust(t, err)
				hit = true
				cancel()
			}
			if step == "configure" {
				t.Fatal("advanced past cancelled initdb")
			}
			if step == "initdb_finished" {
				finished = true
			}
		case "record_error":
			if step == "postmaster" {
				data := fixtureBytes(t, filepath.Join(r.Root, "pg", "postmaster.pid"))
				var err error
				postmaster, err = strconv.Atoi(strings.SplitN(string(data), "\n", 2)[0])
				removeMust(t, err)
				removeMust(t, os.Mkdir(filepath.Join(r.Root, "run", "postgres.json"), 0700))
				hit = true
			}
		case "boundaries":
			switch step {
			case "first_owner":
				var m localcell.Manifest
				removeMust(t, json.Unmarshal(fixtureBytes(t, filepath.Join(r.Root, "manifest.json")), &m))
				if _, err := Remove(t.Context(), RemoveRequest{Root: r.Root, InstallationID: m.InstallationID}); err != RemoveBusy {
					t.Fatal("live installer removal not busy")
				}
				cell, err := localcell.New(localcell.Config{Root: r.Root})
				removeMust(t, err)
				state, err := cell.Inspect(t.Context())
				if err != nil || !state.Processes["postgres"].Alive || state.InstallState != "installation in progress" {
					t.Fatal("live install lost postmaster or progress state")
				}
			case "publish_manifest":
				// Park a locked reader after it read Installed=false.
				hit = true
				go func() {
					_, refusal := inspectRoot(t.Context(), r.Root)
					answer <- refusal
				}()
				select {
				case <-read:
					hit = false
				case <-time.After(10 * time.Second):
					t.Fatal("reader missed publication")
				}
			case "read_manifest":
				if hit {
					read <- struct{}{}
					<-resume
				}
			case "last":
				_, refusal := inspectRoot(t.Context(), r.Root)
				if refusal == nil || refusal.Reason != Busy {
					t.Fatal("installed manifest with open locked install not busy")
				}
			case "completed":
				cancel()
				close(resume)
			}
		}
		return nil
	}, check)
	returned := proofAttempt(t, r.Root)
	got, err := Install(ctx, r)
	returned()
	if mode == "boundaries" {
		if err != nil || ctx.Err() == nil || got.AgentToken.Reveal() == "" || got.OperatorToken.Reveal() == "" {
			t.Fatal("lost tokens after final journal line")
		}
		if refusal := <-answer; refusal == nil || refusal.Reason != Busy {
			t.Fatal("locked read spanning publication not busy")
		}
		installJournal(t, r.Root, true)
		return
	}
	if !hit {
		t.Fatal("missed installation boundary")
	}
	if mode == "cancel_created_nothing" {
		requireRefusal(t, got, err, Cancelled, "")
		if _, err := os.Lstat(r.Root); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("cancelled creation left a root")
		}
		return
	}
	requireRefusal(t, got, err, Failed, "")
	switch mode {
	case "record_error":
		if _, alive := removeChildIdentity(t, postmaster); alive {
			t.Fatal("rollback left unrecorded postmaster alive")
		}
	case "cancel_initdb":
		if _, alive := removeChildIdentity(t, initPID); alive || !finished {
			t.Fatal("cancellation cut initdb before it reaped its children")
		}
	case "cancel_after_manifest":
		var m localcell.Manifest
		removeMust(t, json.Unmarshal(fixtureBytes(t, filepath.Join(r.Root, "manifest.json")), &m))
		if !m.Installed {
			t.Fatal("missing last manifest")
		}
	}
	returned = proofAttempt(t, r.Root)
	again, err := Install(t.Context(), r)
	returned()
	if mode == "record_error" {
		requireRefusal(t, again, err, Unreadable, "")
	} else {
		requireRefusal(t, again, err, Unfinished, "")
		cell, openErr := localcell.New(localcell.Config{Root: r.Root})
		removeMust(t, openErr)
		checkStopped(t, cell)
	}
}
