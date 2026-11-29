package store

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type invocation struct {
	Arguments []string
	CoverDir  string
	Started   time.Time
}

func testArg(name string) (string, bool) {
	for i, arg := range os.Args[1:] {
		if value, ok := strings.CutPrefix(arg, name+"="); ok {
			return value, true
		}
		if arg == name {
			if i+2 < len(os.Args) {
				return os.Args[i+2], true
			}
			return "", true
		}
	}
	return "", false
}

func invocationRole() string {
	if _, ok := testArg("-test.list"); ok {
		return "list"
	}
	if run, _ := testArg("-test.run"); run == "^$" {
		return "denominator"
	}
	return "worker"
}

func recordInvocation(dir, role string) {
	data, err := json.Marshal(invocation{
		Arguments: os.Args[1:], CoverDir: os.Getenv("GOCOVERDIR"), Started: time.Now(),
	})
	if err != nil {
		os.Exit(3)
	}
	file, err := os.OpenFile(filepath.Join(dir, role+".json"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		os.Exit(3)
	}
	_, writeErr := file.Write(append(data, '\n'))
	if closeErr := file.Close(); writeErr != nil || closeErr != nil {
		os.Exit(3)
	}
}

func snapshotProfile(dst string) {
	profile, _ := testArg("-test.coverprofile")
	content, err := os.ReadFile(profile)
	if err != nil || os.WriteFile(dst, content, 0600) != nil {
		os.Exit(3)
	}
}

var counter int

func makeRace() {
	var done sync.WaitGroup
	done.Add(2)
	for range 2 {
		go func() {
			defer done.Done()
			counter++
		}()
	}
	done.Wait()
}

func TestMain(m *testing.M) {
	if os.Getenv("STORE_FIXTURE_CHILD") == "1" {
		if childOnly() != 2 {
			os.Exit(3)
		}
		os.Exit(0)
	}
	role := invocationRole()
	if dir := os.Getenv("STORE_FIXTURE_INVOCATIONS"); dir != "" {
		recordInvocation(dir, role)
	}

	scenario := os.Getenv("STORE_FIXTURE_SCENARIO")
	if role == "list" && scenario == "list-exit" {
		os.Exit(1)
	}
	if role == "list" && scenario == "list-banner" {
		fmt.Println("fixture private banner")
	}
	switch {
	case role == "list" && scenario == "f2-list-panic":
		panic("fixture list bootstrap panic")
	case role == "denominator" && scenario == "f2-denominator-panic":
		panic("fixture denominator bootstrap panic")
	case role == "list" && scenario == "f2-large-list":
		_, _ = fmt.Fprint(os.Stdout, strings.Repeat("A", (1<<20)+1))
		os.Exit(0)
	case role == "list" && scenario == "f2-bootstrap-head-tail":
		_, _ = fmt.Fprint(os.Stdout, "\x16fixture bootstrap head\n", strings.Repeat("M", 100<<10),
			"\n\x16fixture bootstrap tail\n")
		_, _ = fmt.Fprintln(os.Stderr, "fixture bootstrap stderr")
		os.Exit(3)
	case role == "list" && scenario == "f3-bootstrap-no-newline":
		_, _ = fmt.Fprint(os.Stdout, "fixture unterminated bootstrap output")
		os.Exit(4)
	case role == "list" && scenario == "f3-list-stderr":
		_, _ = fmt.Fprintln(os.Stderr, "fixture list stderr notice")
	}
	if role == "list" && scenario == "list-slow" {
		time.Sleep(350 * time.Millisecond)
	}
	if role == "worker" {
		switch scenario {
		case "early":
			os.Exit(0)
		case "race-before":
			makeRace()
		}
	}

	stdout := os.Stdout
	if role == "worker" && (scenario == "missing-cover-fail" || scenario == "missing-cover-pass") {
		quiet, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			os.Exit(3)
		}
		os.Stdout = quiet
	}
	status := m.Run()
	if os.Stdout != stdout {
		_ = os.Stdout.Close()
		os.Stdout = stdout
	}
	if role == "worker" {
		if scenario == "race-after" {
			makeRace()
		}
		if scenario == "unterminated-tail" {
			fmt.Print("fixture unterminated tail")
		}
		if scenario == "second-coverage-line" {
			fmt.Println("coverage: 1.0% of statements")
		}
		if scenario == "missing-cover-fail" {
			os.Exit(23)
		}
		if scenario == "printed-race" {
			fmt.Println("WARNING: DATA RACE")
		}
		if dst := os.Getenv("STORE_FIXTURE_PROFILE"); dst != "" {
			snapshotProfile(dst)
		}
	}
	os.Exit(status)
}

func TestAlpha(t *testing.T) {
	switch os.Getenv("STORE_FIXTURE_SCENARIO") {
	case "f2-converter-process":
		recordConverterSibling(t)
	}
	if parentOnly() != 1 {
		t.Fatal("fixture parent failed")
	}
	t.Log("fixture passing output")
	if os.Getenv("STORE_FIXTURE_SCENARIO") == "child-cover" {
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "STORE_FIXTURE_CHILD=1")
		if err := cmd.Run(); err != nil {
			t.Fatal("fixture coverage child failed")
		}
	}
	t.Run("child", func(t *testing.T) {
		if os.Getenv("STORE_FIXTURE_SCENARIO") == "child-fail" {
			t.Fatal("fixture child failed")
		}
	})
}

func TestBravo(t *testing.T) {
	switch os.Getenv("STORE_FIXTURE_SCENARIO") {
	case "panic":
		panic("fixture panic")
	case "timeout":
		time.Sleep(8 * time.Second)
	}
}

func TestDelta(t *testing.T) {
	t.Skip("NOT RUN fixture_optional")
}

func TestEcho(t *testing.T) {
	t.Skip("fixture private skip")
}

func BenchmarkUnselected(_ *testing.B) {
	panic("fixture benchmark unexpectedly ran")
}
