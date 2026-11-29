package main

import (
	"fmt"
	"os"
)

func runExec(_ []string) int {
	fmt.Fprintln(os.Stderr, "store-runner: -exec is unsupported on windows")
	return 2
}
