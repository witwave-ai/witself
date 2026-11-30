// Package syncprotocol defines the canonical form of synchronization protocol values.
package syncprotocol

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// Limits gives the caller's positive codec bounds.
type Limits struct {
	MaxInputBytes        int // bounds input bytes.
	MaxCanonicalBytes    int // bounds canonical bytes.
	MaxDepth             int // bounds tree depth.
	MaxNodes             int // bounds tree nodes.
	MaxContainerMembers  int // bounds each container's members.
	MaxStringBytes       int // bounds each decoded key or string.
	MaxNumberBytes       int // bounds each numeric token.
	MaxCoefficientDigits int // bounds each numeric mantissa's digits.
	MaxAbsExponent       int // bounds the magnitude of each lexical and adjusted exponent.
}

func (l Limits) validate() error {
	for _, bound := range [...][2]int{
		{l.MaxInputBytes, 65536}, {l.MaxCanonicalBytes, 65536},
		{l.MaxDepth, 32}, {l.MaxNodes, 4096}, {l.MaxContainerMembers, 1024},
		{l.MaxStringBytes, 8192}, {l.MaxNumberBytes, 4096},
		{l.MaxCoefficientDigits, 4096}, {l.MaxAbsExponent, 1000000},
	} {
		if bound[0] <= 0 || bound[0] > bound[1] {
			return CodecError{invalidLimits}
		}
	}
	return nil
}

// ErrorCode identifies a value-free codec failure.
type ErrorCode string

// CodecError reports a closed value-free codec failure.
type CodecError struct{ code codecCode }

type codecCode uint8

const (
	_ codecCode = iota
	invalidLimits
	inputLimit
	canonicalLimit
	depthLimit
	nodeLimit
	memberLimit
	stringLimit
	numberLimit
	exponentLimit
	invalidJSON
	invalidUnicode
	duplicateField
	unknownField
	missingField
	invalidType
	invalidIdentifier
	unsupportedVersion
	unsupportedCapability
	invalidValue
	invalidScope
	noncanonicalBody
	legacyUnsupported
	comparisonUnavailable
	signingUnavailable
	trustUnavailable
	signatureInvalid
	expectationMismatch
)

var codecCodes = [...]ErrorCode{
	invalidLimits:         "invalid_limits",
	inputLimit:            "input_limit",
	canonicalLimit:        "canonical_limit",
	depthLimit:            "depth_limit",
	nodeLimit:             "node_limit",
	memberLimit:           "member_limit",
	stringLimit:           "string_limit",
	numberLimit:           "number_limit",
	exponentLimit:         "exponent_limit",
	invalidJSON:           "invalid_json",
	invalidUnicode:        "invalid_unicode",
	duplicateField:        "duplicate_field",
	unknownField:          "unknown_field",
	missingField:          "missing_field",
	invalidType:           "invalid_type",
	invalidIdentifier:     "invalid_identifier",
	unsupportedVersion:    "unsupported_version",
	unsupportedCapability: "unsupported_capability",
	invalidValue:          "invalid_value",
	invalidScope:          "invalid_scope",
	noncanonicalBody:      "noncanonical_body",
	legacyUnsupported:     "legacy_unsupported",
	comparisonUnavailable: "comparison_unavailable",
	signingUnavailable:    "signing_unavailable",
	trustUnavailable:      "trust_unavailable",
	signatureInvalid:      "signature_invalid",
	expectationMismatch:   "expectation_mismatch",
}

// Code returns the validated closed error code.
func (e CodecError) Code() ErrorCode {
	if e.code > 0 && int(e.code) < len(codecCodes) {
		return codecCodes[e.code]
	}
	return "invalid_value"
}

// Error returns exactly the validated code string.
func (e CodecError) Error() string { return string(e.Code()) }

// String returns the fixed diagnostic text.
func (e CodecError) String() string { return e.Error() }

// GoString returns the fixed diagnostic text.
func (e CodecError) GoString() string { return e.Error() }

// Format writes only the fixed diagnostic text.
func (e CodecError) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, e.Error()) }

