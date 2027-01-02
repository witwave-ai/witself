package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

type updateCutAnswer string

const (
	updateCutFinal   updateCutAnswer = "final"
	updateCutRetry   updateCutAnswer = "retry"
	updateCutUnknown updateCutAnswer = "unknown"
)

type updateCutMode string

const (
	updateCutDiscover updateCutMode = "discover"
	updateCutKill     updateCutMode = "kill"
	updateCutFault    updateCutMode = "fault"
	updateCutRecover  updateCutMode = "recover"
)

type updateCutPoint struct {
	Number int
	Effect string
	After  bool
}

func (p updateCutPoint) label() string {
	when := "before"
	if p.After {
		when = "after"
	}
	return fmt.Sprintf("%02d_%s_%s", p.Number, when, p.Effect)
}

type updateCutInput struct {
	Root string
	ID   string
}

type updateCutRequest struct {
	Action string
	Input  updateCutInput
	Mode   updateCutMode
	Point  updateCutPoint
	Fault  string
}

type updateCutMessage struct {
	Point   updateCutPoint
	Reached bool
	Answer  updateCutAnswer
	Failed  bool
}

type updateCutEffect func(string, func() error) error

type updateCutAction func(context.Context, updateCutInput, updateCutEffect) (updateCutAnswer, error)

// Each carrier opens its own session in the child.
func updateCutActions() map[string]updateCutAction {
	return map[string]updateCutAction{
		"republish_entry": updateCutRepublish,
		"empty": func(context.Context, updateCutInput, updateCutEffect) (updateCutAnswer, error) {
			return updateCutFinal, nil
		},
		"unknown": func(context.Context, updateCutInput, updateCutEffect) (updateCutAnswer, error) {
			return updateCutUnknown, nil
		},
		"retry": func(context.Context, updateCutInput, updateCutEffect) (updateCutAnswer, error) {
			return updateCutRetry, nil
		},
		"wrong_exit": func(context.Context, updateCutInput, updateCutEffect) (updateCutAnswer, error) {
			os.Exit(23)
			return "", nil
		},
	}
}

// Set only by the initializer in the temporary compiler overlay.
var updateCutAttach func(updateCutEffect)

func updateCutRepublish(ctx context.Context, input updateCutInput, effect updateCutEffect) (updateCutAnswer, error) {
	if updateCutAttach == nil {
		return updateCutUnknown, errors.New("publication observer absent")
	}
	updateCutAttach(effect)
	defer updateCutAttach(nil)
	if _, err := trust.Republish(ctx, input.Root, input.ID, func(context.Context) error { return nil }); err != nil {
		return updateCutUnknown, err
	}
	return updateCutFinal, nil
}

const updateCutChildArg = "localcell-update-cut-child"

