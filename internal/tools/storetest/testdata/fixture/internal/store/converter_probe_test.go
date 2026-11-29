package store

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func recordConverterSibling(t *testing.T) {
	t.Helper()
	if os.Getenv("STORE_FIXTURE_SIBLINGS") == "" {
		return // plain cmd/go control
	}
	threads, err := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/children", os.Getppid()))
	if err != nil || len(threads) == 0 {
		t.Fatal("read runner threads")
	}
	var siblings []string
	for _, children := range threads {
		ids, err := os.ReadFile(children)
		if err != nil {
			if os.IsNotExist(err) {
				continue // an idle runner thread can disappear
			}
			t.Fatal("read runner children")
		}
		for _, id := range strings.Fields(string(ids)) {
			if pid, err := strconv.Atoi(id); err != nil || pid == os.Getpid() {
				continue
			}
			name, err := os.ReadFile(filepath.Join("/proc", id, "comm"))
			if err != nil {
				t.Fatal("read runner child name")
			}
			siblings = append(siblings, strings.TrimSpace(string(name)))
		}
	}
	if err := os.WriteFile(os.Getenv("STORE_FIXTURE_SIBLINGS"), []byte(strings.Join(siblings, "\n")), 0600); err != nil {
		t.Fatal("record runner child names")
	}
}
