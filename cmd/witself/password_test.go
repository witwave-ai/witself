package main

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestPasswordGenerateCLI(t *testing.T) {
	stdout, stderr, code := captureFactDeleteCLI(t, func() int {
		return run([]string{
			"password", "generate", "--length", "48", "--symbols=false",
			"--exclude-ambiguous",
		})
	})
	if code != 0 || stderr != "" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	password := strings.TrimSuffix(stdout, "\n")
	if len(password) != 48 {
		t.Fatalf("password length = %d, want 48", len(password))
	}
	if strings.ContainsAny(password, "!@#$%^&*()-_=+[]{}:,.?01IOilo|") {
		t.Fatalf("password contains an excluded character")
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
	stdout, stderr, code := captureFactDeleteCLI(t, func() int {
		return run([]string{"password", "generate", "--length", "48", "--no-ambiguous", "--json"})
	})
	if code != 0 || stderr != "" {
		t.Fatalf("run = %d stdout=%q stderr=%q", code, stdout, stderr)
	}
	var result struct {
		Password string `json:"password"`
		Length   int    `json:"length"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("decode output: %v (%q)", err, stdout)
	}
	if result.Length != 48 || len(result.Password) != 48 {
		t.Fatalf("result = %+v", result)
	}
	for _, ambiguous := range "Il1O0o" {
		if strings.ContainsRune(result.Password, ambiguous) {
			t.Fatalf("password contains ambiguous character %q", ambiguous)
		}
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
			t.Fatalf("run(%q) = code %d stdout %q, want 2 and no value", args, code, stdout)
		}
	}
}
