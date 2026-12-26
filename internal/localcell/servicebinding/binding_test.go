package servicebinding

import (
	"strconv"
	"strings"
	"testing"
)

const (
	bindingTestGeneration = "stable-7-0123456789abcdef"
	bindingTestGood       = `{"version":1,"generation":"stable-7-0123456789abcdef","activation_revision":3,"record_revision":4}`
	bindingTestGreatest   = "18446744073709551615"
)

func bindingTestRefused(t *testing.T, name, raw string) {
	t.Helper()
	if record, ok := Decode([]byte(raw)); ok || record != (Record{}) {
		t.Errorf("%s was not refused", name)
	}
}

// bindingTestWith replaces one part of the good bytes.
func bindingTestWith(t *testing.T, old, next string) string {
	t.Helper()
	if strings.Count(bindingTestGood, old) != 1 {
		t.Fatalf("the good bytes do not hold %q once", old)
	}
	return strings.Replace(bindingTestGood, old, next, 1)
}

func TestBindingRoundTrip(t *testing.T) {
	for raw, record := range map[string]Record{
		bindingTestGood: {Generation: bindingTestGeneration, ActivationRevision: 3, Revision: 4},
		`{"version":1,"generation":"stable-18446744073709551615-fedcba9876543210","activation_revision":18446744073709551615,"record_revision":18446744073709551615}`: {
			Generation: "stable-18446744073709551615-fedcba9876543210", ActivationRevision: 1<<64 - 1, Revision: 1<<64 - 1,
		},
	} {
		if got, ok := Encode(record); !ok || string(got) != raw {
			t.Fatalf("Encode gives %q, want %q", got, raw)
		}
		if got, ok := Decode([]byte(raw)); !ok || got != record {
			t.Fatalf("Decode gives %+v and %v, want %+v", got, ok, record)
		}
	}
}

func TestBindingMembers(t *testing.T) {
	members := []struct{ name, value, other string }{
		{"version", "1", "2"}, {"generation", `"` + bindingTestGeneration + `"`, `"stable-8-0123456789abcdef"`},
		{"activation_revision", "3", "5"}, {"record_revision", "4", "6"},
	}
	var all []string
	for _, member := range members {
		all = append(all, `"`+member.name+`":`+member.value)
	}
	object := func(members ...string) string { return "{" + strings.Join(members, ",") + "}" }
	if object(all...) != bindingTestGood {
		t.Fatal("the fixture's members do not make the good bytes")
	}
	for i, member := range members {
		others := append(append([]string{}, all[:i]...), all[i+1:]...)
		bindingTestRefused(t, "a missing "+member.name, object(others...))
		bindingTestRefused(t, "a repeated "+member.name, object(append([]string{all[i]}, all...)...))
		bindingTestRefused(t, "a second "+member.name+" with another value", object(append([]string{`"` + member.name + `":` + member.other}, all...)...))
		for _, name := range []string{strings.ToUpper(member.name), strings.ToUpper(member.name[:1]) + member.name[1:]} {
			bindingTestRefused(t, "the member "+name, object(append(others, `"`+name+`":`+member.value)...))
			bindingTestRefused(t, "the member "+name+" beside its right form", object(append([]string{`"` + name + `":` + member.value}, all...)...))
		}
	}
	for _, name := range []string{"other", "", "installation_id", "root", "binding_revision"} {
		bindingTestRefused(t, "the unknown member "+strconv.Quote(name), object(append([]string{`"` + name + `":1`}, all...)...))
	}
}

func TestBindingValues(t *testing.T) {
	for _, value := range []string{"0", "2", `"1"`, "1.0", "1e0", "-1", "null", "true", "[1]", `{"version":1}`} {
		bindingTestRefused(t, "version "+value, bindingTestWith(t, `"version":1`, `"version":`+value))
	}
	for _, member := range []string{`"activation_revision":3`, `"record_revision":4`} {
		name, _, _ := strings.Cut(member, ":")
		for _, value := range []string{"0", "-0", "-1", "1.0", "1e1", `"1"`, `""`, "null", "true", "[]", "[1]", "{}", "18446744073709551616"} {
			bindingTestRefused(t, name+" "+value, bindingTestWith(t, member, name+":"+value))
		}
	}
	for _, value := range []string{"null", "7", `""`, "[]", `["` + bindingTestGeneration + `"]`, "{}"} {
		bindingTestRefused(t, "generation "+value, bindingTestWith(t, `"`+bindingTestGeneration+`"`, value))
	}
}

func TestBindingGreatestRevisions(t *testing.T) {
	for _, value := range []string{bindingTestGreatest, "18446744073709551614"} {
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			t.Fatal("the fixture's number is no revision")
		}
		for raw, record := range map[string]Record{
			bindingTestWith(t, `"activation_revision":3`, `"activation_revision":`+value): {Generation: bindingTestGeneration, ActivationRevision: n, Revision: 4},
			bindingTestWith(t, `"record_revision":4`, `"record_revision":`+value):         {Generation: bindingTestGeneration, ActivationRevision: 3, Revision: n},
		} {
			if got, ok := Encode(record); !ok || string(got) != raw {
				t.Errorf("Encode gives %q, want %q", got, raw)
			}
			if got, ok := Decode([]byte(raw)); !ok || got != record {
				t.Errorf("Decode gives %+v and %v, want %+v", got, ok, record)
			}
		}
	}
}

