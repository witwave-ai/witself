package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/privatezip"
)

func swapSetFile(t *testing.T, path string, data []byte) {
	t.Helper()
	commandFileCheck(t, os.Remove(path))
	writeFixture(t, path, data)
}

func (f setFixture) streams(t *testing.T) {
	capture, err := os.CreateTemp(t.TempDir(), "streams")
	commandFileCheck(t, err)
	defer func() { commandFileCheck(t, capture.Close()) }()
	defer func(out, err *os.File) { os.Stdout, os.Stderr = out, err }(os.Stdout, os.Stderr)
	os.Stdout, os.Stderr = capture, capture
	files := f.files.fresh(t)
	setSuccess(t, files.args(), files["--out"])
	files = f.files.fresh(t)
	files["--tag"] = "invalid"
	files.refuse(t, "arguments")
	if len(readFixture(t, capture.Name())) != 0 {
		t.Fatal("set wrote to a process stream")
	}
}

func (f setFixture) changes(t *testing.T) {
	c := setCases[3]
	changed := slices.Clone(f.programs["worker"])
	// Alter ELF identification padding, leaving the section table and all
	// build settings intact. The replacement must pass on its own digest.
	changed[9] ^= 1
	if !products["worker"].programMatches(changed, trust.InventoryEntry{SHA256: fixtureSum(changed)}, setOptions{
		tag: f.files["--tag"], commit: f.files["--commit"],
	}) {
		t.Fatal("replacement is not an otherwise eligible program")
	}
	replacement := setZip(t, c.role, privatezip.Member{Name: c.member, Mode: 0755, Data: changed})
	original := readFixture(t, f.files[c.flag])
	if len(original) != len(replacement) || bytes.Equal(original, replacement) {
		t.Fatal("invalid replacement fixture")
	}
	for _, when := range []string{"during", "after", "different_size"} {
		t.Run(when, func(t *testing.T) {
			files := f.files.fresh(t)
			files.put(t, c.flag, c.name, original)
			cmd := newSetCommand()
			replaced := false
			cmd.readProgram = func(path string, archive trust.Archive, entry trust.InventoryEntry) ([]byte, bool) {
				if path != files[c.flag] {
					return readProgram(path, archive, entry)
				}
				if when == "different_size" {
					// A trailing byte leaves the ZIP readable. Restore the original
					// before the rebuild so only the reopen size check can catch it.
					swapSetFile(t, path, append(slices.Clone(original), 0))
					data, ok := readProgram(path, archive, entry)
					swapSetFile(t, path, original)
					replaced = true
					return data, ok
				}
				if when == "during" {
					swapSetFile(t, path, replacement)
				}
				data, ok := readProgram(path, archive, entry)
				if when == "during" {
					swapSetFile(t, path, original)
					if !ok || !bytes.Equal(data, changed) {
						t.Fatal("replacement program was not read")
					}
				} else {
					if !ok || !bytes.Equal(data, f.programs["worker"]) {
						t.Fatal("original program was not read")
					}
					swapSetFile(t, path, replacement)
				}
				replaced = true
				return data, ok
			}
			where := "archive"
			if when == "during" {
				where = "program"
			}
			var stderr bytes.Buffer
			result := cmd.run(files.args()[1:], &stderr, publisher{removeScratch: os.Remove})
			if !replaced {
				t.Fatal("replacement did not run")
			}
			expectSetRefusal(t, where, result, &stderr)
			assertEmptyCommandDestination(t, files["--out"])
		})
	}

	t.Run("inputs", func(t *testing.T) {
		files := f.files.fresh(t)
		before := setSuccess(t, files.args(), files["--out"])
		other := files.fresh(t)
		flags := []string{"--checksums", "--sbom", "--license", "--delegation"}
		for _, flag := range flags {
			other.put(t, flag, filepath.Base(files[flag]), readFixture(t, files[flag]))
		}
		cmd := newSetCommand()
		reads := 0
		cmd.readInputs = func(o setOptions) (setInputs, bool) {
			reads++
			in, ok := o.readInputs()
			for _, flag := range flags {
				swapSetFile(t, other[flag], []byte("replacement"))
			}
			return in, ok
		}
		var stderr bytes.Buffer
		if cmd.run(other.args()[1:], &stderr, publisher{removeScratch: os.Remove}) != 0 || stderr.Len() != 0 || reads != 1 ||
			!bytes.Equal(before, readFixture(t, other["--out"])) ||
			!bytes.Equal(readFixture(t, files["--out"]+".info.json"), readFixture(t, other["--out"]+".info.json")) {
			t.Fatal("later input replacement affected output")
		}
	})
}

