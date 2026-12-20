package main

import (
	"archive/tar"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

type observation struct {
	info    fs.FileInfo
	content string
}

func snapshot(t *testing.T, dir string) map[string]observation {
	t.Helper()
	files, err := os.ReadDir(dir)
	commandFileCheck(t, err)
	result := make(map[string]observation)
	for _, file := range files {
		info, err := file.Info()
		commandFileCheck(t, err)
		state := observation{info: info}
		path := filepath.Join(dir, file.Name())
		switch {
		case info.Mode().IsRegular() && info.Size() <= trust.MaxArchiveBytes:
			state.content = fixtureSum(readFixture(t, path))
		case info.Mode()&os.ModeSymlink != 0:
			state.content, err = os.Readlink(path)
			commandFileCheck(t, err)
		}
		result[file.Name()] = state
	}
	return result
}

func assertRefusal(t *testing.T, args []string) {
	t.Helper()
	refuseIn(t, filepath.Dir(args[2]), args, publisher{removeScratch: os.Remove})
}

func refuseIn(t *testing.T, dir string, args []string, pub publisher) {
	t.Helper()
	before := snapshot(t, dir)
	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- runWithPublisher(args, &stderr, pub) }()
	select {
	case result := <-done:
		if result != 1 || stderr.String() != "component-release: "+args[0]+" refused\n" {
			t.Fatal("expected fixed command refusal")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("command blocked on input")
	}
	after := snapshot(t, dir)
	if len(before) != len(after) {
		t.Fatal("refusal changed directory contents")
	}
	for name, old := range before {
		current, found := after[name]
		if !found || !os.SameFile(old.info, current.info) || old.info.Mode() != current.info.Mode() ||
			old.info.Size() != current.info.Size() || old.content != current.content {
			t.Fatal("refusal changed an existing entry")
		}
	}
}

// Separate the two comparisons with deliberately inconsistent observations.
// The command itself always computes the digest from the input bytes.
func TestChannelComparisons(t *testing.T) {
	path := filepath.Join(t.TempDir(), channelName)
	member := []byte("member")
	writeFixture(t, path, compressed(t, tarBody(t, member, nil)))
	record := releaseInfo{InputSHA256: fixtureSum(member)}
	if record.compareChannel(path, []byte("change")) {
		t.Fatal("matching digest hid different bytes")
	}
	record.InputSHA256 = fixtureSum(nil)
	if record.compareChannel(path, member) {
		t.Fatal("matching bytes hid different digest")
	}
}

func TestChannel(t *testing.T) {
	c := cases[0]
	program := buildProgram(t, mainPrefix+c.program, "linux", "amd64")
	body := tarBody(t, program, nil)
	valid := compressed(t, body)
	check := func(t *testing.T, data []byte) {
		t.Helper()
		args := c.args(t.TempDir())
		writeFixture(t, args[2], program)
		writeFixture(t, args[6], data)
		assertRefusal(t, args)
	}
	for name, edit := range map[string]func(*tar.Header){
		"contiguous":   func(h *tar.Header) { h.Typeflag = tar.TypeCont },
		"name":         func(h *tar.Header) { h.Name = "bin/witself" },
		"directory":    func(h *tar.Header) { h.Typeflag, h.Size = tar.TypeDir, 0 },
		"link":         func(h *tar.Header) { h.Typeflag, h.Size, h.Linkname = tar.TypeSymlink, 0, "other" },
		"linkname":     func(h *tar.Header) { h.Linkname = "other" },
		"mode":         func(h *tar.Header) { h.Mode = 0750 },
		"special_mode": func(h *tar.Header) { h.Mode = 04755 },
	} {
		t.Run(name, func(t *testing.T) { check(t, compressed(t, tarBody(t, program, edit))) })
	}
	changed := bytes.Clone(program)
	changed[0] ^= 1
	for name, data := range map[string][]byte{"shorter": program[:len(program)-1], "longer": append(bytes.Clone(program), 0), "different": changed} {
		t.Run(name, func(t *testing.T) { check(t, compressed(t, tarBody(t, data, nil))) })
	}
	corrupt := bytes.Clone(valid)
	corrupt[len(corrupt)-8] ^= 1
	for name, data := range map[string][]byte{
		"empty": nil, "plain": body, "checksum": corrupt, "truncated": valid[:len(valid)-1],
		"second_stream": append(bytes.Clone(valid), compressed(t, nil)...),
		"trailing_byte": append(bytes.Clone(valid), 0),
	} {
		t.Run(name, func(t *testing.T) { check(t, data) })
	}
	limit := len(program) + (1 << 20)
	atLimit := make([]byte, limit)
	copy(atLimit, body)
	for name, data := range map[string][]byte{
		"second_member": append(bytes.Clone(body[:len(body)-1024]), tarBody(t, []byte("extra"), nil)...),
		"one_block":     body[:len(body)-512], "no_blocks": body[:len(body)-1024],
		"one_short": body[:len(body)-1], "tail": append(bytes.Clone(body), 1),
		"over_limit": append(atLimit, 0),
	} {
		t.Run(name, func(t *testing.T) { check(t, compressed(t, data)) })
	}
	t.Run("metadata_over_limit", func(t *testing.T) {
		pax := tarBody(t, program, func(h *tar.Header) {
			h.Format = tar.FormatPAX
			h.PAXRecords = map[string]string{"comment": "extra metadata"}
		})
		if pax[156] != 'x' {
			t.Fatal("expected extended header")
		}
		check(t, compressed(t, append(pax, make([]byte, limit+1-len(pax))...)))
	})
	t.Run("at_limit", func(t *testing.T) {
		args := c.args(t.TempDir())
		writeFixture(t, args[2], program)
		writeFixture(t, args[6], compressed(t, atLimit))
		var stderr bytes.Buffer
		if run(args, &stderr) != 0 || stderr.Len() != 0 {
			t.Fatal("exact channel allowance refused")
		}
		c.checkOutput(t, filepath.Dir(args[2]), program)
	})
	t.Run("sparse_metadata", func(t *testing.T) {
		pax := tarBody(t, program, func(h *tar.Header) {
			h.Format = tar.FormatPAX
			h.PAXRecords = map[string]string{"ABC.sparse.numblocks": "1", "ABC.sparse.map": "0," + strconv.Itoa(len(program))}
		})
		pax = bytes.ReplaceAll(pax, []byte("ABC.sparse."), []byte("GNU.sparse."))
		h, err := tar.NewReader(bytes.NewReader(pax)).Next()
		if err != nil || h.PAXRecords["GNU.sparse.numblocks"] != "1" {
			t.Fatal("missing sparse metadata")
		}
		check(t, compressed(t, pax))
	})
	t.Run("padding", func(t *testing.T) {
		// Linked ELF sizes may already be aligned to a tar block.
		data := append(bytes.Clone(program), 0)
		if len(data)%512 == 0 {
			data = append(data, 0)
		}
		args := c.args(t.TempDir())
		writeFixture(t, args[2], data)
		padded := tarBody(t, data, nil)
		padded[512+len(data)] = 1
		writeFixture(t, args[6], compressed(t, padded))
		assertRefusal(t, args)
	})
}

func TestInputFiles(t *testing.T) {
	for _, c := range cases {
		t.Run(c.command, func(t *testing.T) {
			program := buildProgram(t, mainPrefix+c.program, "linux", "amd64")
			for index, kind := range map[int]string{2: "program", 6: "channel"} {
				if index == 6 && c.command != "set-app" {
					continue
				}
				t.Run(kind, func(t *testing.T) {
					for _, name := range []string{"renamed", "missing", "directory", "oversize", "link"} {
						t.Run(name, func(t *testing.T) {
							args := c.setup(t, program)
							path := args[index]
							other := path + ".other"
							commandFileCheck(t, os.Rename(path, other))
							switch name {
							case "renamed":
								args[index] = other
							case "directory":
								commandFileCheck(t, os.Mkdir(path, 0700))
							case "link":
								if err := os.Symlink(other, path); err != nil {
									t.Skip("symlinks unavailable")
								}
							case "oversize":
								writeFixture(t, path, nil)
								commandFileCheck(t, os.Truncate(path, trust.MaxArchiveBytes+1))
							}
							var before, after runtime.MemStats
							runtime.ReadMemStats(&before)
							assertRefusal(t, args)
							runtime.ReadMemStats(&after)
							if after.TotalAlloc-before.TotalAlloc > 64<<20 {
								t.Fatal("refusal allocated more than 64 MiB")
							}
						})
					}
				})
			}
		})
	}
}

func TestReleaseArguments(t *testing.T) {
	t.Run("empty_operation", func(t *testing.T) {
		var stderr bytes.Buffer
		if run([]string{""}, &stderr) != 1 || stderr.String() != "component-release: unknown operation refused\n" {
			t.Fatal("empty operation refusal differs")
		}
	})
	for _, c := range cases {
		t.Run(c.command, func(t *testing.T) {
			good := c.setup(t, buildProgram(t, mainPrefix+c.program, "linux", "amd64"))
			dir := filepath.Dir(good[2])
			t.Chdir(dir)
			badArgs := map[string][]string{
				"unknown":       append(slices.Clone(good), "--other", good[2]),
				"trailing":      append(slices.Clone(good), "extra"),
				"missing_value": good[:len(good)-1],
			}
			if c.command != "set-app" {
				badArgs["channel"] = append(slices.Clone(good), "--channel-archive", good[2])
			}
			for i := 1; i < len(good); i += 2 {
				name := strings.TrimPrefix(good[i], "--")
				badArgs["missing_"+name] = slices.Delete(slices.Clone(good), i, i+2)
				badArgs["duplicate_"+name] = append(slices.Clone(good), good[i:i+2]...)
				for kind, path := range map[string]string{"empty": "", "relative": filepath.Base(good[i+1]), "unclean": dir + string(filepath.Separator) + "." + string(filepath.Separator) + filepath.Base(good[i+1])} {
					args := slices.Clone(good)
					args[i+1] = path
					badArgs[kind+"_"+name] = args
				}
			}
			for name, args := range badArgs {
				t.Run(name, func(t *testing.T) {
					refuseIn(t, dir, args, publisher{removeScratch: os.Remove})
					if _, ok := products[c.command].paths(args[1:]); ok {
						t.Fatal("parser accepted malformed arguments")
					}
				})
			}
		})
	}
}
