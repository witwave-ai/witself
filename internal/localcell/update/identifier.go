package update

import "math"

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
