package main

import (
	"bytes"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	setName       = "component-set.json"
	checksumsName = "component-set-checksums.txt"
)

type setOptions struct {
	archives                                  [5]string
	checksums, sbom, license, delegation, out string
	tag, commit, issued, expires              string
	sequence                                  uint64
}

var commitPattern = regexp.MustCompile("^[0-9a-f]{40}$")

func parseSetArgs(args []string) (setOptions, bool) {
	var o setOptions
	flags := map[string]*string{
		"--app": &o.archives[0], "--service-host": &o.archives[1], "--server": &o.archives[2],
		"--worker": &o.archives[3], "--postgresql": &o.archives[4],
		"--checksums": &o.checksums, "--sbom": &o.sbom, "--license": &o.license,
		"--delegation": &o.delegation, "--out": &o.out,
		"--tag": &o.tag, "--commit": &o.commit, "--issued-at": &o.issued, "--expires-at": &o.expires,
	}
	if len(args) != 2*len(flags) {
		return o, false
	}
	for len(args) > 0 {
		dest := flags[args[0]]
		if dest == nil || *dest != "" || args[1] == "" {
			return o, false
		}
		*dest = args[1]
		args = args[2:]
	}

	separate := append(o.archives[:], o.sbom, o.license)
	names := map[string]bool{checksumsName: true, checksumsName + ".sigstore.json": true}
	for _, path := range separate {
		name := filepath.Base(path)
		if names[name] {
			return o, false
		}
		names[name] = true
	}
	for _, path := range append(separate, o.checksums, o.delegation, o.out) {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return o, false
		}
	}
	o.sequence = releaseSequence(o.tag)
	return o, filepath.Base(o.out) == setName && o.sequence != 0 && commitPattern.MatchString(o.commit) &&
		validSetTime(o.issued) && validSetTime(o.expires) && o.issued < o.expires
}

func validSetTime(value string) bool {
	t, err := time.Parse(time.RFC3339, value)
	return err == nil && t.UTC().Format(time.RFC3339) == value
}

// Zero denotes a malformed tag or an unrepresentable sequence.
func releaseSequence(tag string) uint64 {
	const base = 1_000_000
	version, ok := strings.CutPrefix(tag, "v")
	parts := strings.Split(version, ".")
	if !ok || len(parts) != 3 {
		return 0
	}
	var seq uint64
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 10, 64)
		if err != nil || strconv.FormatUint(n, 10) != part || i > 0 && n >= base || seq > (math.MaxUint64-n)/base {
			return 0
		}
		seq = seq*base + n
	}
	return seq
}

type setInputs struct {
	checksums, sbom, license, delegation []byte
}

func (o setOptions) readInputs() (setInputs, bool) {
	var in setInputs
	for _, file := range []struct {
		path  string
		limit int64
		dest  *[]byte
	}{
		{o.checksums, 1 << 20, &in.checksums},
		{o.sbom, 64 << 20, &in.sbom},
		{o.license, 64 << 20, &in.license},
		{o.delegation, trust.MaxAuthorityBytes, &in.delegation},
	} {
		raw, _, ok := readBoundedInput(file.path, file.limit)
		if !ok {
			return in, false
		}
		*file.dest = raw
	}
	return in, true
}

var checksumLine = regexp.MustCompile("^([0-9a-f]{64})  ([A-Za-z0-9_.-]+)$")

func checkSums(path string, raw []byte, expected map[string]string) bool {
	if filepath.Base(path) != checksumsName || !bytes.HasSuffix(raw, []byte{'\n'}) {
		return false
	}
	listed := make(map[string]string)
	for line := range bytes.Lines(raw) {
		fields := checksumLine.FindSubmatch(bytes.TrimSuffix(line, []byte{'\n'}))
		if fields == nil {
			return false
		}
		name := string(fields[2])
		if name == "." || name == ".." || strings.HasPrefix(name, setName) || listed[name] != "" {
			return false
		}
		listed[name] = string(fields[1])
	}
	for name, sum := range expected {
		if listed[name] != sum {
			return false
		}
	}
	return true
}
