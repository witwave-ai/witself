package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/privatezip"
	"github.com/witwave-ai/witself/tools/internal/releaseprofile"
)

const (
	version     = "12.34.5-rc.1-x"
	channelName = "witself_" + version + "_linux_amd64.tar.gz"
	mainPrefix  = "github.com/witwave-ai/witself/cmd/"
)

type productCase struct {
	command, program, member, output, format string
}

var cases = []productCase{
	{"set-app", "witself", "witself", "witself-set-app_" + version + "_linux_amd64.tar.gz", "tar.gz"},
	{"service-host", "witself-service-host", "service_host/witself-service-host", "witself-set-service-host_" + version + "_linux_amd64.zip", "zip"},
	{"server", "witself-server", "server/witself-server", "witself-set-server_" + version + "_linux_amd64.zip", "zip"},
	{"worker", "witself-worker", "worker/witself-worker", "witself-set-worker_" + version + "_linux_amd64.zip", "zip"},
}

func (c productCase) args(dir string) []string {
	args := []string{c.command, "--program", filepath.Join(dir, c.program), "--out", filepath.Join(dir, c.output)}
	if c.command == "set-app" {
		args = append(args, "--channel-archive", filepath.Join(dir, channelName))
	}
	return args
}

func buildProgram(t *testing.T, path, goos, arch string, flags ...string) []byte {
	t.Helper()
	dir := t.TempDir()
	module, pkg := path, "."
	if tail, ok := strings.CutPrefix(path, "github.com/witwave-ai/witself/"); ok {
		module, pkg = "github.com/witwave-ai/witself", "./"+tail
	}
	commandFileCheck(t, os.MkdirAll(filepath.Join(dir, pkg), 0700))
	writeFixture(t, filepath.Join(dir, "go.mod"), []byte("module "+module+"\n\ngo 1.27.0\n"))
	writeFixture(t, filepath.Join(dir, pkg, "main.go"), []byte("package main\nfunc main() {}\n"))
	out := filepath.Join(dir, "program")
	args := []string{"build", "-buildvcs=false", "-trimpath", "-ldflags=-s -w", "-o", out}
	args = append(args, flags...)
	cmd := exec.CommandContext(t.Context(), "go", append(args, pkg)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+arch, "CGO_ENABLED=0", "GOPROXY=off", "GOWORK=off")
	if err := cmd.Run(); err != nil {
		t.Fatalf("fixture build failed for %s/%s: %v", goos, arch, err)
	}
	return readFixture(t, out)
}

func readFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	commandFileCheck(t, err)
	return data
}

func writeFixture(t *testing.T, path string, data []byte) {
	t.Helper()
	commandFileCheck(t, os.WriteFile(path, data, 0644))
	commandFileCheck(t, os.Chmod(path, 0644))
}

func fixtureSum(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func tarBody(t *testing.T, data []byte, edit func(*tar.Header)) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	h := tar.Header{Name: "witself", Mode: 0755, Typeflag: tar.TypeReg, Size: int64(len(data)), Format: tar.FormatUSTAR}
	if edit != nil {
		edit(&h)
	}
	commandFileCheck(t, w.WriteHeader(&h))
	if h.Size != 0 {
		_, err := w.Write(data)
		commandFileCheck(t, err)
	}
	commandFileCheck(t, w.Close())
	return buf.Bytes()
}

func compressed(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	commandFileCheck(t, err)
	_, err = w.Write(data)
	commandFileCheck(t, err)
	commandFileCheck(t, w.Close())
	return buf.Bytes()
}

func (c productCase) setup(t *testing.T, program []byte) []string {
	t.Helper()
	args := c.args(t.TempDir())
	writeFixture(t, args[2], program)
	if c.command == "set-app" {
		writeFixture(t, args[6], compressed(t, tarBody(t, program, nil)))
	}
	return args
}