func TestUpdateCutChild(t *testing.T) {
	if !slices.Contains(os.Args, updateCutChildArg) {
		return
	}
	var req updateCutRequest
	if json.NewDecoder(os.Stdin).Decode(&req) != nil {
		t.Fatal("invalid child request")
	}
	action := updateCutActions()[req.Action]
	if action == nil {
		t.Fatal("unknown child action")
	}
	wire := os.NewFile(3, "update-cut-events")
	if wire == nil {
		t.Fatal("child event stream absent")
	}
	defer func() { _ = wire.Close() }()
	enc := json.NewEncoder(wire)
	send := func(message updateCutMessage) {
		if enc.Encode(message) != nil {
			t.Fatal("child event stream failed")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var number int
	visit := func(point updateCutPoint) error {
		send(updateCutMessage{Point: point})
		if point != req.Point {
			return nil
		}
		switch req.Mode {
		case updateCutKill:
			send(updateCutMessage{Reached: true})
			if syscall.Kill(os.Getpid(), syscall.SIGKILL) != nil {
				t.Fatal("child could not send SIGKILL")
			}
			// The effect cannot resume even if signal delivery is delayed.
			select {}
		case updateCutFault:
			send(updateCutMessage{Reached: true})
			switch req.Fault {
			case "io":
				return syscall.EIO
			case "space":
				return syscall.ENOSPC
			case "cancel":
				cancel()
				return ctx.Err()
			}
			t.Fatal("unknown injected fault")
		}
		return nil
	}
	answer, err := action(ctx, req.Input, func(name string, run func() error) error {
		number++
		point := updateCutPoint{Number: number, Effect: name}
		if err := visit(point); err != nil {
			return err
		}
		err := run()
		point.After = true
		return errors.Join(err, visit(point))
	})
	if err != nil {
		answer = updateCutUnknown
	}
	send(updateCutMessage{Answer: answer, Failed: err != nil})
}

type updateCutLab struct {
	binary, scratch string
}

func newUpdateCutLab(t *testing.T, binary string) updateCutLab {
	t.Helper()
	return updateCutLab{binary: binary, scratch: t.TempDir()}
}

func (l updateCutLab) run(t *testing.T, req updateCutRequest) ([]updateCutPoint, updateCutAnswer, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	var input bytes.Buffer
	if json.NewEncoder(&input).Encode(req) != nil {
		return nil, "", errors.New("child request could not be encoded")
	}
	wire, err := os.CreateTemp(l.scratch, "events-")
	if err != nil {
		return nil, "", errors.New("child event stream could not be created")
	}
	defer func() { _ = os.Remove(wire.Name()) }()
	defer func() { _ = wire.Close() }()
	cmd := exec.CommandContext(ctx, l.binary, "-test.run=^TestUpdateCutChild$", "--", updateCutChildArg)
	cmd.Env = []string{"WITSELF_HOME=" + l.scratch, "DSH_HOME=" + l.scratch, "GORACE=atexit_sleep_ms=0"}
	cmd.Stdin, cmd.ExtraFiles = &input, []*os.File{wire}
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return nil, "", errors.New("child deadline expired")
	}
	if _, err := wire.Seek(0, io.SeekStart); err != nil {
		return nil, "", errors.New("child event stream could not be read")
	}
	dec := json.NewDecoder(wire)
	var points []updateCutPoint
	var answer updateCutAnswer
	var reached, failed bool
	for {
		var message updateCutMessage
		if err := dec.Decode(&message); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, "", errors.New("child event stream was invalid")
		}
		switch {
		case message.Reached:
			if reached || len(points) == 0 || points[len(points)-1] != req.Point {
				return nil, "", errors.New("child claimed an unexpected cut")
			}
			reached = true
		case message.Answer != "":
			if answer != "" {
				return nil, "", errors.New("child returned multiple answers")
			}
			answer = message.Answer
			failed = message.Failed
		case message.Point.Number != 0:
			points = append(points, message.Point)
		default:
			return nil, "", errors.New("child event was empty")
		}
	}
	if req.Mode == updateCutKill {
		if !reached && runErr == nil {
			return nil, "", errors.New("cut was not reached")
		}
		var ended *exec.ExitError
		if !errors.As(runErr, &ended) || ended.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			return nil, "", errors.New("child did not die by SIGKILL")
		}
		if !reached || answer != "" || points[len(points)-1] != req.Point {
			return nil, "", errors.New("SIGKILL did not occur at the requested cut")
		}
		return points, "", nil
	}
	if runErr != nil {
		return nil, "", errors.New("child exited unsuccessfully")
	}
	if req.Mode == updateCutFault && (!reached || !failed || slices.Contains(points, updateCutPoint{req.Point.Number, req.Point.Effect, true})) {
		return nil, "", errors.New("fault was not reached and returned by the effect")
	}
	if answer != updateCutFinal && answer != updateCutRetry && answer != updateCutUnknown {
		return nil, "", errors.New("child did not return a recognized answer")
	}
	return points, answer, nil
}