// sealed keeps payload beyond the fields that formatters and encoders can inspect.
type sealed[T any] struct{ open func() T }

func seal[T any](data T) sealed[T] { return sealed[T]{open: func() T { return data }} }

// Timestamp holds an exact canonical UTC instant.
type Timestamp struct{ sealed[string] }

const timestampLayout = "2006-01-02T15:04:05.000000000Z"

// NewTimestamp preserves the supplied nonzero instant in canonical UTC form.
func NewTimestamp(t time.Time) (Timestamp, error) {
	t = t.UTC()
	if t.IsZero() || t.Year() < 1 || t.Year() > 9999 {
		return Timestamp{}, CodecError{invalidValue}
	}
	return Timestamp{seal(t.Format(timestampLayout))}, nil
}

// ParseTimestamp parses the canonical nonzero wire instant.
func ParseTimestamp(s string) (Timestamp, error) {
	if len(s) != len(timestampLayout) {
		return Timestamp{}, CodecError{invalidValue}
	}
	t, err := time.Parse(timestampLayout, s)
	if err != nil || t.Format(timestampLayout) != s {
		return Timestamp{}, CodecError{invalidValue}
	}
	return NewTimestamp(t)
}

// Time returns the initialized canonical timestamp as a UTC instant.
func (t Timestamp) Time() (time.Time, error) {
	if t.open == nil {
		return time.Time{}, CodecError{invalidValue}
	}
	instant, err := time.Parse(timestampLayout, t.open())
	if err != nil {
		return time.Time{}, CodecError{invalidValue}
	}
	return instant, nil
}

// Commitment holds a comparison assertion.
type Commitment struct{ sealed[[32]byte] }

// CommitmentFromBytes copies an exactly 32-byte assertion.
func CommitmentFromBytes(raw []byte) (Commitment, error) {
	if len(raw) != 32 {
		return Commitment{}, CodecError{invalidValue}
	}
	return Commitment{seal([32]byte(raw))}, nil
}

// Bytes returns an owned copy of the initialized commitment.
func (c Commitment) Bytes() ([32]byte, error) {
	if c.open == nil {
		return [32]byte{}, CodecError{invalidValue}
	}
	return c.open(), nil
}

// LegacyBaselineAlias holds a retained local baseline alias.
type LegacyBaselineAlias struct{ sealed[[32]byte] }

// LegacyBaselineAliasFromBytes copies an exactly 32-byte retained alias.
func LegacyBaselineAliasFromBytes(raw []byte) (LegacyBaselineAlias, error) {
	if len(raw) != 32 {
		return LegacyBaselineAlias{}, CodecError{invalidValue}
	}
	return LegacyBaselineAlias{seal([32]byte(raw))}, nil
}

// Decimal holds an exact base-ten value.
type Decimal struct{ sealed[decimalData] }

type decimalData struct {
	digits   string
	exponent int
	negative bool
}

// ParseDecimal parses one exact JSON number.
func ParseDecimal(token string, limits Limits) (Decimal, error) {
	if err := limits.validate(); err != nil {
		return Decimal{}, err
	}
	if len(token) > limits.MaxInputBytes {
		return Decimal{}, CodecError{inputLimit}
	}
	if !utf8.ValidString(token) {
		return Decimal{}, CodecError{invalidUnicode}
	}
	d, err := parseDecimal(token, limits)
	if err != nil {
		return Decimal{}, err
	}
	if d.tokenWidth() > limits.MaxCanonicalBytes {
		return Decimal{}, CodecError{canonicalLimit}
	}
	return Decimal{seal(d)}, nil
}

func asciiDigit(b byte) bool { return b >= '0' && b <= '9' }

func allDigits(text string) bool {
	for i := range len(text) {
		if !asciiDigit(text[i]) {
			return false
		}
	}
	return text != ""
}

