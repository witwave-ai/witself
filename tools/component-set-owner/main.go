// Command component-set-owner prepares, rehearses and publishes a signed Linux component set.
package main

import (
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	command   = "component-set-owner"
	builder   = "component-release"
	ceremony  = "trust-ceremony"
	pkg       = "github.com/witwave-ai/witself/tools/"
	maxOutput = 8 << 20
)

var (
	tagPattern    = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

type programs struct {
	run    func(context.Context, string, string, ...string) ([]byte, int)
	clock  func() time.Time
	roots  func() ([]trust.PublicKey, error)
	record func(string) (*debug.BuildInfo, error)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	p := programs{outside, time.Now, trust.CheckedProductionRoots, buildinfo.ReadFile}
	err := p.execute(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// Returning an error from Write alone can leave a child blocked on another pipe.
type boundedOutput struct {
	data   []byte
	cancel context.CancelFunc
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) > maxOutput-len(b.data) {
		b.cancel()
		return 0, io.ErrShortWrite
	}
	b.data = append(b.data, p...)
	return len(p), nil
}

const (
	didNotStart = -1
	stopped     = -2
)

func outside(ctx context.Context, dir, name string, args ...string) ([]byte, int) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	out := boundedOutput{cancel: cancel}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	cmd.Stdout = &out
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = []string{}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "GIT_") || strings.HasPrefix(key, "COSIGN_") || strings.HasPrefix(key, "SIGSTORE_") || strings.HasPrefix(key, "TUF_") {
			continue
		}
		switch key {
		case "GH_HOST", "GH_REPO", "GH_DEBUG", "GH_FORCE_TTY", "CLICOLOR_FORCE":
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, stopped
	}
	if err != nil {
		if cmd.ProcessState == nil {
			return nil, didNotStart
		}
		if status := cmd.ProcessState.ExitCode(); status > 0 {
			return nil, status
		}
		return nil, stopped
	}
	return out.data, 0
}

type options struct {
	action, dir, tag, commit, clone, root, release, delegation, signature, publish, result string
	rotations                                                                              []string
}

func parse(args []string) (options, error) {
	var o options
	if len(args) == 0 {
		return o, fmt.Errorf("arguments: choose prepare, rehearse or finish")
	}
	o.action = args[0]
	flags := map[string]*string{"--dir": &o.dir, "--tag": &o.tag}
	switch o.action {
	case "prepare":
		flags["--commit"], flags["--clone"], flags["--root"], flags["--release-key"], flags["--delegation"] = &o.commit, &o.clone, &o.root, &o.release, &o.delegation
	case "rehearse":
		flags["--result"] = &o.result
	case "finish":
		flags["--signature"], flags["--publish"], flags["--result"] = &o.signature, &o.publish, &o.result
	default:
		return o, fmt.Errorf("arguments: replace %q with prepare, rehearse or finish", o.action)
	}
	modes := 0
	for i := 1; i < len(args); i += 2 {
		flag := args[i]
		if i+1 >= len(args) {
			return o, fmt.Errorf("arguments: supply a value for %q", flag)
		}
		v := args[i+1]
		if flag == "--rotation" && o.action == "prepare" {
			o.rotations = append(o.rotations, "")
			flags[flag] = &o.rotations[len(o.rotations)-1]
		}
		dst := flags[flag]
		if dst == nil || *dst != "" || flag == "--publish" && v == "" {
			return o, fmt.Errorf("arguments: check spelling, value and repetitions of %q", flag)
		}
		switch flag {
		case "--commit":
			if !commitPattern.MatchString(v) {
				return o, fmt.Errorf("arguments: supply 40 lowercase hex digits for --commit")
			}
		case "--tag":
			if !tagPattern.MatchString(v) {
				return o, fmt.Errorf("arguments: supply --tag vX.Y.Z without leading zeros")
			}
		case "--publish": // Checked against the reconstructed document after preflight.
		default:
			if !filepath.IsAbs(v) || filepath.Clean(v) != v || strings.ContainsAny(v, "\x00\r\n") {
				return o, fmt.Errorf("arguments: give %s a full path that begins with / and has no final slash, // or %s", flag, "..")
			}
		}
		if flag == "--publish" || flag == "--signature" || flag == "--result" {
			modes++
		}
		*dst = v
	}
	for name, dst := range flags {
		if *dst == "" && (o.action == "prepare" || name == "--dir" || name == "--tag") {
			return o, fmt.Errorf("arguments: supply %s", name)
		}
	}
	if o.action == "finish" && modes != 1 {
		return o, fmt.Errorf("arguments: choose exactly one of --signature, --publish or --result")
	}
	if stat, err := os.Stat(o.dir); err != nil || !stat.IsDir() {
		return o, fmt.Errorf("arguments: create directory %s first", quote(o.dir))
	}
	return o, nil
}

