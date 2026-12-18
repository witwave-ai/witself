//go:build linux || darwin

package trust

import (
	"os"
	"testing"
)

func makeHandoffPlatformPayload(t *testing.T, root, payload string) {
	t.Helper()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal("set private mode on handoff fixture root")
	}
	if err := os.Mkdir(payload, 0700); err != nil {
		t.Fatal("create private handoff fixture payload directory")
	}
	if privateDirectory(root, false) != nil || privateDirectory(payload, false) != nil {
		t.Fatal("handoff fixture root and payload must be caller-owned private directories")
	}
}