func parseDecimal(token string, limits Limits) (decimalData, error) {
	mantissa, negative := strings.CutPrefix(token, "-")
	mantissa, exponentDigits, hasExponent := strings.Cut(mantissa, "e")
	if !hasExponent {
		mantissa, exponentDigits, hasExponent = strings.Cut(mantissa, "E")
	}
	integer, fraction, hasFraction := strings.Cut(mantissa, ".")
	if !allDigits(integer) || (len(integer) > 1 && integer[0] == '0') ||
		(hasFraction && !allDigits(fraction)) {
		return decimalData{}, CodecError{invalidJSON}
	}
	exponentNegative := strings.HasPrefix(exponentDigits, "-")
	if exponentNegative || strings.HasPrefix(exponentDigits, "+") {
		exponentDigits = exponentDigits[1:]
	}
	if hasExponent && !allDigits(exponentDigits) {
		return decimalData{}, CodecError{invalidJSON}
	}
	if len(token) > limits.MaxNumberBytes {
		return decimalData{}, CodecError{numberLimit}
	}
	if len(integer)+len(fraction) > limits.MaxCoefficientDigits {
		return decimalData{}, CodecError{numberLimit}
	}
	exponent := 0
	for i := range len(exponentDigits) {
		exponent = exponent*10 + int(exponentDigits[i]-'0')
		if exponent > limits.MaxAbsExponent {
			return decimalData{}, CodecError{exponentLimit}
		}
	}
	if exponentNegative {
		exponent = -exponent
	}
	coefficient := strings.TrimLeft(integer+fraction, "0")
	digits := strings.TrimRight(coefficient, "0")
	exponent += len(coefficient) - len(digits) - len(fraction)
	if exponent < -limits.MaxAbsExponent || exponent > limits.MaxAbsExponent {
		return decimalData{}, CodecError{exponentLimit}
	}
	if digits == "" {
		return decimalData{digits: "0"}, nil
	}
	return decimalData{digits: strings.Clone(digits), exponent: exponent, negative: negative}, nil
}

// CanonicalToken returns the exact canonical number.
func (d Decimal) CanonicalToken() (string, error) {
	if d.open == nil {
		return "", CodecError{invalidValue}
	}
	return d.open().token(), nil
}

func (d decimalData) tokenWidth() int {
	width := len(d.digits)
	if d.negative {
		width++
	}
	exponent := d.exponent
	if exponent != 0 {
		width++ // e
		if exponent < 0 {
			width++ // minus sign
		}
		for exponent != 0 {
			width++
			exponent /= 10
		}
	}
	return width
}

func (d decimalData) token() string {
	token := d.digits
	if d.negative {
		token = "-" + token
	}
	if d.exponent != 0 {
		token += "e" + strconv.Itoa(d.exponent)
	}
	return token
}

// Value holds an immutable typed JSON tree.
type Value struct{ sealed[valueData] }

type valueData struct {
	kind    byte
	text    string // Decoded string or original number lexeme.
	decimal decimalData
	array   []Value
	object  map[string]Value
}

// ParseTypedJSON parses one strictly decoded typed value.
func ParseTypedJSON(raw []byte, limits Limits) (Value, error) {
	if err := limits.validate(); err != nil {
		return Value{}, err
	}
	if len(raw) > limits.MaxInputBytes {
		return Value{}, CodecError{inputLimit}
	}
	if !utf8.Valid(raw) {
		return Value{}, CodecError{invalidUnicode}
	}
	p := scanState{raw: string(raw), limits: limits}
	if err := p.chargeValue(1); err != nil {
		return Value{}, err
	}
	v, err := p.value(1)
	if err != nil {
		return Value{}, err
	}
	p.space()
	if p.pos != len(p.raw) {
		return Value{}, CodecError{invalidJSON}
	}
	return v, nil
}

type scanState struct {
	raw        string
	pos, nodes int
	limits     Limits
}

func chargeNode(limits Limits, nodes *int, depth int) error {
	if depth > limits.MaxDepth {
		return CodecError{depthLimit}
	}
	if *nodes >= limits.MaxNodes {
		return CodecError{nodeLimit}
	}
	*nodes++
	return nil
}

func (p *scanState) space() {
	for p.pos < len(p.raw) && strings.IndexByte(" \t\r\n", p.raw[p.pos]) >= 0 {
		p.pos++
	}
}

