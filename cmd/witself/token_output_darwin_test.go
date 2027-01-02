package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The access list of a folder can allow new files without new folders, and the
// other way round.
func TestTokenOutputInFolderWithAccessList(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a closed folder")
	}
	for right, allowed := range map[string]bool{"add_file": true, "add_subdirectory": false} {
		t.Run(right, func(t *testing.T) {
			s := newTokenOutputServer(t)
			dir := t.TempDir()
			liMust(t, os.Chmod(dir, 0o500))
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			if said, err := exec.Command("/bin/chmod", "+a", "everyone allow "+right, dir).CombinedOutput(); err != nil {
				t.Fatalf("set the access list: %v: %s", err, said)
			}
			out := filepath.Join(dir, "out")
			stdout, _, code := s.run(t, "auth login", out)
			if allowed {
				if code != 0 || stdout != "" {
					t.Fatalf("exit %d and stdout of %d bytes", code, len(stdout))
				}
				checkOutputToken(t, out, accountCreateTestOperatorToken)
			} else if code != 1 || stdout != "" || s.requests.Load() != 0 {
				t.Errorf("exit %d, stdout of %d bytes, %d requests, want a refusal before the request", code, len(stdout), s.requests.Load())
			}
		})
	}
}
