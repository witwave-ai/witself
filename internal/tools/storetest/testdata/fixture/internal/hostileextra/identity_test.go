package hostileextra

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(*testing.M) {
	wd, err := os.Getwd()
	if err != nil {
		os.Exit(4)
	}
	wd, err = filepath.EvalSymlinks(wd)
	if err != nil {
		os.Exit(4)
	}
	values := []string{fmt.Sprint(os.Getpid()), wd, os.Getenv("PWD"), os.Getenv("GOCOVERDIR")}
	values = append(values, os.Args...)
	filename := filepath.Join(os.Getenv("STORE_FIXTURE_COORD"), "identity-after")
	if os.WriteFile(filename, []byte(strings.Join(values, "\n")+"\n"), 0600) != nil {
		os.Exit(4)
	}
	os.Exit(3)
}

func TestUnrouted(t *testing.T) {
	if !coverageSentinel() {
		t.Fatal("fixture could not cover its sentinel")
	}
}
