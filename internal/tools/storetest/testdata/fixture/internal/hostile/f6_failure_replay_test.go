//go:build !windows

package hostile

import (
	"fmt"
	"os"
	"testing"
)

func f6FailBeforeSignal(t *testing.T) {
	receipt(t)
	if os.Getenv("STORE_FIXTURE_SCENARIO") == "f6-failed-replay" {
		fmt.Println("fixture failed replay has begun")
		f2WriteOutput(t, 256)
	}
	t.Fatal("fixture failed before runner was signaled")
}
