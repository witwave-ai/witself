package memorycurator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const (
	plannerStopAtEnv     = "CURATOR_TEST_STOP_AT"
	plannerStopFolderEnv = "CURATOR_TEST_STOP_FOLDER"
)

// With these two variables this test binary is a client that stays at one of its commands.
func init() {
	if len(os.Args) < 2 || os.Args[1] == "" || os.Args[1] != os.Getenv(plannerStopAtEnv) {
		return
	}
	folder := os.Getenv(plannerStopFolderEnv)
	_ = os.WriteFile(filepath.Join(folder, "started"), nil, 0o600)
	if plannerFileAppears(filepath.Join(folder, "release"), time.Minute) {
		_ = os.WriteFile(filepath.Join(folder, "ran on"), nil, 0o600)
	}
	os.Exit(0)
}

func plannerFileAppears(path string, wait time.Duration) bool {
	for deadline := time.Now().Add(wait); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}
	return false
}

func TestStoppedPlannerEndsTheRealProgram(t *testing.T) {
	client := installedClient(t)
	for _, test := range []struct {
		name, stopAt string
		run          func(ctx context.Context, native NativePlanner) error
	}{
		{"command planner", "--plan", func(ctx context.Context, native NativePlanner) error {
			_, err := CommandPlanner{Path: native.Path, Args: []string{"--plan"}, Env: native.Env}.Plan(ctx, testPlannerEnvelope())
			return err
		}},
		{"native probe", "--version", func(ctx context.Context, native NativePlanner) error {
			_, err := native.Probe(ctx)
			return err
		}},
		{"native planner", "--print", func(ctx context.Context, native NativePlanner) error {
			_, err := native.Plan(ctx, nativeTestEnvelope())
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			folder, scratch := t.TempDir(), t.TempDir()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ended := make(chan error, 1)
			go func() {
				ended <- test.run(ctx, NativePlanner{
					Provider: ProviderClaudeCode, Path: client, TempDir: scratch,
					Env: []string{
						"NATIVE_TEST_PROVIDER=" + string(ProviderClaudeCode),
						plannerStopAtEnv + "=" + test.stopAt, plannerStopFolderEnv + "=" + folder,
					},
				})
			}()
			if !plannerFileAppears(filepath.Join(folder, "started"), 30*time.Second) {
				t.Error("the client did not start")
			}
			cancel()
			select {
			case err := <-ended:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("the stopped planner ended with %v, want %v", err, context.Canceled)
				}
				if left, err := os.ReadDir(scratch); err != nil || len(left) != 0 {
					t.Errorf("the scratch folder still holds %v, %v", left, err)
				}
				ended <- nil
			case <-time.After(20 * time.Second):
				t.Error("the planner still waits after the stop")
			}
			if err := os.WriteFile(filepath.Join(folder, "release"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if plannerFileAppears(filepath.Join(folder, "ran on"), time.Second) {
				t.Error("the real program ran on after the stop")
			}
			<-ended
		})
	}
}