func TestRelease(t *testing.T) {
	for _, c := range cases {
		t.Run(c.command, func(t *testing.T) {
			program := buildProgram(t, mainPrefix+c.program, "linux", "amd64")
			wantNames := []string{c.program, c.output, c.output + ".info.json"}
			if c.command == "set-app" {
				wantNames = append(wantNames, channelName)
			}
			slices.Sort(wantNames)
			var first []byte
			for i := range 2 {
				args := c.setup(t, program)
				if i == 1 {
					args = append(append(slices.Clone(args[:1]), args[3:]...), args[1:3]...)
				}
				dir := filepath.Dir(args[2])
				var stderr bytes.Buffer
				if run(args, &stderr) != 0 || stderr.Len() != 0 {
					t.Fatal("valid release did not succeed silently")
				}
				raw := c.checkOutput(t, dir, program)
				entries, err := os.ReadDir(dir)
				commandFileCheck(t, err)
				var names []string
				for _, entry := range entries {
					names = append(names, entry.Name())
				}
				if !slices.Equal(names, wantNames) {
					t.Fatal("release directory entries differ")
				}
				if i == 0 {
					first = raw
				} else if !bytes.Equal(raw, first) {
					t.Fatal("repeat changed archive bytes")
				}
			}
		})
	}
}

func TestReleaseStreams(t *testing.T) {
	c := cases[3]
	program := buildProgram(t, mainPrefix+c.program, "linux", "amd64")
	for result, name := range []string{"accepted", "refused"} {
		t.Run(name, func(t *testing.T) {
			args := c.setup(t, program)
			if name == "refused" {
				writeFixture(t, args[4], []byte("existing"))
			}
			dir := t.TempDir()
			stdout, err := os.Create(filepath.Join(dir, "stdout"))
			commandFileCheck(t, err)
			defer func() { _ = stdout.Close() }()
			stderr, err := os.Create(filepath.Join(dir, "stderr"))
			commandFileCheck(t, err)
			defer func() { _ = stderr.Close() }()
			defer func(stdout, stderr *os.File) { os.Stdout, os.Stderr = stdout, stderr }(os.Stdout, os.Stderr)
			os.Stdout, os.Stderr = stdout, stderr
			if run(args, io.Discard) != result {
				t.Fatal("unexpected command result")
			}
			if len(readFixture(t, stdout.Name())) != 0 || len(readFixture(t, stderr.Name())) != 0 {
				t.Fatal("command wrote to a process stream")
			}
		})
	}
}

func TestPrivateLabel(t *testing.T) {
	c := cases[3]
	data := buildProgram(t, mainPrefix+c.program, "linux", "amd64")
	args := c.setup(t, data)
	args[4] = strings.Replace(args[4], version, "2.0.0", 1)
	commandFileCheck(t, os.Chmod(args[2], 0751))
	var stderr bytes.Buffer
	if run(args, &stderr) != 0 || stderr.Len() != 0 {
		t.Fatal("stable caller label refused")
	}
	info := readFixture(t, args[4]+".info.json")
	stat, err := os.Stat(args[2])
	commandFileCheck(t, err)
	if !bytes.Contains(info, []byte(`"version_label": "2.0.0"`)) ||
		!bytes.Contains(info, []byte(fmt.Sprintf(`"input_mode": "%04o"`, stat.Mode().Perm()))) {
		t.Fatal("caller label or observed input mode lost")
	}
}

func TestReleasePAXAndPIE(t *testing.T) {
	c := cases[0]
	program := buildProgram(t, mainPrefix+c.program, "linux", "amd64", "-buildmode=pie")
	f, err := elf.NewFile(bytes.NewReader(program))
	if err != nil || f.Type != elf.ET_DYN {
		t.Fatal("expected a position-independent executable")
	}
	args := c.setup(t, program)
	channel := compressed(t, tarBody(t, program, func(h *tar.Header) {
		h.Format = tar.FormatPAX
		h.ModTime = time.Unix(1700000000, 123456789)
	}))
	r, err := gzip.NewReader(bytes.NewReader(channel))
	commandFileCheck(t, err)
	var header [512]byte
	_, err = io.ReadFull(r, header[:])
	commandFileCheck(t, err)
	commandFileCheck(t, r.Close())
	if header[156] != 'x' {
		t.Fatal("missing PAX extended header")
	}
	writeFixture(t, args[6], channel)
	var stderr bytes.Buffer
	if run(args, &stderr) != 0 || stderr.Len() != 0 {
		t.Fatal("PAX channel or PIE program refused")
	}
	c.checkOutput(t, filepath.Dir(args[2]), program)
}

