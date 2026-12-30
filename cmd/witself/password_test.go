package main

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestPasswordGenerateCLI(t *testing.T) {
	args := []string{"password", "generate", "--length", "48", "--symbols=false", "--exclude-ambiguous"}
	stdout, stderr, code := captureFactDeleteCLI(t, func() int { return run(args) })
	if code != 0 || stderr != "" {
		t.Fatalf("run(%q) = code %d, stdout length %d, stderr length %d", args, code, len(stdout), len(stderr))
	}
	password := strings.TrimSuffix(stdout, "\n")
	if len(password) != 48 {
		t.Fatalf("run(%q) = password length %d, want 48", args, len(password))
	}
	if strings.ContainsAny(password, "!@#$%^&*()-_=+[]{}:,.?01IOilo|") {
		t.Fatalf("run(%q) = password of length %d with an excluded character", args, len(password))
	}
}

func TestPasswordGenerateCLILongLengths(t *testing.T) {
	for _, length := range []int{4096, 257} {
		lengthArg := strconv.Itoa(length)
		t.Run(lengthArg, func(t *testing.T) {
			// Drain stdout during the command so the longest line can exceed the pipe capacity.
			code, stdout, stderr := localMessageRouteRun(t, []string{"password", "generate", "--length", lengthArg})
			defer clear(stdout)
			if code != 0 {
				t.Fatalf("length %d: exit code = %d, want 0", length, code)
			}
			if len(stderr) != 0 {
				t.Fatalf("length %d: wrote to stderr", length)
			}
			line, terminated := bytes.CutSuffix(stdout, []byte("\n"))
			if !terminated || bytes.IndexByte(line, '\n') >= 0 {
				t.Fatalf("length %d: expected one newline-terminated line", length)
			}
			if len(line) != length {
				t.Fatalf("length %d: printed line length = %d", length, len(line))
			}
		})
	}
}

func TestPasswordGenerateJSONAndAmbiguityAlias(t *testing.T) {
	args := []string{"password", "generate", "--length", "48", "--no-ambiguous", "--json"}
	stdout, stderr, code := captureFactDeleteCLI(t, func() int { return run(args) })
	if code != 0 || stderr != "" {
		t.Fatalf("run(%q) = code %d, stdout length %d, stderr length %d", args, code, len(stdout), len(stderr))
	}
	var result struct {
		Password string `json:"password"`
		Length   int    `json:"length"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("run(%q) = JSON decode error type %T, stdout length %d", args, err, len(stdout))
	}
	if result.Length != 48 || len(result.Password) != 48 {
		t.Fatalf("run(%q) = password length %d, reported length %d, want both 48", args, len(result.Password), result.Length)
	}
	if strings.ContainsAny(result.Password, "Il1O0o") {
		t.Fatalf("run(%q) = password of length %d with an ambiguous character", args, len(result.Password))
	}
}

func TestPasswordGenerateCLIRejectsUnsafeOrImpossiblePolicy(t *testing.T) {
	for _, args := range [][]string{
		{"password"},
		{"password", "generate", "--length", "3"},
		{"password", "generate", "--lowercase=false", "--uppercase=false", "--digits=false", "--symbols=false"},
		{"password", "generate", "extra"},
	} {
		stdout, _, code := captureFactDeleteCLI(t, func() int { return run(args) })
		if code != 2 || stdout != "" {
			t.Fatalf("run(%q) = code %d, stdout length %d, want code 2 and empty stdout", args, code, len(stdout))
		}
	}
}
