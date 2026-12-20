package main

import (
	"bytes"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func (f setFixture) checksums(t *testing.T) {
	lines := f.files.sums(t)
	raw := strings.Join(lines, "")
	bad := func(t *testing.T, body string) {
		t.Helper()
		files := f.files.fresh(t)
		files.put(t, "--checksums", "component-set-checksums.txt", []byte(body))
		files.refuse(t, "checksums")
	}
	for i, name := range []string{"app", "host", "server", "worker", "postgres", "sbom", "license"} {
		t.Run(name, func(t *testing.T) {
			t.Run("missing", func(t *testing.T) {
				bad(t, strings.Join(slices.Delete(slices.Clone(lines), i, i+1), ""))
			})
			t.Run("duplicate", func(t *testing.T) {
				bad(t, raw+lines[i])
			})
			t.Run("digest", func(t *testing.T) {
				bad(t, strings.Replace(raw, lines[i], fixtureSum(nil)+lines[i][64:], 1))
			})
		})
	}
	t.Run("basename", func(t *testing.T) {
		files := f.files.fresh(t)
		files.put(t, "--checksums", "checksums.txt", []byte(raw))
		files.refuse(t, "checksums")
	})
	sum := strings.Repeat("a", 64)
	line := sum + "  other.txt\n"
	for name, extra := range map[string]string{
		"set": sum + "  component-set.json\n", "envelope": sum + "  component-set.json.sig.json\n",
		"prefix": sum + "  component-set.jsonanything\n", "unrelated_twice": line + line,
		"blank": "\n", "empty_name": sum + "  \n", "short": line[1:], "long": "0" + line,
		"upper": "A" + line[1:], "nonhex": "g" + line[1:], "one_space": sum + " other\n",
		"three_spaces": sum + "   other\n", "tab": sum + "\t other\n", "binary": sum + " *other\n",
		"subdir": sum + "  dir/file\n", "backslash": sum + "  dir\\file\n", "dot": sum + "  .\n", "parent": sum + "  ..\n",
		"whitespace": sum + "  with space\n", "control": sum + "  name\x00\n", "crlf": sum + "  other\r\n",
	} {
		t.Run(name, func(t *testing.T) { bad(t, raw+extra) })
	}
	t.Run("newline", func(t *testing.T) { bad(t, strings.TrimSuffix(raw, "\n")) })
	t.Run("extra", func(t *testing.T) {
		files := f.files.fresh(t)
		before := setSuccess(t, files.args(), files["--out"])
		more := files.fresh(t)
		more.put(t, "--checksums", filepath.Base(files["--checksums"]), []byte(raw+line))
		after := setSuccess(t, more.args(), more["--out"])
		want := bytes.Replace(before, []byte(fixtureSum([]byte(raw))), []byte(fixtureSum([]byte(raw+line))), 1)
		if bytes.Equal(before, after) || !bytes.Equal(want, after) {
			t.Fatal("extra checksum did not change exactly the provenance digest")
		}
	})
}