func TestBindingGenerationName(t *testing.T) {
	const digest = "0123456789abcdef"
	for name, want := range map[string]bool{
		"stable-1-" + digest: true, "stable-9-" + digest: true, "stable-10-ffffffffffffffff": true,
		"stable-12345678901234567890-" + digest:  true,
		"stable-0-" + digest:                     false,
		"stable-01-" + digest:                    false,
		"stable--" + digest:                      false,
		"stable-123456789012345678901-" + digest: false,
		"stable-1a-" + digest:                    false,
		"stable-1-" + digest[:15]:                false,
		"stable-1-" + digest + "0":               false,
		"stable-1-" + digest[:15] + "g":          false,
		"stable-1-0123456789ABCDEF":              false,
		"stable-1":                               false,
		"stable-1-":                              false,
		"Stable-1-" + digest:                     false,
		"beta-1-" + digest:                       false,
		"-1-" + digest:                           false,
		"1-" + digest:                            false,
		"stable-1-" + digest + "\n":              false,
		"\nstable-1-" + digest:                   false,
		"stable-1-" + digest + "-" + digest:      false,
		"stable-1/" + digest:                     false,
		"stable-1-01234567/9abcdef":              false,
		"..":                                     false,
		"../stable-1-" + digest:                  false,
		"":                                       false,
	} {
		if ValidGeneration(name) != want {
			t.Errorf("ValidGeneration(%q) is not %v", name, want)
		}
		record := Record{Generation: name, ActivationRevision: 3, Revision: 4}
		if _, ok := Encode(record); ok != want {
			t.Errorf("Encode judges the name %q otherwise", name)
		}
		if got, ok := Decode([]byte(bindingTestWith(t, `"`+bindingTestGeneration+`"`, strconv.Quote(name)))); ok != want || want && got != record {
			t.Errorf("Decode judges the name %q otherwise", name)
		}
	}
}

func TestBindingBytes(t *testing.T) {
	for i := range len(bindingTestGood) {
		bindingTestRefused(t, "the first "+strconv.Itoa(i)+" bytes", bindingTestGood[:i])
	}
	for name, raw := range map[string]string{
		"a second value": bindingTestGood + bindingTestGood, "a second line": bindingTestGood + "\n1", "a trailing letter": bindingTestGood + "x",
		"a trailing brace": bindingTestGood + "}", "a trailing zero byte": bindingTestGood + "\x00", "a byte order mark": "\ufeff" + bindingTestGood,
		"an array": "[" + bindingTestGood + "]", "null": "null", "a text": `"` + bindingTestGeneration + `"`, "white space": " \n",
		"a comma after the last member": bindingTestWith(t, "4}", "4,}"), "no comma": bindingTestWith(t, `1,"generation"`, `1 "generation"`),
	} {
		bindingTestRefused(t, name, raw)
	}
	if _, ok := Decode([]byte(bindingTestGood + " \t\r\n")); !ok {
		t.Error("white space after the object was refused")
	}
}

func TestBindingSize(t *testing.T) {
	filled := bindingTestGood + strings.Repeat(" ", MaxBytes-len(bindingTestGood))
	if _, ok := Decode([]byte(filled)); !ok || len(filled) != 4096 {
		t.Fatal("bytes at the limit were refused")
	}
	bindingTestRefused(t, "one byte over the limit", filled+" ")
}

func TestBindingText(t *testing.T) {
	for name, bad := range map[string]string{"invalid UTF-8": "\xff", "a lone surrogate": `\ud800`, "a low surrogate": `\udc00`} {
		bindingTestRefused(t, name+" in the generation", bindingTestWith(t, "stable-7", "stable-7"+bad))
		bindingTestRefused(t, name+" in a member's name", bindingTestWith(t, "record_revision", "record_revision"+bad))
		bindingTestRefused(t, name+" in one more member", bindingTestWith(t, `{"version"`, `{"`+bad+`":1,"version"`))
	}
}

func TestBindingEncodeRefuses(t *testing.T) {
	good := Record{Generation: bindingTestGeneration, ActivationRevision: 3, Revision: 4}
	if raw, ok := Encode(good); !ok || string(raw) != bindingTestGood {
		t.Fatal("Encode refuses the good record")
	}
	for name, change := range map[string]func(*Record){
		"no activation revision": func(r *Record) { r.ActivationRevision = 0 },
		"no own revision":        func(r *Record) { r.Revision = 0 },
		"no generation":          func(r *Record) { r.Generation = "" },
		"a bad name":             func(r *Record) { r.Generation = `stable-7-0123456789abcdef","x":"` },
	} {
		record := good
		change(&record)
		if raw, ok := Encode(record); ok || raw != nil {
			t.Errorf("Encode does not refuse %s", name)
		}
	}
}