func (p *scanState) take(c byte) bool {
	if p.pos == len(p.raw) || p.raw[p.pos] != c {
		return false
	}
	p.pos++
	return true
}

func (p *scanState) chargeValue(depth int) error {
	p.space()
	if p.pos == len(p.raw) {
		return CodecError{invalidJSON}
	}
	return chargeNode(p.limits, &p.nodes, depth)
}

func (p *scanState) value(depth int) (Value, error) {
	kind := p.raw[p.pos]
	switch kind {
	case '"':
		s, err := p.quoted()
		if err != nil {
			return Value{}, err
		}
		return Value{seal(valueData{kind: kind, text: s})}, nil
	case '[', '{':
		return p.container(kind, depth)
	case 'n', 't', 'f':
		literal := map[byte]string{'n': "null", 't': "true", 'f': "false"}[kind]
		if strings.HasPrefix(p.raw[p.pos:], literal) {
			p.pos += len(literal)
			return Value{seal(valueData{kind: kind})}, nil
		}
	default:
		if kind == '-' || asciiDigit(kind) {
			start := p.pos
			for p.pos < len(p.raw) && strings.IndexByte("0123456789.eE+-", p.raw[p.pos]) >= 0 {
				p.pos++
			}
			raw := p.raw[start:p.pos]
			d, err := parseDecimal(raw, p.limits)
			if err != nil {
				return Value{}, err
			}
			return Value{seal(valueData{kind: '0', text: strings.Clone(raw), decimal: d})}, nil
		}
	}
	return Value{}, CodecError{invalidJSON}
}

func (p *scanState) container(kind byte, depth int) (Value, error) {
	v := valueData{kind: kind}
	end := byte(']')
	if kind == '{' {
		end = '}'
		v.object = make(map[string]Value)
	}
	p.pos++
	p.space()
	if p.take(end) {
		return Value{seal(v)}, nil
	}
	for members := 0; ; members++ {
		if members >= p.limits.MaxContainerMembers {
			return Value{}, CodecError{memberLimit}
		}
		var key string
		if kind == '{' {
			if err := chargeNode(p.limits, &p.nodes, depth+1); err != nil {
				return Value{}, err
			}
			var err error
			key, err = p.quoted()
			if err != nil {
				return Value{}, err
			}
			if _, exists := v.object[key]; exists {
				return Value{}, CodecError{duplicateField}
			}
			p.space()
			if !p.take(':') {
				return Value{}, CodecError{invalidJSON}
			}
		}
		if err := p.chargeValue(depth + 1); err != nil {
			return Value{}, err
		}
		child, err := p.value(depth + 1)
		if err != nil {
			return Value{}, err
		}
		if kind == '{' {
			v.object[key] = child
		} else {
			v.array = append(v.array, child)
		}
		p.space()
		if p.take(end) {
			return Value{seal(v)}, nil
		}
		if !p.take(',') {
			return Value{}, CodecError{invalidJSON}
		}
		p.space()
		if p.pos == len(p.raw) || p.raw[p.pos] == end {
			return Value{}, CodecError{invalidJSON}
		}
	}
}

func (p *scanState) quoted() (string, error) {
	if !p.take('"') {
		return "", CodecError{invalidJSON}
	}
	var decoded strings.Builder
	for p.pos < len(p.raw) {
		r, width := utf8.DecodeRuneInString(p.raw[p.pos:])
		p.pos += width
		switch {
		case r == '"':
			return decoded.String(), nil
		case r < ' ':
			return "", CodecError{invalidJSON}
		case r == '\\':
			var err error
			r, err = p.escape()
			if err != nil {
				return "", err
			}
		}
		if decoded.Len()+utf8.RuneLen(r) > p.limits.MaxStringBytes {
			return "", CodecError{stringLimit}
		}
		decoded.WriteRune(r)
	}
	return "", CodecError{invalidJSON}
}