func (l updateCutLab) discover(t *testing.T, req updateCutRequest) ([]updateCutPoint, updateCutAnswer, error) {
	t.Helper()
	req.Mode = updateCutDiscover
	points, answer, err := l.run(t, req)
	if err != nil {
		return nil, "", err
	}
	if len(points) == 0 {
		return nil, "", errors.New("effect list is empty")
	}
	if answer == updateCutUnknown || len(points)%2 != 0 {
		return nil, "", errors.New("effect discovery did not finish with a complete trace")
	}
	for i := 0; i < len(points); i += 2 {
		before := points[i]
		after := before
		after.After = true
		if before.After || before.Effect == "" || before.Number != i/2+1 || points[i+1] != after {
			return nil, "", errors.New("effect discovery returned out-of-order boundaries")
		}
	}
	return points, answer, nil
}

func (l updateCutLab) recover(t *testing.T, req updateCutRequest, bound int) (int, error) {
	t.Helper()
	req.Mode = updateCutRecover
	for call := 1; call <= bound; call++ {
		_, answer, err := l.run(t, req)
		if err != nil {
			return call, err
		}
		switch answer {
		case updateCutFinal:
			return call, nil
		case updateCutUnknown:
			return call, errors.New("recovery answer is unknown")
		}
	}
	return bound, errors.New("recovery exceeded its call bound")
}

// A compiler overlay marks syscall boundaries with a synchronous call around
// each actual effect. The generated source and test binary are temporary.
func buildUpdateCutBinary(t *testing.T, omitEffect string) string {
	t.Helper()
	return buildUpdateCutOverlay(t, true, []updateCutEdit{{path: "../trust/entry_unix.go", edit: func(body string) string {
		for _, site := range []struct{ call, label string }{
			{"unix.Unlinkat(root, installationEntryTemporary, 0)", "entry_clear"},
			{"unix.Symlinkat(text, root, installationEntryTemporary)", "entry_link"},
			{"unix.Renameat(root, installationEntryTemporary, root, installationEntryName)", "entry_rename"},
			{"s.dir.Sync()", "entry_directory_sync"},
		} {
			needle := "if " + site.call + " != nil {"
			if strings.Count(body, needle) != 1 {
				t.Fatalf("publication overlay requires exactly one %s", site.label)
			}
			replacement := "if updateCutObserve(" + strconv.Quote(site.label) + ", func() error { return " + site.call + " }) != nil {"
			if omitEffect == site.label {
				replacement = "if false {"
			}
			body = strings.Replace(body, needle, replacement, 1)
		}
		return body + "\nvar UpdateCutObserve func(string, func() error) error\n" +
			"func updateCutObserve(name string, run func() error) error {\n" +
			" if UpdateCutObserve != nil { return UpdateCutObserve(name, run) }; return run()\n}\n"
	}}, {path: "update_cut_linux_amd64_test.go", edit: func(body string) string {
		return body + "\nfunc init() { updateCutAttach = func(effect updateCutEffect) { trust.UpdateCutObserve = effect } }\n"
	}}})
}

// One file of the compiler overlay. An added file must not stand on disk, and
// its edit gets an empty text.
type updateCutEdit struct {
	path string
	add  bool
	edit func(string) string
}

// Two packages can have files of one name, so each output carries its number.
func buildUpdateCutOverlay(t *testing.T, race bool, edits []updateCutEdit) string {
	t.Helper()
	dir := t.TempDir()
	files := make(map[string]string)
	for number, edit := range edits {
		path, err := filepath.Abs(edit.path)
		removeMust(t, err)
		var body string
		if !edit.add {
			body = strings.ReplaceAll(string(fixtureBytes(t, path)), "\r\n", "\n")
		} else if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("the new file of the overlay stands on disk")
		}
		output := filepath.Join(dir, fmt.Sprintf("%02d_%s", number, filepath.Base(path)))
		fixtureWrite(t, output, []byte(edit.edit(body)))
		files[path] = output
	}
	raw, err := json.Marshal(map[string]any{"Replace": files})
	removeMust(t, err)
	overlay := filepath.Join(dir, "overlay.json")
	fixtureWrite(t, overlay, raw)
	binary := filepath.Join(dir, "cut.test")
	args := []string{"test", "-c", "-overlay=" + overlay, "-o", binary}
	if race {
		args = append(args, "-race")
	}
	cmd := exec.CommandContext(t.Context(), "go", append(args, ".")...)
	for _, name := range []string{"PATH", "HOME", "GOCACHE", "GOMODCACHE", "GOPATH", "TMPDIR"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	cmd.Env = append(cmd.Env, "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOMAXPROCS=4")
	if cmd.Run() != nil {
		t.Fatal("cannot build the test binary with its overlay")
	}
	return binary
}

