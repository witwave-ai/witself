// Package platformpaths derives the inventory path documents that both the
// trust tests and the rendered formula tests verify. It is test-only: it
// performs no I/O, uses only the standard library and is never imported by
// shipped code, so every route receives the same deterministic bytes.
package platformpaths

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// Every route applies each case at the same fixed clock, tag and target.
const (
	Now  = "2026-10-27T12:00:00Z"
	Tag  = "v1.2.3"
	OS   = "linux"
	Arch = "amd64"
)

// The closed outcomes the cases expect.
const (
	Accepted = "accepted"
	Refused  = "inventory_invalid"
)

// Case is one named document and the outcome every route must return.
type Case struct {
	Name     string
	Want     string
	Document []byte
}

// Cases derives every case from the unmodified positive-base and
// positive-arm64 documents. Base is the base bytes themselves. Every other
// case only moves or adds the named inventory paths, together with their exact
// ownership entries, or appends the arm64 platform record, and keeps the field
// order and formatting of the base document.
func Cases(base, arm64 []byte) ([]Case, error) {
	for name, raw := range map[string][]byte{"base": base, "arm64": arm64} {
		if err := roundTrips(raw); err != nil {
			return nil, fmt.Errorf("%s document: %w", name, err)
		}
	}
	specs := []struct {
		name  string
		want  string
		edits []edit
	}{
		{"Base", Accepted, nil},
		{"Siblings", Accepted, []edit{move("server", "x/a"), move("worker", "x/b")}},
		{"Neighbor", Accepted, []edit{move("server", "x/a"), move("worker", "x/ab")}},
		{"TwoPlatforms", Accepted, []edit{addPlatform(arm64)}},
		{"PrivateParent", Refused, []edit{move("server", "x/a"), move("worker", "x/a/b")}},
		{"PrivateChild", Refused, []edit{move("server", "x/a/b"), move("worker", "x/a")}},
		{"AppParent", Refused, []edit{move("app", "x/a"), move("server", "x/a/b")}},
		{"AppChild", Refused, []edit{move("app", "x/a/b"), move("server", "x/a")}},
		// The worker path sorts between the other two, so neither the
		// components nor the sorted paths of the related pair are adjacent.
		{"Separated", Refused, []edit{move("server", "x/a"), move("worker", "x/a-else"), move("postgresql", "x/a/b/c")}},
		{"Collision", Refused, []edit{move("server", "x/a"), move("worker", "x/a")}},
		{"Within", Refused, []edit{move("server", "x/a"), add("server", "x/a/b")}},
	}
	cases := make([]Case, 0, len(specs))
	for _, spec := range specs {
		document := bytes.Clone(base)
		if spec.edits != nil {
			var err error
			if document, err = derive(base, spec.edits); err != nil {
				return nil, fmt.Errorf("%s: %w", spec.name, err)
			}
		}
		cases = append(cases, Case{Name: spec.name, Want: spec.want, Document: document})
	}
	return cases, nil
}

type edit func(doc object) error

func derive(base []byte, edits []edit) ([]byte, error) {
	doc, err := decode(base)
	if err != nil {
		return nil, err
	}
	for _, apply := range edits {
		if err := apply(doc); err != nil {
			return nil, err
		}
	}
	return encode(doc)
}

// move gives the sole inventory entry of role's component the new path and
// replaces the old path in that component's ownership.
func move(role, path string) edit {
	return func(doc object) error {
		component, err := soleComponent(doc, role)
		if err != nil {
			return err
		}
		entries, err := component.array("inventory")
		if err != nil {
			return err
		}
		if len(entries) != 1 {
			return fmt.Errorf("%s has %d inventory entries, want 1", role, len(entries))
		}
		entry, ok := entries[0].(object)
		if !ok {
			return fmt.Errorf("%s inventory entry is not an object", role)
		}
		old, err := entry.text("path")
		if err != nil {
			return err
		}
		if err := entry.put("path", path); err != nil {
			return err
		}
		return own(component, old, path, true)
	}
}

