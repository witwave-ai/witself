package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/privatezip"
)

func TestWrongOutput(t *testing.T) {
	for i, c := range cases {
		t.Run(c.command, func(t *testing.T) {
			program := buildProgram(t, mainPrefix+c.program, "linux", "amd64")
			for _, name := range []string{"archive", "record", "archive_link", "record_link", "missing_directory", "role", "extension", "prefix", "suffix"} {
				t.Run(name, func(t *testing.T) {
					args := c.setup(t, program)
					out := args[4]
					switch name {
					case "archive", "record", "archive_link", "record_link":
						if strings.HasPrefix(name, "record") {
							out += ".info.json"
						}
						if strings.HasSuffix(name, "_link") {
							if err := os.Symlink("absent", out); err != nil {
								t.Skip("symlinks unavailable")
							}
						} else {
							writeFixture(t, out, []byte("existing"))
						}
					case "missing_directory":
						args[4] = filepath.Join(filepath.Dir(out), "missing", c.output)
					case "role":
						args[4] = filepath.Join(filepath.Dir(out), cases[(i+1)%len(cases)].output)
					case "extension":
						args[4] = out + ".bad"
					case "prefix":
						args[4] = filepath.Join(filepath.Dir(out), strings.TrimPrefix(c.output, products[c.command].prefix))
					case "suffix":
						args[4] = strings.TrimSuffix(out, "_linux_amd64."+c.format)
					}
					linked := false
					refuseIn(t, filepath.Dir(args[2]), args, publisher{beforeLink: func(string) { linked = true }, removeScratch: os.Remove})
					if linked {
						t.Fatal("occupied destination reached publication")
					}
				})
			}
			if c.command == "set-app" {
				t.Run("mismatch", func(t *testing.T) {
					args := c.setup(t, program)
					args[4] = strings.Replace(args[4], version, "1.0.0", 1)
					assertRefusal(t, args)
				})
			}
		})
	}
}

func TestWrongLabel(t *testing.T) {
	c := cases[3]
	program := buildProgram(t, mainPrefix+c.program, "linux", "amd64")
	for _, label := range []string{"", "v1.2.3", "1.2", "1.2.3.4", "1x2x3", "1x2.3", "1.2x3", "1.2.3-", "1.2.3-a_b", "1.2.3+bad"} {
		t.Run("label_"+label, func(t *testing.T) {
			args := c.setup(t, program)
			args[4] = strings.Replace(args[4], version, label, 1)
			assertRefusal(t, args)
		})
	}
}

func TestPublishInterference(t *testing.T) {
	c := cases[2]
	program := buildProgram(t, mainPrefix+c.program, "linux", "amd64")
	for _, name := range []string{"record", "archive", "replaced_record", "remove_archive_scratch", "remove_record_scratch"} {
		t.Run(name, func(t *testing.T) {
			args := c.setup(t, program)
			out, record := args[4], args[4]+".info.json"
			dir := filepath.Dir(out)
			var competitor string
			var identity os.FileInfo
			compete := func(path string) {
				competitor = path
				writeFixture(t, path, []byte("competitor"))
				var err error
				identity, err = os.Lstat(path)
				commandFileCheck(t, err)
			}
			links := 0
			var leftover string
			pub := publisher{
				beforeLink: func(path string) {
					links++
					if links == 1 {
						if path != record {
							t.Fatal("first link must be the record")
						}
						if name == "record" {
							compete(path)
						}
						return
					}
					if path != out || links != 2 || !bytes.Contains(readFixture(t, record), []byte(c.output)) {
						t.Fatal("record missing at archive link")
					}
					switch name {
					case "archive":
						compete(out)
					case "replaced_record":
						commandFileCheck(t, os.Remove(record))
						compete(record)
						writeFixture(t, out, []byte("second competitor"))
					}
				},
				removeScratch: func(path string) error {
					if strings.HasPrefix(name, "remove_") {
						info, err := os.Stat(path)
						commandFileCheck(t, err)
						target := out
						if name == "remove_record_scratch" {
							target = record
						}
						final, err := os.Stat(target)
						commandFileCheck(t, err)
						if os.SameFile(info, final) {
							leftover = path
							return os.ErrPermission
						}
					}
					return os.Remove(path)
				},
			}
			var stderr bytes.Buffer
			if runWithPublisher(args, &stderr, pub) != 1 || stderr.String() != "component-release: server refused\n" {
				t.Fatal("interference did not produce the fixed refusal")
			}
			entries, err := os.ReadDir(dir)
			commandFileCheck(t, err)
			if strings.HasPrefix(name, "remove_") {
				if leftover == "" || len(entries) != 4 || links != 2 {
					t.Fatal("unexpected cleanup failure state")
				}
				c.checkOutput(t, dir, program)
				return
			}
			if identity == nil {
				t.Fatal("competitor did not run")
			}
			current, err := os.Lstat(competitor)
			if err != nil || !os.SameFile(identity, current) || string(readFixture(t, competitor)) != "competitor" {
				t.Fatal("competitor replaced or removed")
			}
			want := 2
			if name == "replaced_record" {
				want++
				if string(readFixture(t, out)) != "second competitor" {
					t.Fatal("second competitor changed")
				}
			}
			if len(entries) != want {
				t.Fatal("publication left created files behind")
			}
		})
	}
}

func TestPublishInspection(t *testing.T) {
	m := privatezip.Member{Name: "worker/witself-worker", Mode: 0755, Data: []byte("fixture")}
	for _, name := range []string{"invalid", "archive_digest", "member_digest", "size", "mode", "path", "extra"} {
		t.Run(name, func(t *testing.T) {
			members := []privatezip.Member{m}
			want := trust.InventoryEntry{Path: m.Name, Mode: "0755", Executable: true, Size: uint64(len(m.Data)), SHA256: fixtureSum(m.Data)}
			switch name {
			case "member_digest":
				want.SHA256 = fixtureSum(nil)
			case "size":
				want.Size++
			case "mode":
				members[0].Mode = 0644
			case "path":
				want.Path = "worker/other"
			case "extra":
				members = append(members, privatezip.Member{Name: "worker/z", Mode: 0644})
			}
			raw, err := privatezip.Archive("worker", members)
			commandFileCheck(t, err)
			if name == "invalid" {
				raw = raw[:10]
			}
			sum := fixtureSum(raw)
			if name == "archive_digest" {
				sum = fixtureSum(nil)
			}
			dir := t.TempDir()
			pub := publisher{removeScratch: os.Remove, beforeLink: func(string) { t.Fatal("inspection allowed publication") }}
			if pub.publish(filepath.Join(dir, "out.zip"), "zip", raw, []byte("record"), want, sum) {
				t.Fatal("invalid scratch archive accepted")
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatal("inspection left scratch files")
			}
		})
	}
}
