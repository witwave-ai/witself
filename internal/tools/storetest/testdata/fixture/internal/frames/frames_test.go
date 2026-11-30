package frames

import (
	"fmt"
	"os"
	"testing"
)

var (
	leftPrinted  = make(chan struct{})
	rightPrinted = make(chan struct{})
	passPrinted  = make(chan struct{})
	leftAgain    = make(chan struct{})
)

func TestFrameLeft(t *testing.T) {
	scenario := os.Getenv("STORE_FIXTURE_SCENARIO")
	switch scenario {
	case "parallel-frames":
		t.Parallel()
		t.Log("fixture left first")
		close(leftPrinted)
		<-passPrinted
		t.Error("fixture left last")
	case "alternating-frames":
		t.Parallel()
		parallelFrameLog(t, "alternating left first")
		close(leftPrinted)
		<-rightPrinted
		parallelFrameLog(t, "alternating left second")
		close(leftAgain)
		<-passPrinted
		t.Fail()
	case "nonverbose-replay":
		t.Parallel()
		close(leftPrinted)
		<-passPrinted
		fmt.Println("fixture failing parallel plain print")
		t.Log("fixture failing log source\nfixture failing log continuation one\nfixture failing log continuation two")
		t.Fail()
		close(leftAgain)
	case "literal-marker-limit":
		fmt.Print("fixture marker left\x16fixture marker right\n")
		t.Error("fixture marker failure")
	case "parallel-raw-continuation-limit", "parallel-raw-location-limit":
		t.Parallel()
		<-passPrinted
		if scenario == "parallel-raw-continuation-limit" {
			fmt.Println("        fixture ambiguous raw line")
		} else {
			fmt.Println("    fixture.go:1: fixture ambiguous raw line")
		}
		close(leftAgain)
		t.Error("fixture ambiguous print failure")
	case "subtest-frames":
		t.Run("passes", func(t *testing.T) { t.Log("fixture passing subtest output") })
		t.Run("skips", func(t *testing.T) { t.Skip("fixture skipped subtest output") })
		t.Error("fixture failing parent output")
	case "printed-panic":
		fmt.Println("panic: fixture printed panic")
		t.Fail()
	case "real-panic":
		fmt.Println("fixture before panic")
		go func() { panic("fixture real panic") }()
		<-make(chan struct{})
	case "printed-timeout":
		fmt.Println("panic: test timed out after fixture printed timeout")
		t.Fail()
	case "real-timeout":
		<-make(chan struct{})
	case "closing-frames":
		for ms := range 100 {
			fmt.Printf("FAIL\texample.com/storefixture/internal/frames\t0.%03ds\n", ms)
		}
		t.Fail()
	}
}

func TestFrameRight(t *testing.T) {
	switch os.Getenv("STORE_FIXTURE_SCENARIO") {
	case "parallel-frames":
		t.Parallel()
		<-leftPrinted
		t.Error("fixture right")
		close(rightPrinted)
	case "alternating-frames":
		t.Parallel()
		<-leftPrinted
		parallelFrameLog(t, "alternating right first")
		close(rightPrinted)
		<-leftAgain
		parallelFrameLog(t, "alternating right second")
		close(passPrinted)
		t.Fail()
	}
}

func parallelFrameLog(t *testing.T, line string) {
	t.Log(line)
}

func TestFramePass(t *testing.T) {
	switch os.Getenv("STORE_FIXTURE_SCENARIO") {
	case "parallel-frames":
		t.Parallel()
		<-rightPrinted
		t.Log("fixture passing output")
		close(passPrinted)
	case "nonverbose-replay":
		t.Parallel()
		<-leftPrinted
		t.Log("fixture passing log source\nfixture passing log continuation one\nfixture passing log continuation two")
		fmt.Println("fixture passing parallel plain print")
		close(passPrinted)
		<-leftAgain
	case "parallel-raw-continuation-limit", "parallel-raw-location-limit":
		t.Parallel()
		t.Log("fixture passing log source\nfixture passing log continuation")
		close(passPrinted)
		<-leftAgain
	}
}