func (c productCase) checkOutput(t *testing.T, dir string, program []byte) []byte {
	t.Helper()
	out := filepath.Join(dir, c.output)
	data := readFixture(t, out)
	archive, entries, err := trust.InspectArchive(t.Context(), out, c.format)
	want := trust.InventoryEntry{Path: c.member, Size: uint64(len(program)), Mode: "0755", Executable: true, SHA256: fixtureSum(program)}
	if err != nil || archive.Name != c.output || archive.SHA256 != fixtureSum(data) || archive.Size != uint64(len(data)) ||
		len(entries) != 1 || entries[0] != want {
		t.Fatal("strict archive or inventory differs")
	}
	info, err := buildinfo.Read(bytes.NewReader(program))
	commandFileCheck(t, err)
	if info.Path == info.Main.Path {
		t.Fatal("fixture main package and module paths are equal")
	}
	stat, err := os.Stat(filepath.Join(dir, c.program))
	commandFileCheck(t, err)
	var channelFields string
	if c.command == "set-app" {
		channel := readFixture(t, filepath.Join(dir, channelName))
		channelFields = fmt.Sprintf(`
  "channel_archive_name": %q,
  "channel_archive_sha256": %q,
  "channel_member_sha256": %q,`, channelName, fixtureSum(channel), fixtureSum(program))
	}
	wantJSON := fmt.Sprintf(`{
  "input_name": %q,
  "input_size": %d,
  "input_mode": "%04o",
  "input_sha256": %q,%s
  "main_package_path": %q,
  "go_version": %q,
  "main_module_version": %q,
  "version_label": %q,
  "goos": "linux",
  "goarch": "amd64",
  "vcs_revision": "",
  "vcs_time": "",
  "vcs_modified": "",
  "output_name": %q,
  "output_size": %d,
  "output_sha256": %q
}
`, c.program, len(program), stat.Mode().Perm(), fixtureSum(program), channelFields, mainPrefix+c.program,
		info.GoVersion, info.Main.Version, version, c.output, len(data), fixtureSum(data))
	if string(readFixture(t, out+".info.json")) != wantJSON {
		t.Fatal("unsigned record fields, order or encoding differ")
	}
	return data
}

