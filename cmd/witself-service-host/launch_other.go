//go:build !linux

package main

import (
	"fmt"
	"io"
)

func launch(stderr io.Writer) int {
	_, _ = fmt.Fprintln(stderr, "witself-service-host: launch is closed")
	return 5
}
