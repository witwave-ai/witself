package local

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestDeleteJunctions(t *testing.T) {
	for _, rel := range []string{"realms", "realms/default", "realms/default/agents"} {
		t.Run(rel, func(t *testing.T) {
			home := configTestHome(t)
			signInCheck(t, SaveLocalSignIn("test", signInTestAccount(), signInOperator, signInAgent))
			dir := filepath.Join(home, "tokens", "accounts", "test", rel)
			moved := filepath.Join(home, "moved")
			signInCheck(t, os.Rename(dir, moved))
			cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", dir, moved)
			signInCheck(t, cmd.Run())
			checkDeleteRefusal(t, home, ErrTokenFolderUnsafe, "")
		})
	}
}
