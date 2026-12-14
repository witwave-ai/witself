package lockfile

import (
	"context"
	"testing"
)

type guardTestLock struct {
	checks   int
	releases int
}

func (l *guardTestLock) revalidate() error {
	l.checks++
	return nil
}

func (l *guardTestLock) release() error {
	l.releases++
	return ErrUnsafe
}

func TestGuardLifetime(t *testing.T) {
	ctx := context.Background()
	var nilGuard *Guard
	for _, guard := range []*Guard{nilGuard, {}} {
		if guard.Revalidate(ctx) != ErrUnsafe || guard.Close() != nil {
			t.Fatal("an empty guard admitted work or failed close")
		}
	}

	lock := &guardTestLock{}
	guard := Guard{state: &guardState{lock: lock}}
	copyOfGuard := guard
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got := copyOfGuard.Revalidate(canceled); got != context.Canceled || lock.checks != 0 {
		t.Fatal("canceled revalidation inspected the held lock")
	}
	if got := guard.Revalidate(ctx); got != nil || lock.checks != 1 {
		t.Fatal("live guard did not revalidate once")
	}
	if got := copyOfGuard.Close(); got != ErrUnsafe {
		t.Fatal("first Close did not report release failure")
	}
	if guard.Close() != nil || lock.releases != 1 {
		t.Fatal("copied guard did not share exactly one release")
	}
	if got := guard.Revalidate(ctx); got != ErrUnsafe || lock.checks != 1 {
		t.Fatal("closed guard admitted work or revalidated a released lock")
	}
}