func (p *scanState) escape() (rune, error) {
	if p.pos == len(p.raw) {
		return 0, CodecError{invalidJSON}
	}
	escape := p.raw[p.pos]
	p.pos++
	if i := strings.IndexByte("\"\\/btnfr", escape); i >= 0 {
		return rune("\"\\/\b\t\n\f\r"[i]), nil
	}
	if escape != 'u' {
		return 0, CodecError{invalidJSON}
	}
	r, err := p.hexRune()
	if err != nil || !utf16.IsSurrogate(r) {
		return r, err
	}
	if r >= 0xdc00 || !strings.HasPrefix(p.raw[p.pos:], "\\u") {
		return 0, CodecError{invalidUnicode}
	}
	p.pos += 2
	low, err := p.hexRune()
	if err != nil {
		return 0, err
	}
	if low < 0xdc00 || low > 0xdfff {
		return 0, CodecError{invalidUnicode}
	}
	return utf16.DecodeRune(r, low), nil
}

func (p *scanState) hexRune() (rune, error) {
	if len(p.raw)-p.pos < 4 {
		return 0, CodecError{invalidJSON}
	}
	code, err := strconv.ParseUint(p.raw[p.pos:p.pos+4], 16, 16)
	if err != nil {
		return 0, CodecError{invalidJSON}
	}
	p.pos += 4
	return rune(code), nil
}

// CanonicalTypedJSON returns owned canonical bytes for a typed value.
func CanonicalTypedJSON(v Value, limits Limits) ([]byte, error) {
	if err := limits.validate(); err != nil {
		return nil, err
	}
	e := encodeState{limits: limits, budget: limits.MaxCanonicalBytes, nodes: 1, excess: canonicalLimit}
	if err := e.value(v, 1); err != nil {
		return nil, err
	}
	return e.out, nil
}

type encodeState struct {
	limits        Limits
	budget, nodes int
	excess        codecCode
	out           []byte
}

func (e *encodeState) write(s string) error {
	if len(s) > e.budget-len(e.out) {
		return CodecError{e.excess}
	}
	e.out = append(e.out, s...)
	return nil
}

func (e *encodeState) quoted(s string) error {
	if len(s) > e.limits.MaxStringBytes {
		return CodecError{stringLimit}
	}
	if !utf8.ValidString(s) {
		return CodecError{invalidUnicode}
	}
	if err := e.write("\""); err != nil {
		return err
	}
	start := 0
	const hex = "0123456789abcdef"
	for i := range len(s) {
		b := s[i]
		if b >= ' ' && b != '"' && b != '\\' {
			continue
		}
		if err := e.write(s[start:i]); err != nil {
			return err
		}
		escaped := string([]byte{'\\', b})
		if b < ' ' {
			escaped = "\\u00" + string([]byte{hex[b>>4], hex[b&15]})
		}
		if err := e.write(escaped); err != nil {
			return err
		}
		start = i + 1
	}
	if err := e.write(s[start:]); err != nil {
		return err
	}
	return e.write("\"")
}

func (e *encodeState) value(value Value, depth int) error {
	if value.open == nil {
		return CodecError{invalidValue}
	}
	v := value.open()
	switch v.kind {
	case 'n':
		return e.write("null")
	case 't':
		return e.write("true")
	case 'f':
		return e.write("false")
	case '"':
		return e.quoted(v.text)
	case '0':
		d := v.decimal
		if d.digits == "" {
			return CodecError{invalidValue}
		}
		if d.tokenWidth() > e.limits.MaxNumberBytes || len(d.digits) > e.limits.MaxCoefficientDigits {
			return CodecError{numberLimit}
		}
		if d.exponent < -e.limits.MaxAbsExponent || d.exponent > e.limits.MaxAbsExponent {
			return CodecError{exponentLimit}
		}
		return e.write(d.token())
	case '[', '{':
		return e.container(v, depth)
	default:
		return CodecError{invalidValue}
	}
}

