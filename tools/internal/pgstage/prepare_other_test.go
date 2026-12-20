//go:build !linux || !amd64

package pgstage

import (
	"os"
	"testing"
)

func TestPrepare(t *testing.T) {
	const reason = "requires Linux amd64"
	_, _ = os.Stderr.WriteString("NOT RUN TestPrepare: " + reason + "\n")
	t.Skip(reason)
}
