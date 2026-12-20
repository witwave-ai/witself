package pgstage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

func writeRecord(file string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeNew(file, append(data, '\n'), 0600)
}

func writeNew(file string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(data)
	}
	return errors.Join(err, f.Close())
}

func programLine(program string, args ...string) (string, error) {
	raw, err := exec.Command(program, args...).Output()
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return "", fmt.Errorf("no report from %s", filepath.Base(program))
	}
	line, _, _ := strings.Cut(string(raw), "\n")
	return line, nil
}

func probeText() string {
	var b strings.Builder
	b.WriteString(`#include "postgres.h"
#include "access/heaptoast.h"
#include "catalog/catversion.h"
#include "catalog/pg_control.h"
#include "storage/large_object.h"
`)
	for _, d := range layoutV1 {
		switch d.macro {
		case "USE_FLOAT8_BYVAL":
			b.WriteString("#ifndef USE_FLOAT8_BYVAL\n#error \"layout v1 USE_FLOAT8_BYVAL\"\n#endif\n")
		case "FLOATFORMAT_VALUE":
			fmt.Fprintf(&b, "_Static_assert((long) %s == %s, \"layout v1 %s\");\n", d.macro, d.value, d.macro)
		default:
			fmt.Fprintf(&b, "_Static_assert(%s == %s, \"layout v1 %s\");\n", d.macro, d.value, d.macro)
		}
	}
	return b.String()
}

func compileProbe(cc string, flags []string, file string) (layoutControl, error) {
	cmd := exec.Command(cc, append(flags, file)...)
	raw, err := cmd.CombinedOutput()
	if err == nil {
		return layoutControl{Exit: cmd.ProcessState.ExitCode()}, nil
	}
	if cmd.ProcessState == nil {
		return layoutControl{}, err
	}
	pattern := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(file) + `:([0-9]+):[0-9]+: error: (.+)$`)
	hits := pattern.FindAllSubmatch(raw, -1)
	if len(hits) != 1 || bytes.Count(raw, []byte(": error: ")) != 1 {
		_, _ = os.Stderr.Write(raw)
		return layoutControl{}, errors.New("unexpected probe diagnostic")
	}
	line, err := strconv.Atoi(string(hits[0][1]))
	return layoutControl{Exit: cmd.ProcessState.ExitCode(), Line: line, Diagnostic: string(hits[0][2])}, err
}

// Probe compiles both positive probes and all negative layout controls in order.
func Probe(source, out string) error {
	dir := filepath.Join(out, "layout")
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	config := filepath.Join(source, "src/bin/pg_config/pg_config")
	values := map[string]string{}
	for _, option := range []string{"cc", "cflags", "cppflags", "configure"} {
		raw, err := exec.Command(config, "--"+option).Output()
		if err != nil || bytes.Count(raw, []byte("\n")) != 1 || !bytes.HasSuffix(raw, []byte("\n")) {
			return errors.New("invalid pg_config output")
		}
		values[option] = strings.TrimSuffix(string(raw), "\n")
	}
	l := layoutRecord{Version: layoutVersion, CC: values["cc"], Configure: values["configure"], CFlags: strings.Fields(values["cflags"]), CPPFlags: strings.Fields(values["cppflags"]),
		Defines: []string{}, ConfiguredMacros: map[string]uint64{}, Values: map[string]json.RawMessage{}, Headers: map[string]string{}, Controls: map[string]layoutControl{}}
	if l.CC != "/usr/bin/gcc" {
		return errors.New("unexpected compiler")
	}
	include := filepath.Join(source, "src/include")
	header, err := os.ReadFile(filepath.Join(include, "pg_config.h"))
	if err != nil {
		return err
	}
	l.ConfigHeaderSHA256 = stageDigest(header)
	for _, name := range []string{"BLCKSZ", "RELSEG_SIZE", "XLOG_BLCKSZ", "MAXIMUM_ALIGNOF", "SIZEOF_VOID_P"} {
		hits := regexp.MustCompile(`(?m)^#define[ \t]+`+name+`[ \t]+([0-9]+)$`).FindAllSubmatch(header, -1)
		if len(hits) != 1 {
			return fmt.Errorf("missing or duplicate %s", name)
		}
		l.ConfiguredMacros[name], err = strconv.ParseUint(string(hits[0][1]), 10, 64)
		if err != nil {
			return err
		}
	}
	if regexp.MustCompile(`(?m)^#define[ \t]+(USE_ICU|USE_READLINE|HAVE_LIBZ)\b`).Match(header) {
		return errors.New("disabled dependency enabled")
	}
	flags := append([]string{}, l.CFlags...)
	flags = append(flags, "-I"+include)
	flags = append(flags, l.CPPFlags...)
	flags = append(flags, "-fsyntax-only")
	for _, arg := range flags {
		if strings.HasPrefix(arg, "-D") {
			l.Defines = append(l.Defines, arg)
		}
	}
	text := probeText()
	file := filepath.Join(dir, "layout.c")
	if err := writeNew(file, []byte(text), 0600); err != nil {
		return err
	}
	l.ProbeSHA256 = stageDigest([]byte(text))
	positive := func() (*int, error) {
		cmd := exec.Command(l.CC, append(flags, file)...)
		raw, err := cmd.CombinedOutput()
		if err != nil {
			_, _ = os.Stderr.Write(raw)
			return nil, fmt.Errorf("positive layout probe failed: %w", err)
		}
		exit := cmd.ProcessState.ExitCode()
		return &exit, nil
	}
	l.PositiveExit, err = positive()
	if err != nil {
		return err
	}
	for _, d := range layoutV1 {
		l.Values[d.macro] = json.RawMessage(d.value)
		l.Headers[d.macro] = d.header
		lines := strings.Split(text, "\n")
		if d.macro == "USE_FLOAT8_BYVAL" {
			lines[5] = "#undef USE_FLOAT8_BYVAL\n" + lines[5]
		} else {
			number, err := strconv.Atoi(d.value)
			if err != nil {
				return err
			}
			lines[d.line-1] = strings.Replace(lines[d.line-1], "== "+d.value+",", "== "+strconv.Itoa(number+1)+",", 1)
		}
		control := filepath.Join(dir, d.macro+".c")
		if err := writeNew(control, []byte(strings.Join(lines, "\n")), 0600); err != nil {
			return err
		}
		l.Controls[d.macro], err = compileProbe(l.CC, flags, control)
		if err != nil {
			return fmt.Errorf("%s: %w", d.macro, err)
		}
	}
	again, err := os.ReadFile(file)
	if err != nil || string(again) != text {
		return errors.New("probe changed")
	}
	l.RepeatExit, err = positive()
	if err != nil {
		return err
	}
	if err := writeRecord(filepath.Join(out, "layout.json"), l); err != nil {
		return err
	}
	return validateLayout(l)
}