func (e *encodeState) container(v valueData, depth int) error {
	object := v.kind == '{'
	width, open, end := len(v.array), "[", "]"
	if object {
		width, open, end = len(v.object), "{", "}"
	}
	if width > e.limits.MaxContainerMembers {
		return CodecError{memberLimit}
	}
	if err := e.write(open); err != nil {
		return err
	}
	var keys []string
	if object && width > 0 {
		if err := chargeNode(e.limits, &e.nodes, depth+1); err != nil {
			return err
		}
		keys = slices.Sorted(maps.Keys(v.object))
	}
	for i := range width {
		if i > 0 {
			if err := e.write(","); err != nil {
				return err
			}
		}
		var child Value
		if object {
			key := keys[i]
			if i > 0 {
				if err := chargeNode(e.limits, &e.nodes, depth+1); err != nil {
					return err
				}
			}
			if err := e.quoted(key); err != nil {
				return err
			}
			if err := e.write(":"); err != nil {
				return err
			}
			child = v.object[key]
		} else {
			child = v.array[i]
		}
		if err := chargeNode(e.limits, &e.nodes, depth+1); err != nil {
			return err
		}
		if err := e.value(child, depth+1); err != nil {
			return err
		}
	}
	return e.write(end)
}

// CanonicalDeclaredSet returns owned canonical bytes for a declared set of distinct values.
func CanonicalDeclaredSet(values []Value, limits Limits) ([]byte, error) {
	if err := limits.validate(); err != nil {
		return nil, err
	}
	if len(values) > limits.MaxContainerMembers {
		return nil, CodecError{memberLimit}
	}
	total := 2 + max(0, len(values)-1)
	if total > limits.MaxInputBytes {
		return nil, CodecError{inputLimit}
	}
	e := encodeState{limits: limits, nodes: 1, excess: inputLimit}
	members := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	duplicate := false
	for _, value := range values {
		e.budget, e.out = limits.MaxInputBytes-total, e.out[:0]
		if err := chargeNode(e.limits, &e.nodes, 2); err != nil {
			return nil, err
		}
		if err := e.value(value, 2); err != nil {
			return nil, err
		}
		member := string(e.out)
		duplicate = duplicate || seen[member]
		seen[member] = true
		members = append(members, member)
		total += len(member)
	}
	if duplicate {
		return nil, CodecError{duplicateField}
	}
	if total > limits.MaxCanonicalBytes {
		return nil, CodecError{canonicalLimit}
	}
	slices.Sort(members)
	return []byte("[" + strings.Join(members, ",") + "]"), nil
}

// String returns the fixed diagnostic text.
func (Limits) String() string { return "Limits" }

// GoString returns the fixed diagnostic text.
func (Limits) GoString() string { return "Limits" }

// Format writes only the fixed diagnostic text.
func (Limits) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Limits") }

// String returns the fixed diagnostic text.
func (Timestamp) String() string { return "Timestamp" }

// GoString returns the fixed diagnostic text.
func (Timestamp) GoString() string { return "Timestamp" }

// Format writes only the fixed diagnostic text.
func (Timestamp) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Timestamp") }

// String returns the fixed diagnostic text.
func (Commitment) String() string { return "Commitment" }

// GoString returns the fixed diagnostic text.
func (Commitment) GoString() string { return "Commitment" }

// Format writes only the fixed diagnostic text.
func (Commitment) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Commitment") }

// String returns the fixed diagnostic text.
func (LegacyBaselineAlias) String() string { return "LegacyBaselineAlias" }

// GoString returns the fixed diagnostic text.
func (LegacyBaselineAlias) GoString() string { return "LegacyBaselineAlias" }

// Format writes only the fixed diagnostic text.
func (LegacyBaselineAlias) Format(s fmt.State, _ rune) {
	_, _ = io.WriteString(s, "LegacyBaselineAlias")
}

// String returns the fixed diagnostic text.
func (Decimal) String() string { return "Decimal" }

// GoString returns the fixed diagnostic text.
func (Decimal) GoString() string { return "Decimal" }

// Format writes only the fixed diagnostic text.
func (Decimal) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Decimal") }

// String returns the fixed diagnostic text.
func (Value) String() string { return "Value" }

// GoString returns the fixed diagnostic text.
func (Value) GoString() string { return "Value" }

// Format writes only the fixed diagnostic text.
func (Value) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "Value") }