func updateCutEntryTrace(points []updateCutPoint, pending bool) error {
	want := []string{"entry_link", "entry_rename", "entry_directory_sync"}
	if pending {
		want = append([]string{"entry_clear"}, want...)
	}
	var observed []string
	for _, point := range points {
		if !point.After {
			observed = append(observed, point.Effect)
		}
	}
	for _, effect := range want {
		if !slices.Contains(observed, effect) {
			return fmt.Errorf("publication missed %s", effect)
		}
	}
	if !slices.Equal(observed, want) {
		return errors.New("publication effects ran out of order")
	}
	return nil
}

// A final state can already be visible after the first cut. The caller can
// positively recognize it and ask for a no-op recovery in that case. Any
// recovery which still owes effects must discover a nonempty trace.
type updateCutSweep struct {
	operation, carrier string
	input              updateCutInput
	reset              func(*testing.T)
	settled            func(*testing.T) bool
	check              func(*testing.T)
	preflight          func(*testing.T) func([]updateCutPoint) error
	bound              int
}

func (l updateCutLab) sweep(t *testing.T, plan updateCutSweep) {
	t.Helper()
	first := updateCutRequest{Action: plan.operation, Input: plan.input}
	again := updateCutRequest{Action: plan.carrier, Input: plan.input}
	plan.reset(t)
	checkTrace := plan.preflight(t)
	trace, answer, err := l.discover(t, first)
	removeMust(t, err)
	if answer != updateCutFinal {
		t.Fatal("initial effect discovery did not finish")
	}
	removeMust(t, checkTrace(trace))
	plan.check(t)

	kill := func(t *testing.T, req updateCutRequest, prefix []updateCutPoint) {
		t.Helper()
		req.Mode, req.Point = updateCutKill, prefix[len(prefix)-1]
		start := time.Now()
		observed, _, err := l.run(t, req)
		removeMust(t, err)
		if !slices.Equal(observed, prefix) {
			t.Fatal("child effect prefix changed before the cut")
		}
		t.Logf("cut %s", time.Since(start))
	}
	finish := func(t *testing.T) {
		t.Helper()
		calls, err := l.recover(t, again, plan.bound)
		removeMust(t, err)
		t.Logf("recovery calls %d", calls)
		plan.check(t)
	}
	inject := func(t *testing.T, req updateCutRequest, prefix []updateCutPoint, fault string) {
		t.Helper()
		req.Mode, req.Point, req.Fault = updateCutFault, prefix[len(prefix)-1], fault
		observed, _, err := l.run(t, req)
		removeMust(t, err)
		if !slices.Equal(observed, prefix) {
			t.Fatal("child effect prefix changed before the fault")
		}
	}
	faults := []string{"io", "space", "cancel"}
	for firstIndex, point := range trace {
		t.Run(point.label(), func(t *testing.T) {
			plan.reset(t)
			kill(t, first, trace[:firstIndex+1])
			if plan.settled(t) {
				finish(t)
				return
			}
			var recoveryTraces [][]updateCutPoint
			for {
				if len(recoveryTraces) >= plan.bound {
					t.Fatal("recovery discovery exceeded its call bound")
				}
				checkTrace := plan.preflight(t)
				recovery, answer, err := l.discover(t, again)
				removeMust(t, err)
				removeMust(t, checkTrace(recovery))
				recoveryTraces = append(recoveryTraces, recovery)
				if answer == updateCutFinal {
					break
				}
			}
			plan.check(t)
			for call, recovery := range recoveryTraces {
				replay := func(t *testing.T) {
					t.Helper()
					plan.reset(t)
					kill(t, first, trace[:firstIndex+1])
					for _, expected := range recoveryTraces[:call] {
						got, answer, err := l.run(t, updateCutRequest{Action: again.Action, Input: again.Input, Mode: updateCutRecover})
						removeMust(t, err)
						if answer != updateCutRetry || !slices.Equal(got, expected) {
							t.Fatal("prior recovery call changed before the cut")
						}
					}
				}
				for index, recoveryPoint := range recovery {
					t.Run(fmt.Sprintf("recovery_%d_%s", call+1, recoveryPoint.label()), func(t *testing.T) {
						replay(t)
						kill(t, again, recovery[:index+1])
						finish(t)
					})
					if !recoveryPoint.After {
						for _, fault := range faults {
							t.Run(fmt.Sprintf("recovery_%d_%s_%s", call+1, fault, recoveryPoint.label()), func(t *testing.T) {
								replay(t)
								inject(t, again, recovery[:index+1], fault)
								finish(t)
							})
						}
					}
				}
			}
		})
		if point.After {
			continue
		}
		for _, fault := range faults {
			t.Run(fault+"_"+point.label(), func(t *testing.T) {
				plan.reset(t)
				inject(t, first, trace[:firstIndex+1], fault)
				finish(t)
			})
		}
	}
}

