package pgstage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	componentLimit = trust.MaxComponentSetBytes
	maxSafeInteger = 1<<53 - 1
)

type compactMeasurement struct {
	Members, U, C, Placeholder, Lower, Upper uint64
	Decision                                 string
}

func (m compactMeasurement) receipt() string {
	return fmt.Sprintf("pg16_stage_measure members=%d u=%d c=%d placeholder=%d lower=%d upper=%d decision=%s",
		m.Members, m.U, m.C, m.Placeholder, m.Lower, m.Upper, m.Decision)
}

func interval(c, u uint64) (lower, upper uint64, decision string, err error) {
	if c > maxSafeInteger-73 || u > trust.MaxArchiveBytes {
		return 0, 0, "", errors.New("compact interval arithmetic overflow")
	}
	lower = c + 63 + decimalWidth(max(1, u))
	upper = c + 73
	switch {
	case lower >= componentLimit:
		decision = "stop"
	case upper >= componentLimit:
		decision = "straddle"
	default:
		decision = "continue"
	}
	return lower, upper, decision, nil
}

func decimalWidth(n uint64) uint64 {
	return uint64(len(strconv.FormatUint(n, 10)))
}

func measureCompact(inv runtimeInventory, aliases []materializedAlias, target uint64) (compactMeasurement, error) {
	if err := validateInventory(inv, aliases); err != nil {
		return compactMeasurement{}, err
	}
	archive := trust.Archive{Name: archiveName, Format: "zip", SHA256: strings.Repeat("0", 64), Size: trust.MaxArchiveBytes}
	declared, err := declaredComponent(inv, archive, target)
	if err != nil {
		return compactMeasurement{}, err
	}
	placeholder, err := json.Marshal(declared)
	if err != nil || !json.Valid(placeholder) || bytes.Contains(placeholder, []byte(":null")) {
		return compactMeasurement{}, errors.New("invalid compact encoding or null")
	}

	declared.Archive.SHA256 = ""
	declared.Archive.Size = 0
	skeleton, err := json.Marshal(declared)
	if err != nil {
		return compactMeasurement{}, errors.New("skeleton encoding failed")
	}
	c := uint64(len(skeleton))
	lower, upper, decision, err := interval(c, inv.Bytes)
	if err != nil {
		return compactMeasurement{}, err
	}
	// The verifier rejects any archive length smaller than its total declared
	// member bytes, so the lower encoding can be checked without a writer.
	minimumArchive := declared
	minimumArchive.Archive = archive
	minimumArchive.Archive.Size = max(1, inv.Bytes)
	length := uint64(len(placeholder))
	if c != countComponent(declared) || upper != length || upper != countComponentWithArchive(declared, archive) ||
		lower != countComponent(minimumArchive) {
		return compactMeasurement{}, errors.New("compact interval disagreement")
	}
	return compactMeasurement{
		Members: uint64(len(inv.Members)), U: inv.Bytes, C: c, Placeholder: length, Lower: lower, Upper: upper, Decision: decision,
	}, nil
}

func countComponentWithArchive(c trust.Component, a trust.Archive) uint64 {
	c.Archive = a
	return countComponent(c)
}

// Count the JSON field names, delimiters, and values independently of Marshal.
func countComponent(c trust.Component) uint64 {
	const envelope = `{"role":,"version":,"archive":,"inventory":,"depends_on":,"postgresql":,"required_extensions":[],"schema":,"ownership":}`
	const archive = `{"name":,"size":,"sha256":,"format":}`
	const entry = `{"path":,"size":,"sha256":,"mode":,"executable":}`
	const postgres = `{"major":,"version":,"distribution":,"build":,"runtime_libraries":,"data_layout_version":}`
	const schema = `{"target":,"accepted_min":,"accepted_max":}`
	const ownership = `{"package_owned_paths":,"private_payload_paths":}`

	n := uint64(len(envelope) + len(archive) + len(postgres) + len(schema) + len(ownership))
	n += quotedSize(c.Role) + quotedSize(c.Version)
	a := c.Archive
	n += quotedSize(a.Name) + independentDigits(a.Size) + quotedSize(a.SHA256) + quotedSize(a.Format)
	n += arraySize(len(c.Inventory))
	for _, member := range c.Inventory {
		n += uint64(len(entry)) + quotedSize(member.Path) + independentDigits(member.Size) +
			quotedSize(member.SHA256) + quotedSize(member.Mode)
		if member.Executable {
			n += 4
		} else {
			n += 5
		}
	}
	pg := c.PostgreSQL
	n += stringArraySize(c.DependsOn)
	n += independentDigits(pg.Major) + quotedSize(pg.Version) + quotedSize(pg.Distribution) + quotedSize(pg.Build) +
		stringArraySize(pg.RuntimeLibraries) + independentDigits(pg.DataLayoutVersion)
	n += independentDigits(c.Schema.Target) + independentDigits(c.Schema.AcceptedMin) + independentDigits(c.Schema.AcceptedMax)
	n += stringArraySize(c.Ownership.PackageOwnedPaths) + stringArraySize(c.Ownership.PrivatePayloadPaths)
	return n
}

func independentDigits(n uint64) uint64 {
	size := uint64(1)
	for n >= 10 {
		size++
		n /= 10
	}
	return size
}

func arraySize(n int) uint64 {
	return uint64(2 + max(0, n-1))
}

func stringArraySize(values []string) uint64 {
	n := arraySize(len(values))
	for _, value := range values {
		n += quotedSize(value)
	}
	return n
}

func quotedSize(s string) uint64 {
	n := 2 + len(s)
	for len(s) > 0 {
		r, w := utf8.DecodeRuneInString(s)
		s = s[w:]
		switch r {
		case '"', '\\', '\b', '\f', '\n', '\r', '\t':
			n++
		case '<', '>', '&':
			n += 5
		case '\u2028', '\u2029':
			n += 3
		default:
			if r < ' ' {
				n += 5
			} else if r == utf8.RuneError && w == 1 {
				n += 5
			}
		}
	}
	return uint64(n)
}
