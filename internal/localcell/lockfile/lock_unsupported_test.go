//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package lockfile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUnsupportedStableLock(t *testing.T) {
	live := context.Background()
	canceled, cancel := context.WithCancel(live)
	cancel()
	expired, cancelExpired := context.WithDeadline(live, time.Time{})
	defer cancelExpired()

	contexts := []struct {
		name string
		ctx  context.Context
		want error
	}{
		{name: "live", ctx: live, want: ErrUnsafe},
		{name: "canceled", ctx: canceled, want: context.Canceled},
		{name: "expired", ctx: expired, want: context.DeadlineExceeded},
	}
	operations := []struct {
		name    string
		acquire func(context.Context, string, string) (*Guard, error)
	}{
		{name: "existing-only", acquire: AcquireExisting},
		{name: "first-use", acquire: AcquireFirstUse},
	}

	dir := t.TempDir()
	const name = "stable.lock"
	const contents = "existing lock fixture\n"
	path := filepath.Join(dir, name)
	fixtures := []struct {
		name   string
		exists bool
	}{
		{name: "missing"},
		{name: "existing", exists: true},
	}
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			var before os.FileInfo
			if fixture.exists {
				if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
					t.Fatal(err)
				}
				var err error
				before, err = os.Lstat(path)
				if err != nil {
					t.Fatal(err)
				}
				if !before.Mode().IsRegular() {
					t.Fatal("fixture is not a regular file")
				}
			}
			for _, operation := range operations {
				for _, row := range contexts {
					t.Run(operation.name+"/"+row.name, func(t *testing.T) {
						guard, err := operation.acquire(row.ctx, dir, name)
						if guard != nil || err != row.want {
							t.Errorf("acquire returned nil guard = %t and error %v, want nil guard and exact error %v", guard == nil, err, row.want)
						}

						after, err := os.Lstat(path)
						if !fixture.exists {
							if !errors.Is(err, os.ErrNotExist) {
								t.Errorf("missing lock entry changed: lstat error = %v", err)
							}
							return
						}
						if err != nil {
							t.Fatal(err)
						}
						if !after.Mode().IsRegular() || !os.SameFile(before, after) {
							t.Fatal("existing lock fixture changed identity")
						}
						got, err := os.ReadFile(path)
						if err != nil {
							t.Fatal(err)
						}
						if string(got) != contents {
							t.Error("existing lock fixture changed contents")
						}
					})
				}
			}
		})
	}
}
