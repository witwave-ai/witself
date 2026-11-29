//go:build !windows

package hostile

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func streamF3BeforeRun() {
	if preflight() {
		return
	}
	switch os.Getenv("STORE_FIXTURE_SCENARIO") {
	case "f3-replay":
		fmt.Println("fixture replay has begun")
	case "f3-close-prefix":
		fmt.Println(strings.Repeat("p", 64<<10))
	}
}

func writeAcrossExit(t *testing.T) {
	t.Helper()
	pause, err := time.ParseDuration(os.Getenv("STORE_FIXTURE_WORK_PAUSE"))
	if err != nil || pause <= 0 {
		t.Fatal("fixture did not have a worker pause")
	}
	startPipeHolder(t)
	write(t, "pause-start", "started")
	f2WriteOutput(t, 24)
	write(t, "pause-written", "written")
	time.Sleep(pause)
}

func writeReplayOutput(t *testing.T) {
	t.Helper()
	receipt(t)
	block := f2Output(64)
	for range 300 * 1024 / 64 {
		if _, err := io.WriteString(os.Stdout, block); err != nil {
			t.Fatal("fixture could not write replay output")
		}
	}
}
