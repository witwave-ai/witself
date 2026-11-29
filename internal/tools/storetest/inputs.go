package main

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func failf(format string, args ...any) error {
	return fmt.Errorf("store-runner: FAIL "+format, args...)
}

var listName = regexp.MustCompile(`^(Test|Fuzz|Example|Benchmark)[\pL\p{Nd}_]*$`)
var hexValue = regexp.MustCompile(`[a-fA-F0-9]{64}`)

func safeName(name string) string {
	if !listName.MatchString(name) || hexValue.MatchString(name) {
		return "<name>"
	}
	return name
}

// ParseList separates runnable tests from the benchmarks reported by -test.list.
func ParseList(data []byte, exit int) (names, benchmarks []string, err error) {
	if exit != 0 {
		return nil, nil, failf("list: test binary exited %d", exit)
	}
	seen := make(map[string]bool)
	for len(data) != 0 {
		line, rest, newline := bytes.Cut(data, []byte("\n"))
		data = rest
		name := string(line)
		if newline {
			name = strings.TrimSuffix(name, "\r")
		}
		if !listName.MatchString(name) {
			return nil, nil, failf("list: unexpected line")
		}
		if seen[name] {
			return nil, nil, failf("list: duplicate name %s", safeName(name))
		}
		seen[name] = true
		if strings.HasPrefix(name, "Benchmark") {
			benchmarks = append(benchmarks, name)
		} else {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, nil, failf("list: no tests")
	}
	return names, benchmarks, nil
}

type TestFlags struct {
	PanicOnExit0 bool
	Timeout      time.Duration
	Shuffle      string
	Test2JSON    bool
	CoverProfile string
	GoCoverDir   string
	Count        int
}

// UnsupportedFlagError lets the caller distinguish invocation refusals from failures.
type UnsupportedFlagError struct{ Flag string }

func (e *UnsupportedFlagError) Error() string {
	return "store-runner: FAIL unsupported test flag " + flagName(e.Flag)
}

func flagName(name string) string {
	canonical := name
	if strings.HasPrefix(name, "--") {
		canonical = name[1:]
	}
	// These are the flags registered in the Go 1.27 test binary.
	switch canonical {
	case "-test.artifacts", "-test.bench", "-test.benchmem", "-test.benchtime",
		"-test.blockprofile", "-test.blockprofilerate", "-test.count", "-test.coverprofile",
		"-test.cpu", "-test.cpuprofile", "-test.failfast", "-test.fullpath", "-test.fuzz",
		"-test.fuzzcachedir", "-test.fuzzminimizetime", "-test.fuzztime", "-test.fuzzworker",
		"-test.gocoverdir", "-test.list", "-test.memprofile", "-test.memprofilerate",
		"-test.mutexprofile", "-test.mutexprofilefraction", "-test.outputdir", "-test.paniconexit0",
		"-test.parallel", "-test.run", "-test.short", "-test.shuffle", "-test.skip",
		"-test.testlogfile", "-test.timeout", "-test.trace", "-test.v":
		return name
	}
	return "<unknown>"
}

// ParseFlags accepts the closed set of testing flags used by the store runner.
func ParseFlags(args []string) (TestFlags, error) {
	var flags TestFlags
	seen := make(map[string]bool, 7)
	for len(args) > 0 {
		name, value, equal := strings.Cut(args[0], "=")
		args = args[1:]
		if seen[name] {
			return TestFlags{}, &UnsupportedFlagError{flagName(name)}
		}
		seen[name] = true
		if !equal {
			if name == "-test.paniconexit0" {
				value = "true"
			} else if len(args) > 0 && !strings.HasPrefix(args[0], "-test.") {
				value, args = args[0], args[1:]
			}
		}
		if !flags.accept(name, value) {
			return TestFlags{}, &UnsupportedFlagError{flagName(name)}
		}
	}
	return flags, nil
}

func (f *TestFlags) accept(name, value string) bool {
	switch name {
	case "-test.paniconexit0":
		f.PanicOnExit0 = value == "true"
		return f.PanicOnExit0
	case "-test.timeout":
		timeout, err := time.ParseDuration(value)
		f.Timeout = timeout
		return err == nil && timeout >= 0
	case "-test.shuffle":
		_, err := strconv.ParseInt(value, 10, 64)
		f.Shuffle = value
		return value == "on" || err == nil
	case "-test.v":
		f.Test2JSON = value == "test2json"
		return f.Test2JSON
	case "-test.coverprofile":
		f.CoverProfile = value
		return value != ""
	case "-test.gocoverdir":
		f.GoCoverDir = value
		return value != ""
	case "-test.count":
		f.Count = 1
		return value == "1"
	default:
		return false
	}
}

// RunPattern selects exactly the supplied top-level names.
func RunPattern(names []string) string {
	var pattern strings.Builder
	pattern.WriteString("^(")
	for i, name := range names {
		if i > 0 {
			pattern.WriteByte('|')
		}
		pattern.WriteString(regexp.QuoteMeta(name))
	}
	pattern.WriteString(")$")
	return pattern.String()
}

// plan preserves list order for the single worker. Parallel assignment is a later slice.
func plan(names []string, workers int, _ map[string]time.Duration) [][]string {
	if workers != 1 {
		return nil
	}
	return [][]string{slices.Clone(names)}
}
