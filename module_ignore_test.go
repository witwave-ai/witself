package witself

import (
	"os"
	"strings"
	"testing"
)

// The pattern ./... walks every directory the module does not ignore. A
// Worker's node_modules is rewritten by its npm install, and a package walk
// that runs beside one fails on a directory that has just vanished. The
// directive keeps every go command out of all of them.
func TestModuleIgnoresNodeModules(t *testing.T) {
	data, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal("cannot read the module file")
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "ignore node_modules" {
			return
		}
	}
	t.Fatal("go.mod must ignore node_modules at every depth")
}