// add appends a copy of the last inventory entry of role's component at path,
// owned in the same ownership list, keeping the inventory sum in bounds.
func add(role, path string) edit {
	return func(doc object) error {
		component, err := soleComponent(doc, role)
		if err != nil {
			return err
		}
		entries, err := component.array("inventory")
		if err != nil || len(entries) == 0 {
			return fmt.Errorf("%s has no inventory", role)
		}
		last, ok := entries[len(entries)-1].(object)
		if !ok {
			return fmt.Errorf("%s inventory entry is not an object", role)
		}
		owner, err := last.text("path")
		if err != nil {
			return err
		}
		entry := append(object(nil), last...)
		if err := entry.put("path", path); err != nil {
			return err
		}
		entries = append(entries, entry)
		if err := component.put("inventory", entries); err != nil {
			return err
		}
		if err := withinArchive(component, entries); err != nil {
			return err
		}
		return own(component, owner, path, false)
	}
}

// addPlatform appends the arm64 platform record, which must equal the base
// platform record in everything but its architecture.
func addPlatform(arm64 []byte) edit {
	return func(doc object) error {
		other, err := decode(arm64)
		if err != nil {
			return err
		}
		platforms, err := doc.array("platforms")
		if err != nil {
			return err
		}
		extra, err := other.array("platforms")
		if err != nil {
			return err
		}
		if len(platforms) != 1 || len(extra) != 1 {
			return errors.New("each source document must have exactly one platform")
		}
		basePlatform, ok := platforms[0].(object)
		armPlatform, armOK := extra[0].(object)
		if !ok || !armOK {
			return errors.New("platform record is not an object")
		}
		for _, p := range []struct {
			record object
			arch   string
		}{{basePlatform, "amd64"}, {armPlatform, "arm64"}} {
			if os, err := p.record.text("os"); err != nil || os != "linux" {
				return errors.New("platform record is not linux")
			}
			if arch, err := p.record.text("arch"); err != nil || arch != p.arch {
				return fmt.Errorf("platform record is not %s", p.arch)
			}
		}
		probe := append(object(nil), armPlatform...)
		if err := probe.put("arch", "amd64"); err != nil {
			return err
		}
		left, err := json.Marshal(probe)
		if err != nil {
			return err
		}
		right, err := json.Marshal(basePlatform)
		if err != nil {
			return err
		}
		if !bytes.Equal(left, right) {
			return errors.New("arm64 platform record differs from the base beyond its architecture")
		}
		return doc.put("platforms", append(platforms, armPlatform))
	}
}

func soleComponent(doc object, role string) (object, error) {
	platforms, err := doc.array("platforms")
	if err != nil {
		return nil, err
	}
	if len(platforms) != 1 {
		return nil, errors.New("base document must have exactly one platform")
	}
	platform, ok := platforms[0].(object)
	if !ok {
		return nil, errors.New("platform record is not an object")
	}
	components, err := platform.array("components")
	if err != nil {
		return nil, err
	}
	var found object
	for _, item := range components {
		component, ok := item.(object)
		if !ok {
			return nil, errors.New("component is not an object")
		}
		if name, err := component.text("role"); err == nil && name == role {
			if found != nil {
				return nil, fmt.Errorf("role %s is not unique", role)
			}
			found = component
		}
	}
	if found == nil {
		return nil, fmt.Errorf("role %s is missing", role)
	}
	return found, nil
}

