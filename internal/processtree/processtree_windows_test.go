package processtree

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// This test binary stands in for every program here, and the first two names say what it does then.
const (
	programEnv  = "PROCESSTREE_TEST_PROGRAM"
	taskkillEnv = "PROCESSTREE_TEST_TASKKILL"
	folderEnv   = "PROCESSTREE_TEST_FOLDER"
)

func TestMain(m *testing.M) {
	task := os.Getenv(programEnv)
	if len(os.Args) > 1 && os.Args[1] == "/T" {
		task = os.Getenv(taskkillEnv)
	}
	switch task {
	case "":
		os.Exit(m.Run())
	case "fail":
		os.Exit(1)
	case "stay":
		folder := os.Getenv(folderEnv)
		_ = os.WriteFile(filepath.Join(folder, "started"), nil, 0o600)
		appears(filepath.Join(folder, "release"), time.Minute)
	case "start a child":
		_ = program("stay").Run()
	}
	os.Exit(0)
}

func program(task string) *exec.Cmd {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), programEnv+"="+task)
	cmd.Stdout = os.Stdout
	return cmd
}

func appears(path string, wait time.Duration) bool {
	for deadline := time.Now().Add(wait); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}
	return false
}

func TestCommandContextEndsWhatTheProgramStarted(t *testing.T) {
	folder := t.TempDir()
	t.Setenv(folderEnv, folder)
	t.Setenv(programEnv, "start a child")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := CommandContext(ctx, os.Args[0])
	cmd.Stdout = new(bytes.Buffer) // the child holds the other end, so Run ends only after it
	ended := make(chan error, 1)
	go func() { ended <- cmd.Run() }()
	if !appears(filepath.Join(folder, "started"), 30*time.Second) {
		t.Error("the child did not start")
	}
	cancel()
	select {
	case err := <-ended:
		if err == nil {
			t.Error("the stopped program ended without an error")
		}
		ended <- nil
	case <-time.After(20 * time.Second):
		t.Error("the child still runs after the stop")
	}
	if err := os.WriteFile(filepath.Join(folder, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	<-ended
}

func TestEndTreeWithoutTaskkill(t *testing.T) {
	for _, taskkill := range []string{"fail", "stay"} {
		t.Run(taskkill, func(t *testing.T) {
			folder := t.TempDir()
			t.Setenv(folderEnv, folder)
			t.Setenv(taskkillEnv, taskkill)
			cmd := program("stay")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			ended := make(chan error, 1)
			go func() {
				if err := endTree(cmd.Process, os.Args[0], 200*time.Millisecond); err != nil {
					t.Errorf("end the program: %v", err)
				}
				ended <- cmd.Wait()
			}()
			select {
			case err := <-ended:
				var exit *exec.ExitError
				if !errors.As(err, &exit) {
					t.Errorf("the program ended with %v, want a stop", err)
				}
				ended <- nil
			case <-time.After(10 * time.Second):
				t.Error("the program still runs")
			}
			if err := os.WriteFile(filepath.Join(folder, "release"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			<-ended
		})
	}
}
