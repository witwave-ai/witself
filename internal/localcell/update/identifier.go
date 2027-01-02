package update

import (
	"math"
	"strings"
)

// ValidOperationIdentifier reports whether an operation ID and maintenance
// generation fit the update store's format.
func ValidOperationIdentifier(operation string, generation uint64) bool {
	if operation == "" || len(operation) > 128 || generation < 2 || generation > math.MaxInt {
		return false
	}
	for _, ch := range operation {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9', ch == '-', ch == '_':
			continue
		default:
			return false
		}
	}
	return true
}

// ValidAttemptIdentifier reports whether an attempt fits the permit store's format.
func ValidAttemptIdentifier(attempt string) bool {
	suffix, ok := strings.CutPrefix(attempt, "attempt_")
	return ok && len(suffix) == 16 && strings.Trim(suffix, "abcdefghijklmnopqrstuvwxyz234567") == ""
}

// ValidProcessNumber reports whether pid fits a positive signed 32-bit PID.
func ValidProcessNumber(pid int64) bool { return pid >= 1 && pid <= math.MaxInt32 }
