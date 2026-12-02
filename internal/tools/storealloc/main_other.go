//go:build !unix || aix

// Command storealloc provisions secondary PostgreSQL databases for storetest.
package main

import (
	"fmt"
	"os"
)

func main() {
	_, _ = fmt.Fprintln(os.Stderr, "store-allocation: FAIL unsupported platform")
	os.Exit(1)
}