func TestBuildRecord(t *testing.T) {
	settings := []debug.BuildSetting{
		{Key: "vcs.revision", Value: "revision"}, {Key: "vcs.time", Value: "2026-01-02T03:04:05Z"}, {Key: "vcs.modified", Value: "false"},
	}
	for _, present := range []bool{false, true} {
		info := &debug.BuildInfo{Path: "other.example/cmd/program", Main: debug.Module{Path: "other.example", Version: "v1.0.1"}}
		want := releaseInfo{MainPackagePath: "other.example/cmd/program", MainModuleVersion: "v1.0.1"}
		if present {
			info.Settings = settings
			want.VCSRevision, want.VCSTime, want.VCSModified = "revision", "2026-01-02T03:04:05Z", "false"
		}
		if buildRecord(info) != want {
			t.Fatal("build record differs")
		}
	}
	if inputMode(0751|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != "7751" {
		t.Fatal("special input permission bits lost")
	}
}

func TestReleaseProfileRefusals(t *testing.T) {
	for _, c := range cases {
		t.Run(c.command, func(t *testing.T) {
			raw, err := products[c.command].pack([]privatezip.Member{{Name: "wrong/name", Mode: 0755, Data: []byte("body")}})
			if raw != nil || err != releaseprofile.ErrReleaseProfile {
				t.Fatal("packing did not propagate the release profile refusal")
			}
		})
	}
}

func TestExecutableHeader(t *testing.T) {
	good := elf.FileHeader{Class: elf.ELFCLASS64, Data: elf.ELFDATA2LSB, Machine: elf.EM_X86_64, Type: elf.ET_EXEC}
	wrongClass, wrongData := good, good
	wrongClass.Class = elf.ELFCLASS32
	wrongData.Data = elf.ELFDATA2MSB
	if !executable(good) || executable(wrongClass) || executable(wrongData) {
		t.Fatal("ELF class or byte order check differs")
	}
}

func TestReadExact(t *testing.T) {
	r := strings.NewReader("123")
	if data, ok := readExact(r, 3, os.ModeDir); data != nil || ok || r.Len() != 3 {
		t.Fatal("read attempted on nonregular input")
	}
	for _, n := range []int64{0, 2, 4, trust.MaxArchiveBytes + 1} {
		r := strings.NewReader("123")
		if data, ok := readExact(r, n, 0644); data != nil || ok || (n == 0 || n > trust.MaxArchiveBytes) && r.Len() != 3 {
			t.Fatalf("read accepted wrong length or consumed out-of-bounds input for %d", n)
		}
	}
}

func TestWrongPrograms(t *testing.T) {
	for i, c := range cases {
		t.Run(c.command, func(t *testing.T) {
			path := mainPrefix + c.program
			for _, bad := range []struct{ name, path, os, arch string }{
				{"other", mainPrefix + cases[(i+1)%len(cases)].program, "linux", "amd64"},
				{"suffix", "other.example/" + path, "linux", "amd64"},
				{"contains", "other.example/" + path + "/cmd", "linux", "amd64"},
				{"prefix", path + "/extra", "linux", "amd64"},
				{"os", path, "freebsd", "amd64"},
				{"arch", path, "linux", "arm64"},
			} {
				t.Run(bad.name, func(t *testing.T) {
					assertRefusal(t, c.setup(t, buildProgram(t, bad.path, bad.os, bad.arch)))
				})
			}
			for name, data := range map[string][]byte{
				"empty": nil, "script": []byte("#!/bin/sh\nexit 0\n"), "non_go": []byte(commandELF(t, "program")),
			} {
				t.Run(name, func(t *testing.T) { assertRefusal(t, c.setup(t, data)) })
			}
			t.Run("isolated", func(t *testing.T) {
				good := buildProgram(t, path, "linux", "amd64")
				for _, bad := range []struct {
					name    string
					machine elf.Machine
					kind    elf.Type
					arch    string
				}{
					{"machine", elf.EM_AARCH64, elf.ET_EXEC, "amd64"},
					{"rel", elf.EM_X86_64, elf.ET_REL, "amd64"},
					{"core", elf.EM_X86_64, elf.ET_CORE, "amd64"},
					{"goarch", elf.EM_X86_64, elf.ET_EXEC, "arm64"},
				} {
					t.Run(bad.name, func(t *testing.T) {
						data := bytes.Clone(good)
						binary.LittleEndian.PutUint16(data[16:], uint16(bad.kind))
						binary.LittleEndian.PutUint16(data[18:], uint16(bad.machine))
						if bad.arch != "amd64" {
							original, err := elf.NewFile(bytes.NewReader(good))
							commandFileCheck(t, err)
							section := original.Section(".go.buildinfo")
							if section == nil {
								t.Fatal("missing build info section")
							}
							settings := data[section.Offset : section.Offset+section.Size]
							offset := bytes.Index(settings, []byte("GOARCH=amd64"))
							if offset < 0 {
								t.Fatal("missing architecture setting")
							}
							copy(settings[offset:], "GOARCH=arm64")
						}
						f, err := elf.NewFile(bytes.NewReader(data))
						if err != nil || f.Class != elf.ELFCLASS64 || f.Data != elf.ELFDATA2LSB || f.Machine != bad.machine || f.Type != bad.kind {
							t.Fatal("ELF mutation changed an unintended field")
						}
						info, err := buildinfo.Read(bytes.NewReader(data))
						if err != nil || info.Path != path || !slices.Contains(info.Settings, debug.BuildSetting{Key: "GOOS", Value: "linux"}) ||
							!slices.Contains(info.Settings, debug.BuildSetting{Key: "GOARCH", Value: bad.arch}) {
							t.Fatal("Go mutation did not preserve the intended settings")
						}
						assertRefusal(t, c.setup(t, data))
					})
				}
			})
		})
	}
}