type owner struct {
	options
	programs
	ctx                        context.Context
	out                        io.Writer
	now                        time.Time
	work, bin, exe, inputs     string
	signed, fromRelease        bool
	signedRaw, verifiedRelease []byte
	chain                      authority
	assets                     map[string]asset
	files, archives            []string
	doc                        trust.ComponentSet
	raw                        []byte
}

func (p programs) execute(ctx context.Context, args []string, out io.Writer) error {
	o, err := parse(args)
	if err != nil {
		return err
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return fmt.Errorf("platform: run %s on macOS or Linux", command)
	}
	w := &owner{options: o, programs: p, ctx: ctx, out: out, now: p.clock().UTC().Truncate(time.Second), work: filepath.Join(o.dir, o.tag)}
	if err = w.checkPrograms(); err != nil {
		return err
	}
	if err = w.prepare(); err != nil {
		return err
	}
	switch w.action {
	case "prepare":
		if w.signed {
			w.nextPublish()
		} else {
			w.next("rehearse", "")
		}
	case "rehearse":
		return w.rehearse()
	case "finish":
		return w.finish()
	}
	return nil
}

func (w *owner) checkPrograms() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("tools: run %s from a directory with both companion programs", command)
	}
	w.exe = exe
	w.bin = filepath.Dir(exe)
	var revision string
	for _, name := range []string{command, ceremony, builder} {
		path := filepath.Join(w.bin, name)
		if name == command {
			path = exe
		}
		info, err := w.record(path)
		if name != command && errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("tools: %s is not in %s; put it there or start %s by its real path instead of a link", name, quote(w.bin), command)
		}
		var rev, modified string
		if err == nil && info != nil && info.Path == pkg+name {
			for _, s := range info.Settings {
				switch s.Key {
				case "vcs.revision":
					rev = s.Value
				case "vcs.modified":
					modified = s.Value
				}
			}
		}
		if !commitPattern.MatchString(rev) || modified != "false" {
			return fmt.Errorf("tools: rebuild %s in a clean checkout with VCS information", name)
		}
		switch name {
		case command:
			revision = rev
		case ceremony:
			if rev != revision {
				return fmt.Errorf("tools: build %s and %s together at the same revision", command, ceremony)
			}
		case builder:
			if w.action != "prepare" {
				data, err := read(filepath.Join(w.work, "inputs", "commit"), 40)
				if err != nil {
					return fmt.Errorf("not_prepared: run prepare to create %s or restore the original if missing (%w)", quote(w.path("inputs", "commit")), err)
				}
				if !commitPattern.Match(data) {
					return fmt.Errorf("not_prepared: restore the original %s for %s", quote(w.path("inputs", "commit")), w.tag)
				}
				w.commit = string(data)
			}
			if rev != w.commit {
				return fmt.Errorf("tools: build %s at %s", builder, w.commit)
			}
		}
	}
	_, _ = fmt.Fprintln(w.out, "owner and ceremony revision:", revision)
	return nil
}

func quote(s string) string {
	s = strings.NewReplacer("\n", `\n`, "\r", `\r`).Replace(s)
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func (w *owner) invocation(action, extra string) string {
	return fmt.Sprintf("%s %s --dir %s --tag %s%s", quote(w.exe), action, quote(w.dir), w.tag, extra)
}

func (w *owner) next(action, extra string) {
	_, _ = fmt.Fprintln(w.out, "next:", w.invocation(action, extra))
}

func stoppedError(name string) error {
	return fmt.Errorf("outside_program: %s was stopped; run the same command again", name)
}

// Only a child that actually exited can report a failed check.
type exitError struct{ error }

func onExit(err, failure error) error {
	if _, ok := err.(exitError); ok {
		return failure
	}
	return err
}

func (w *owner) call(dir, name string, args ...string) ([]byte, error) {
	data, status := w.run(w.ctx, dir, name, args...)
	switch {
	case status == 0:
		return data, nil
	case status == didNotStart:
		if name == filepath.Join(w.bin, builder) || name == filepath.Join(w.bin, ceremony) {
			return nil, fmt.Errorf("outside_program: %s did not start; check that it is installed and executable in %s", filepath.Base(name), quote(w.bin))
		}
		return nil, fmt.Errorf("outside_program: %s did not start; check that it is installed and on PATH", filepath.Base(name))
	case status < 0:
		return nil, stoppedError(filepath.Base(name))
	default:
		return nil, exitError{fmt.Errorf("outside_program: %s %s exited %d, check its diagnostics and retry", filepath.Base(name), args[0], status)}
	}
}
