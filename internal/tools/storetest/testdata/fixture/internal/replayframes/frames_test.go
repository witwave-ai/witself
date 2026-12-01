package replayframes

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

const (
	seed    = "-test.shuffle 23\n"
	receipt = "coverage: 100.0% of statements\n"
)

func TestMain(m *testing.M) {
	scenario := os.Getenv("STORE_REPLAY_FRAME_SCENARIO")
	switch scenario {
	case "early-exit":
		fmt.Print(seed)
		os.Exit(2)
	case "interposed-diagnostic":
		relay(m, receipt, "interposed package diagnostic\n"+receipt)
	case "interposed-receipt":
		relay(m, receipt, "coverage: 100.0% of statements in replay.test/diagnostic\n"+receipt)
	case "seed-relay":
		relay(m, seed, seed+"seed relay separator\n"+seed)
	case "identical-position":
		relay(m, receipt, receipt+"identical receipt separator\n"+receipt)
	default:
		m.Run()
	}
}

func TestReplayFrames(t *testing.T) {
	if hit() != 1 {
		t.Fatal("fixture hit returned the wrong value")
	}
	switch os.Getenv("STORE_REPLAY_FRAME_SCENARIO") {
	case "ordinary-panic":
		fmt.Print("coverage: 18.0% of statements\npanic: test timed out after 1ns\n")
		panic("ordinary fixture panic")
	case "timeout":
		<-make(chan struct{})
	}
}

func relay(m *testing.M, original, replacement string) {
	capture, err := os.CreateTemp("", "replay-frame-")
	if err != nil {
		panic(err)
	}
	defer os.Remove(capture.Name())
	defer capture.Close()
	stdout := os.Stdout
	os.Stdout = capture
	m.Run()
	os.Stdout = stdout
	if _, err := capture.Seek(0, io.SeekStart); err != nil {
		panic(err)
	}
	data, err := io.ReadAll(capture)
	if err != nil {
		panic(err)
	}
	if strings.Count(string(data), original) != 1 {
		panic(fmt.Sprintf("expected one genuine frame %q in %q", original, data))
	}
	fmt.Print(strings.Replace(string(data), original, replacement, 1))
}
