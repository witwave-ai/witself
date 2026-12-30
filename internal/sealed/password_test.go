package sealed

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
)

func TestGeneratePasswordDefaultPolicy(t *testing.T) {
	policy := DefaultPasswordPolicy()
	seen := map[string]bool{}
	for range 128 {
		password, err := GeneratePassword(policy)
		if err != nil {
			t.Fatalf("GeneratePassword(%+v) returned length %d and error type %T", policy, len(password), err)
		}
		if len(password) != DefaultPasswordLength {
			t.Fatalf("password length = %d for policy %+v", len(password), policy)
		}
		for name, class := range map[string]string{
			"lowercase": lowercaseCharacters,
			"uppercase": uppercaseCharacters,
			"digit":     digitCharacters,
			"symbol":    symbolCharacters,
		} {
			if !containsAny(password, class) {
				t.Fatalf("password of length %d lacks required %s character for policy %+v", len(password), name, policy)
			}
		}
		seen[password] = true
	}
	if len(seen) != 128 {
		t.Fatalf("generated only %d distinct passwords out of 128", len(seen))
	}
}

func TestGeneratePasswordExcludesAmbiguousAndHonorsSelectedClasses(t *testing.T) {
	policy := PasswordPolicy{Length: 64, Lowercase: true, Uppercase: true, Digits: true, ExcludeAmbiguous: true}
	for range 64 {
		password, err := GeneratePassword(policy)
		if err != nil {
			t.Fatalf("GeneratePassword(%+v) returned length %d and error type %T", policy, len(password), err)
		}
		if containsAny(password, ambiguousCharacters) || containsAny(password, symbolCharacters) {
			t.Fatalf("password of length %d contains an excluded character for policy %+v", len(password), policy)
		}
		for _, class := range []string{
			filteredClass(lowercaseCharacters, true),
			filteredClass(uppercaseCharacters, true),
			filteredClass(digitCharacters, true),
		} {
			if !containsAny(password, class) {
				t.Fatalf("password of length %d lacks a selected class for policy %+v", len(password), policy)
			}
		}
	}
}

func TestGeneratePasswordRejectsImpossiblePolicies(t *testing.T) {
	for _, policy := range []PasswordPolicy{
		{},
		{Length: 8},
		{Length: 0, Lowercase: true},
		{Length: 3, Lowercase: true, Uppercase: true, Digits: true, Symbols: true},
		{Length: MaxPasswordLength + 1, Lowercase: true},
	} {
		if password, err := GeneratePassword(policy); password != "" || !errors.Is(err, ErrInvalidPasswordPolicy) {
			t.Fatalf("GeneratePassword(%+v) returned length %d and error type %T, want empty and ErrInvalidPasswordPolicy", policy, len(password), err)
		}
	}
}

func TestGeneratePasswordBytesReturnsCallerOwnedClearableBuffer(t *testing.T) {
	policy := DefaultPasswordPolicy()
	password, err := GeneratePasswordBytes(policy)
	if err != nil {
		t.Fatalf("GeneratePasswordBytes(%+v) returned length %d and error type %T", policy, len(password), err)
	}
	if len(password) != DefaultPasswordLength {
		t.Fatalf("password length = %d for policy %+v", len(password), policy)
	}
	clear(password)
	for _, value := range password {
		if value != 0 {
			t.Fatal("password buffer was not clearable")
		}
	}
}

func TestGeneratePasswordBytesLongLengths(t *testing.T) {
	allClasses := []struct{ name, characters string }{
		{"lowercase", lowercaseCharacters},
		{"uppercase", uppercaseCharacters},
		{"digits", digitCharacters},
		{"symbols", symbolCharacters},
	}
	for _, test := range []struct {
		length        int
		lowercaseOnly bool
	}{
		{length: 256},
		{length: 257},
		{length: 300},
		{length: 4095},
		{length: 4096},
		{length: 4096, lowercaseOnly: true},
	} {
		policy := DefaultPasswordPolicy()
		policy.Length = test.length
		className, classes := "all_classes", allClasses
		if test.lowercaseOnly {
			policy = PasswordPolicy{Length: test.length, Lowercase: true}
			className, classes = "lowercase_only", allClasses[:1]
		}
		t.Run(fmt.Sprintf("%s/%d", className, test.length), func(t *testing.T) {
			password, err := GeneratePasswordBytes(policy)
			if err != nil {
				t.Fatalf("length %d (%s): GeneratePasswordBytes returned length %d and error type %T", test.length, className, len(password), err)
			}
			defer clear(password)
			if len(password) != test.length {
				t.Fatalf("length %d (%s): got length %d", test.length, className, len(password))
			}
			var allowed string
			for _, class := range classes {
				allowed += class.characters
				if !bytes.ContainsAny(password, class.characters) {
					t.Errorf("length %d: missing %s class", test.length, class.name)
				}
			}
			for _, character := range password {
				if strings.IndexByte(allowed, character) < 0 {
					t.Fatalf("length %d (%s): character outside enabled classes", test.length, className)
				}
			}
		})
	}
}