func runUpdateCutHandoff(t *testing.T, root, id, target string, picture func(*testing.T) updatePicture, selectSuccessor func(*testing.T, updatePicture)) {
	t.Helper()
	scratch := shortTempDir(t)
	baseline := filepath.Join(scratch, "before")
	cleanupGeneration(t, baseline)
	removeMust(t, copyUpdatePairTree(root, baseline))
	before := picture(t)
	binary := buildUpdateCutBinary(t, "")
	lab := newUpdateCutLab(t, binary)
	nostale := func(t *testing.T) bool {
		t.Helper()
		text, err := os.Readlink(filepath.Join(root, repairEntryName))
		removeMust(t, err)
		return text == target
	}
	lab.sweep(t, updateCutSweep{
		operation: "republish_entry", carrier: "republish_entry",
		input: updateCutInput{Root: root, ID: id}, bound: 1,
		reset: func(t *testing.T) {
			start := time.Now()
			processes, known := updatePictureProcesses(root)
			if !known || len(processes) != 0 {
				t.Fatal("cannot reset while installation processes are alive or unknown")
			}
			removeMust(t, removeUpdatePairTree(root))
			removeMust(t, copyUpdatePairTree(baseline, root))
			t.Logf("copy %s", time.Since(start))
		},
		settled: nostale,
		preflight: func(t *testing.T) func([]updateCutPoint) error {
			t.Helper()
			_, err := os.Readlink(filepath.Join(root, updatePictureEntryPending))
			pending := err == nil
			if !pending && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("pending entry state is unknown")
			}
			return func(points []updateCutPoint) error { return updateCutEntryTrace(points, pending) }
		},
		check: func(t *testing.T) {
			t.Helper()
			if !nostale(t) {
				t.Fatal("publication did not select the successor entry")
			}
			if _, err := os.Lstat(filepath.Join(root, updatePictureEntryPending)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("publication left its temporary entry")
			}
			start := time.Now()
			after := picture(t)
			t.Logf("picture %s", time.Since(start))
			expectUpdatePictureExcept(t, before, after, repairEntryName)
			selectSuccessor(t, after)
		},
	})
}

func TestUpdateCutHandoff(t *testing.T) {
	r, _ := removeFixture(t)
	_, advance := removeStageWithSuccessor(t, r.Root, nil)
	successor := advance()
	target, err := filepath.Rel(r.Root, successor.Host)
	removeMust(t, err)
	runUpdateCutHandoff(t, r.Root, r.InstallationID, target, func(t *testing.T) updatePicture {
		return takeUpdatePictureFiles(t, r.Root)
	}, func(t *testing.T, picture updatePicture) {
		if picture.selected != successor.Generation || !picture.projectionsAgree {
			t.Fatal("successor selection and projections disagree")
		}
	})
}