// own replaces the single ownership occurrence of old with path or, when
// replace is false, appends path to the list holding old, so ownership stays
// exactly equal to the inventory.
func own(component object, old, path string, replace bool) error {
	ownership, err := component.object("ownership")
	if err != nil {
		return err
	}
	matches := 0
	for i := range ownership {
		list, ok := ownership[i].value.([]any)
		if !ok {
			return errors.New("ownership list is not an array")
		}
		for j, item := range list {
			if item != old {
				continue
			}
			matches++
			if replace {
				list[j] = path
			} else {
				ownership[i].value = append(list, path)
			}
		}
	}
	if matches != 1 {
		return fmt.Errorf("path is owned %d times, want 1", matches)
	}
	return nil
}

func withinArchive(component object, entries []any) error {
	archive, err := component.object("archive")
	if err != nil {
		return err
	}
	limit, err := archive.number("size")
	if err != nil {
		return err
	}
	var total uint64
	for _, item := range entries {
		entry, ok := item.(object)
		if !ok {
			return errors.New("inventory entry is not an object")
		}
		size, err := entry.number("size")
		if err != nil {
			return err
		}
		total += size
	}
	if total > limit {
		return errors.New("inventory sum exceeds the archive size")
	}
	return nil
}

// roundTrips proves the order-preserving codec reproduces raw exactly, so a
// derived document differs from its source only where an edit changed it.
func roundTrips(raw []byte) error {
	doc, err := decode(raw)
	if err != nil {
		return err
	}
	encoded, err := encode(doc)
	if err != nil {
		return err
	}
	if !bytes.Equal(encoded, raw) {
		return errors.New("document does not round-trip through the order-preserving codec")
	}
	return nil
}

type member struct {
	key   string
	value any
}

// object is a JSON object that keeps its member order.
type object []member

// MarshalJSON encodes the members in their original order.
func (o object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		key, err := json.Marshal(m.key)
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(m.value)
		if err != nil {
			return nil, err
		}
		b.Write(key)
		b.WriteByte(':')
		b.Write(value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func (o object) get(key string) (any, error) {
	for _, m := range o {
		if m.key == key {
			return m.value, nil
		}
	}
	return nil, fmt.Errorf("member %q is missing", key)
}

func (o object) put(key string, value any) error {
	for i := range o {
		if o[i].key == key {
			o[i].value = value
			return nil
		}
	}
	return fmt.Errorf("member %q is missing", key)
}

func (o object) object(key string) (object, error) {
	value, err := o.get(key)
	if err != nil {
		return nil, err
	}
	nested, ok := value.(object)
	if !ok {
		return nil, fmt.Errorf("member %q is not an object", key)
	}
	return nested, nil
}

func (o object) array(key string) ([]any, error) {
	value, err := o.get(key)
	if err != nil {
		return nil, err
	}
	list, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("member %q is not an array", key)
	}
	return list, nil
}

func (o object) text(key string) (string, error) {
	value, err := o.get(key)
	if err != nil {
		return "", err
	}
	s, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("member %q is not a string", key)
	}
	return s, nil
}

func (o object) number(key string) (uint64, error) {
	value, err := o.get(key)
	if err != nil {
		return 0, err
	}
	n, ok := value.(json.Number)
	if !ok {
		return 0, fmt.Errorf("member %q is not a number", key)
	}
	parsed, err := strconv.ParseUint(n.String(), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("member %q is not an unsigned integer", key)
	}
	return parsed, nil
}

func decode(raw []byte) (object, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	value, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("document has trailing data")
	}
	doc, ok := value.(object)
	if !ok {
		return nil, errors.New("document is not an object")
	}
	return doc, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	switch delim {
	case '{':
		o := object{}
		for dec.More() {
			keyToken, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyToken.(string)
			if !ok {
				return nil, errors.New("object key is not a string")
			}
			value, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			o = append(o, member{key: key, value: value})
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return o, nil
	case '[':
		list := []any{}
		for dec.More() {
			value, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			list = append(list, value)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return list, nil
	}
	return nil, fmt.Errorf("unexpected delimiter %v", delim)
}

func encode(doc object) ([]byte, error) {
	return json.MarshalIndent(doc, "", "  ")
}