func TestRandomIndexRange(t *testing.T) {
	// Across the six sizes up to 257, the chance of missing any endpoint
	// with 8192 draws per size is at most 7.18e-14 by the union bound.
	const draws = 8192
	for _, size := range []int{1, 2, 3, 255, 256, 257, 4095, 4096} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			seenZero := false
			maxIndex := 0
			for range draws {
				index, err := randomIndex(size)
				if err != nil {
					t.Fatalf("randomIndex(%d) failed: %v", size, err)
				}
				if index < 0 || index >= size {
					t.Fatalf("randomIndex(%d) returned out-of-range index %d", size, index)
				}
				seenZero = seenZero || index == 0
				maxIndex = max(maxIndex, index)
			}
			if size <= 257 && (!seenZero || maxIndex != size-1) {
				t.Errorf("randomIndex(%d) missed an endpoint in %d draws", size, draws)
			}
			if size > 257 && maxIndex <= 255 {
				t.Errorf("randomIndex(%d) never exceeded 255 in %d draws", size, draws)
			}
		})
	}
}

func TestRandomIndexRejectsInvalidSizes(t *testing.T) {
	for _, size := range []int{0, -1, MaxPasswordLength + 1} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			if _, err := randomIndex(size); !errors.Is(err, ErrInvalidPasswordPolicy) {
				t.Errorf("randomIndex(%d) error = %v, want ErrInvalidPasswordPolicy", size, err)
			}
		})
	}
}

func TestRandomIndexRejectionLimit(t *testing.T) {
	const sampleCount = 65536
	for size := 1; size <= MaxPasswordLength; size++ {
		limit := randomIndexLimit(size)
		if limit <= 0 || limit > sampleCount {
			t.Fatalf("randomIndexLimit(%d) = %d, want a limit in [1, %d]", size, limit, sampleCount)
		}
		if limit%size != 0 {
			t.Fatalf("randomIndexLimit(%d) = %d, want a multiple of %d", size, limit, size)
		}
		if sampleCount-limit >= size {
			t.Fatalf("randomIndexLimit(%d) = %d, discards at least %d samples", size, limit, size)
		}
	}
}

func TestMaxPasswordLength(t *testing.T) {
	if MaxPasswordLength != 4096 {
		t.Fatalf("MaxPasswordLength = %d, want 4096", MaxPasswordLength)
	}
}

func TestRandomIndexDiscardsTheLimitSample(t *testing.T) {
	// 0xfff0 is the limit at size 4095. 0xffef is the last accepted sample.
	replaceRandomSource(t, bytes.NewReader([]byte{0xff, 0xef, 0xff, 0xf0, 0x01, 0x00}))
	for _, want := range []int{4094, 256} {
		index, err := randomIndex(4095)
		if err != nil || index != want {
			t.Fatalf("randomIndex(4095) = %d, %v, want %d", index, err, want)
		}
	}
}

func TestRandomIndexRejectsHalfASample(t *testing.T) {
	replaceRandomSource(t, bytes.NewReader([]byte{0x01}))
	if index, err := randomIndex(4095); !errors.Is(err, ErrRandomSource) {
		t.Fatalf("randomIndex(4095) = %d, %v, want ErrRandomSource", index, err)
	}
}

func TestGeneratePasswordBytesRandomSourceFails(t *testing.T) {
	// Three bytes are one whole draw and half of the next.
	for _, available := range []int{0, 1, 3} {
		t.Run(strconv.Itoa(available), func(t *testing.T) {
			replaceRandomSource(t, bytes.NewReader(make([]byte, available)))
			policy := DefaultPasswordPolicy()
			password, err := GeneratePasswordBytes(policy)
			defer clear(password)
			if !errors.Is(err, ErrRandomSource) {
				t.Errorf("GeneratePasswordBytes(%+v) returned length %d and error type %T, want ErrRandomSource", policy, len(password), err)
			}
			if password != nil {
				t.Errorf("GeneratePasswordBytes returned %d bytes with its error", len(password))
			}
		})
	}
}

// replaceRandomSource swaps the process-wide reader, so its callers must not
// run in parallel.
func replaceRandomSource(t *testing.T, source io.Reader) {
	t.Helper()
	previous := rand.Reader
	rand.Reader = source
	t.Cleanup(func() { rand.Reader = previous })
}

func containsAny(value, set string) bool {
	return strings.IndexFunc(value, func(r rune) bool { return strings.ContainsRune(set, r) }) >= 0
}