func TestUpdateCutInstalledHandoff(t *testing.T) {
	pair := newUpdatePair(t)
	t.Run("database_row", func(t *testing.T) {
		testUpdatePictureDatabaseRow(t, pair.root, pair.binaries.PostgresDir)
	})
	t.Run("database_grant", func(t *testing.T) {
		testUpdatePictureDatabaseGrant(t, pair.root, pair.binaries.PostgresDir)
	})
	old := takeUpdatePicture(t, pair.root, pair.binaries.PostgresDir)
	successor := pair.stage(t.Context(), t)
	_, receipt, err := trust.Activate(t.Context(), pair.root, successor.Name, pair.second.Clock)
	removeMust(t, err)
	target, err := filepath.Rel(pair.root, receipt.Host)
	removeMust(t, err)
	runUpdateCutHandoff(t, pair.root, pair.installationID, target, func(t *testing.T) updatePicture {
		return takeUpdatePicture(t, pair.root, pair.binaries.PostgresDir)
	}, func(t *testing.T, picture updatePicture) {
		expectUpdatePictureSelected(t, old, picture, successor.Name)
	})
}

func TestUpdateCutRefusals(t *testing.T) {
	self, err := os.Executable()
	removeMust(t, err)
	lab := newUpdateCutLab(t, self)
	for _, row := range []struct {
		name, action, want string
		mode               updateCutMode
	}{
		{"empty", "empty", "effect list is empty", updateCutDiscover},
		{"unreached", "empty", "cut was not reached", updateCutKill},
		{"wrong_exit", "wrong_exit", "child did not die by SIGKILL", updateCutKill},
		{"unknown", "unknown", "recovery answer is unknown", updateCutRecover},
		{"bound", "retry", "recovery exceeded its call bound", updateCutRecover},
	} {
		t.Run(row.name, func(t *testing.T) {
			req := updateCutRequest{Action: row.action, Mode: row.mode, Point: updateCutPoint{Number: 1, Effect: "unreachable"}}
			var err error
			switch row.mode {
			case updateCutDiscover:
				_, _, err = lab.discover(t, req)
			case updateCutRecover:
				var calls int
				calls, err = lab.recover(t, req, 2)
				if row.name == "bound" && calls != 2 || row.name == "unknown" && calls != 1 {
					t.Fatal("recovery counted the wrong number of calls")
				}
			default:
				_, _, err = lab.run(t, req)
			}
			if err == nil || err.Error() != row.want {
				t.Fatalf("expected %q", row.want)
			}
		})
	}
}

func TestUpdateCutRecoveryReversal(t *testing.T) {
	original := newUpdateCutLab(t, buildUpdateCutBinary(t, ""))
	for _, row := range []struct{ name, omit string }{
		{"missing_sync", "entry_directory_sync"},
		{"missing_step", "entry_clear"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := removeFixture(t)
			_, advance := removeStageWithSuccessor(t, r.Root, nil)
			advance()
			req := updateCutRequest{
				Action: "republish_entry", Input: updateCutInput{Root: r.Root, ID: r.InstallationID},
				Mode: updateCutKill, Point: updateCutPoint{Number: 1, Effect: "entry_link", After: true},
			}
			_, _, err := original.run(t, req)
			removeMust(t, err)
			if _, err := os.Readlink(filepath.Join(r.Root, updatePictureEntryPending)); err != nil {
				t.Fatal("temporary entry missing at the first cut")
			}
			mutant := newUpdateCutLab(t, buildUpdateCutBinary(t, row.omit))
			req.Mode = updateCutRecover
			points, _, err := mutant.run(t, req)
			removeMust(t, err)
			want := "publication missed " + row.omit
			if err := updateCutEntryTrace(points, true); err == nil || err.Error() != want {
				t.Fatalf("expected %q", want)
			}
		})
	}
}