func (f setFixture) output(t *testing.T) {
	t.Run("record_fields", func(t *testing.T) {
		files := f.files.fresh(t)
		setSuccess(t, files.args(), files["--out"])
		var record map[string]json.RawMessage
		commandFileCheck(t, json.Unmarshal(readFixture(t, files["--out"]+".info.json"), &record))
		if !slices.Equal(slices.Sorted(maps.Keys(record)), []string{
			"archives", "checksums_sha256", "checksums_size", "commit", "delegation_sha256", "go_version",
			"release_tag", "remaining_bytes", "schema_target", "sha256", "size", "two_generation_remaining_bytes",
			"unpacked_bytes", "vcs_revision",
		}) {
			t.Fatal("unexpected set record fields")
		}
		var archives []map[string]json.RawMessage
		commandFileCheck(t, json.Unmarshal(record["archives"], &archives))
		if len(archives) == 0 || !slices.Equal(slices.Sorted(maps.Keys(archives[0])), []string{
			"files", "name", "role", "sha256", "size", "unpacked_bytes",
		}) {
			t.Fatal("unexpected archive record fields")
		}
	})
	for _, kind := range []string{"set", "record", "first_link", "second_link", "first_write", "second_write", "bad_set", "bad_record", "cleanup"} {
		t.Run(kind, func(t *testing.T) {
			files := f.files.fresh(t)
			out := files["--out"]
			dir, record := filepath.Dir(out), out+".info.json"
			var occupied string
			var original os.FileInfo
			compete := func(path string) {
				occupied = path
				writeFixture(t, path, []byte("existing"))
				var err error
				original, err = os.Lstat(path)
				commandFileCheck(t, err)
			}
			if kind == "set" {
				compete(out)
			}
			if kind == "record" {
				compete(record)
			}
			writes, links := 0, 0
			pub := publisher{
				write: func(dir string, raw []byte) (string, error) {
					writes++
					if writes == 1 && kind == "first_write" || writes == 2 && kind == "second_write" {
						return "", os.ErrPermission
					}
					if writes == 1 && kind == "bad_set" || writes == 2 && kind == "bad_record" {
						raw = slices.Clone(raw)
						raw[0] ^= 1
					}
					return writeScratch(dir, raw)
				},
				beforeLink: func(path string) {
					links++
					if links == 1 && path != record || links == 2 && path != out {
						t.Fatal("incorrect link order")
					}
					if links == 1 && kind == "first_link" || links == 2 && kind == "second_link" {
						compete(path)
					}
				},
				removeScratch: func(path string) error {
					if kind == "cleanup" && links == 2 {
						return os.ErrPermission
					}
					return os.Remove(path)
				},
			}
			var stderr bytes.Buffer
			expectSetRefusal(t, "output", runWithPublisher(files.args(), &stderr, pub), &stderr)
			entries, err := os.ReadDir(dir)
			commandFileCheck(t, err)
			if kind == "cleanup" {
				if len(entries) != 4 || links != 2 {
					t.Fatal("unexpected cleanup failure state")
				}
				f.checkOutput(t, files, readFixture(t, out))
				return
			}
			if occupied != "" {
				current, err := os.Lstat(occupied)
				if err != nil || len(entries) != 1 || !os.SameFile(original, current) || string(readFixture(t, occupied)) != "existing" {
					t.Fatal("failed output changed a preexisting file")
				}
			} else if len(entries) != 0 || links != 0 {
				t.Fatal("failed write or scratch check left output")
			}
			expected := map[string]int{"first_link": 1, "second_link": 2}
			if links != expected[kind] || writes != map[string]int{
				"first_link": 2, "second_link": 2, "first_write": 1, "second_write": 2, "bad_set": 1, "bad_record": 2,
			}[kind] {
				t.Fatal("output failure occurred at the wrong step")
			}
		})
	}
}
