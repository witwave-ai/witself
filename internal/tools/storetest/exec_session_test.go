//go:build linux || darwin

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	jobPackage = "./internal/jobcontrol"
	jobImport  = "example.com/storefixture/internal/jobcontrol"
)

func TestExecInheritsWorkerGroupAndSession(t *testing.T) {
	const fatal = "routed worker did not inherit the plain worker's process group and session"
	anchor, _ := startJobObserver(t, fatal)
	f := newJobFixture(t, "identity")
	path := filepath.Join(t.TempDir(), "identity")
	f.env = append(f.env, "STORE_FIXTURE_JOB_RECEIPT="+path)
	type identity struct{ group, session int }
	var arms []identity
	for _, routed := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), processLimit)
		cmd := f.command(ctx, routed, jobPackage, f2TimeoutFlag)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: anchor}
		output, err := cmd.CombinedOutput()
		cancel()
		if !completedProcess(output, err).packageStatus(0, jobImport) {
			t.Fatal(fatal)
		}
		var id identity
		if _, err := fmt.Sscan(string(readProcessFile(t, path, fatal)), &id.group, &id.session); err != nil ||
			id.group != anchor || id.session <= 0 || os.Remove(path) != nil {
			t.Fatal(fatal)
		}
		arms = append(arms, id)
		f.checkScratch(t, fatal)
	}
	if arms[0] != arms[1] {
		t.Fatal(fatal)
	}
}

func TestExecWorkerGroupSignalReachesParentGroup(t *testing.T) {
	const fatal = "routed worker's group signal did not reach the observer reached by plain go test"
	anchor, observed := startJobObserver(t, fatal)
	f := newJobFixture(t, "signal")
	f.env = append(f.env, "STORE_FIXTURE_JOB_GROUP="+strconv.Itoa(anchor))
	for i, routed := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), processLimit)
		cmd := f.command(ctx, routed, jobPackage, f2TimeoutFlag)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: anchor}
		output, err := cmd.CombinedOutput()
		cancel()
		if !completedProcess(output, err).packageStatus(0, jobImport) {
			t.Fatal(fatal)
		}
		awaitHostile(t, f2Delay, func() bool {
			data, err := os.ReadFile(observed)
			return err == nil && string(data) == strings.Repeat("signal\n", i+1)
		}, fatal)
		f.checkScratch(t, fatal)
	}
}

func newJobFixture(t *testing.T, mode string) *processFixture {
	t.Helper()
	f := newProcessFixture(t)
	f.route = jobImport
	f.env = append(f.env, "STORE_FIXTURE_JOB_CONTROL="+mode)
	return f
}

func startJobObserver(t *testing.T, fatal string) (int, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(fatal)
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), processLimit)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestFixtureJobObserver$")
	cmd.Env = append(cmd.Environ(), "STORE_FIXTURE_JOB_OBSERVER="+dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(fatal)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	awaitHostile(t, f2Delay, func() bool {
		_, err := os.Stat(filepath.Join(dir, "ready"))
		return err == nil
	}, fatal)
	return cmd.Process.Pid, filepath.Join(dir, "observed")
}

func TestFixtureJobObserver(t *testing.T) {
	dir := os.Getenv("STORE_FIXTURE_JOB_OBSERVER")
	if dir == "" {
		return
	}
	notices := make(chan os.Signal, 1)
	signal.Notify(notices, syscall.SIGUSR1)
	defer signal.Stop(notices)
	file, err := os.OpenFile(filepath.Join(dir, "observed"), os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		t.Fatal("fixture observer could not open its signal receipt")
	}
	defer func() { _ = file.Close() }()
	if os.WriteFile(filepath.Join(dir, "ready"), nil, 0600) != nil {
		t.Fatal("fixture observer could not publish readiness")
	}
	deadline := time.NewTimer(processLimit)
	defer deadline.Stop()
	for range 2 {
		select {
		case <-notices:
			if _, err := fmt.Fprintln(file, "signal"); err != nil {
				t.Fatal("fixture observer could not record a signal")
			}
		case <-deadline.C:
			t.Fatal("fixture observer did not receive two signals")
		}
	}
	// The observer is also the identity row's process-group anchor.
	<-deadline.C
}
