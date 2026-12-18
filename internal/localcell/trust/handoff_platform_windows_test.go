//go:build windows

package trust

import (
	"errors"
	"os"
	"testing"
)

func makeHandoffPlatformPayload(t *testing.T, _, payload string) {
	t.Helper()
	if _, err := os.Lstat(payload); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("handoff fixture payload directory must start absent")
	}
	created, err := newWindowsPrivateRecordOps(payload, true, nil)
	if err != nil {
		t.Fatal("create handoff fixture payload with the Windows private record adapter")
	}
	if err := created.close(); err != nil {
		t.Fatal("close creating Windows private record adapter")
	}

	ops, err := newPrivateRecordOps(payload, false)
	if err != nil {
		t.Fatal("reopen handoff fixture payload with the Windows private record adapter")
	}
	calls := 0
	transactionErr := withPrivateRecordTransaction(ops, ".handoff.lock", func() error {
		calls++
		return nil
	})
	if err := ops.close(); err != nil {
		t.Fatal("close reopened Windows private record adapter")
	}
	if transactionErr != nil || calls != 1 {
		t.Fatal("Windows handoff fixture must admit exactly one private transaction callback")
	}
}
