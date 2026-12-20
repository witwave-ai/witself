package main

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/apppacker"
	"github.com/witwave-ai/witself/tools/internal/privatezip"
	"github.com/witwave-ai/witself/tools/internal/releaseprofile"
)

type product struct {
	program, role, prefix, format string
}

var products = map[string]product{
	"set-app":      {"witself", "", "witself-set-app_", "tar.gz"},
	"service-host": {"witself-service-host", "service_host", "witself-set-service-host_", "zip"},
	"server":       {"witself-server", "server", "witself-set-server_", "zip"},
	"worker":       {"witself-worker", "worker", "witself-set-worker_", "zip"},
}

var labelPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)

type releasePaths struct {
	program, channel, out, label string
}

func (p product) paths(args []string) (releasePaths, bool) {
	var paths releasePaths
	for len(args) != 0 {
		if len(args) < 2 || !filepath.IsAbs(args[1]) || filepath.Clean(args[1]) != args[1] {
			return paths, false
		}
		switch {
		case args[0] == "--program" && paths.program == "":
			paths.program = args[1]
		case args[0] == "--out" && paths.out == "":
			paths.out = args[1]
		case args[0] == "--channel-archive" && paths.channel == "" && p.role == "":
			paths.channel = args[1]
		default:
			return paths, false
		}
		args = args[2:]
	}
	if filepath.Base(paths.program) != p.program {
		return paths, false
	}
	tail, prefixOK := strings.CutPrefix(filepath.Base(paths.out), p.prefix)
	label, suffixOK := strings.CutSuffix(tail, "_linux_amd64."+p.format)
	if !prefixOK || !suffixOK || !labelPattern.MatchString(label) {
		return paths, false
	}
	if p.role == "" && filepath.Base(paths.channel) != "witself_"+label+"_linux_amd64.tar.gz" {
		return paths, false
	}
	paths.label = label
	return paths, true
}

func readInput(path string) ([]byte, fs.FileMode, bool) {
	return readBoundedInput(path, trust.MaxArchiveBytes)
}

func readBoundedInput(path string, limit int64) ([]byte, fs.FileMode, bool) {
	file, err := openInput(path)
	if err != nil {
		return nil, 0, false
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || info.Size() > limit {
		return nil, 0, false
	}
	data, ok := readExact(file, info.Size(), info.Mode())
	return data, info.Mode(), ok
}

func readExact(r io.Reader, size int64, mode fs.FileMode) ([]byte, bool) {
	if !mode.IsRegular() || size <= 0 || size > trust.MaxArchiveBytes {
		return nil, false
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, false
	}
	var extra [1]byte
	if n, err := r.Read(extra[:]); n != 0 || err != io.EOF {
		return nil, false
	}
	return data, true
}

// releaseInfo records unsigned observations about the input and output bytes.
type releaseInfo struct {
	linkerFlags          string
	InputName            string `json:"input_name"`
	InputSize            int    `json:"input_size"`
	InputMode            string `json:"input_mode"`
	InputSHA256          string `json:"input_sha256"`
	ChannelArchiveName   string `json:"channel_archive_name,omitempty"`
	ChannelArchiveSHA256 string `json:"channel_archive_sha256,omitempty"`
	ChannelMemberSHA256  string `json:"channel_member_sha256,omitempty"`
	MainPackagePath      string `json:"main_package_path"`
	GoVersion            string `json:"go_version"`
	MainModuleVersion    string `json:"main_module_version"`
	VersionLabel         string `json:"version_label"`
	GOOS                 string `json:"goos"`
	GOARCH               string `json:"goarch"`
	VCSRevision          string `json:"vcs_revision"`
	VCSTime              string `json:"vcs_time"`
	VCSModified          string `json:"vcs_modified"`
	OutputName           string `json:"output_name"`
	OutputSize           int    `json:"output_size"`
	OutputSHA256         string `json:"output_sha256"`
}

func buildRecord(info *debug.BuildInfo) releaseInfo {
	record := releaseInfo{MainPackagePath: info.Path, GoVersion: info.GoVersion, MainModuleVersion: info.Main.Version}
	for _, setting := range info.Settings {
		switch setting.Key {
		case "GOOS":
			record.GOOS = setting.Value
		case "GOARCH":
			record.GOARCH = setting.Value
		case "vcs.revision":
			record.VCSRevision = setting.Value
		case "vcs.time":
			record.VCSTime = setting.Value
		case "vcs.modified":
			record.VCSModified = setting.Value
		case "-ldflags":
			record.linkerFlags = setting.Value
		}
	}
	return record
}

func executable(h elf.FileHeader) bool {
	return h.Class == elf.ELFCLASS64 && h.Data == elf.ELFDATA2LSB && h.Machine == elf.EM_X86_64 &&
		(h.Type == elf.ET_EXEC || h.Type == elf.ET_DYN)
}

func (p product) inspect(data []byte) (releaseInfo, bool) {
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil || !executable(f.FileHeader) {
		return releaseInfo{}, false
	}
	info, err := buildinfo.Read(bytes.NewReader(data))
	if err != nil || info.Path != "github.com/witwave-ai/witself/cmd/"+p.program {
		return releaseInfo{}, false
	}
	record := buildRecord(info)
	return record, record.GOOS == "linux" && record.GOARCH == "amd64"
}

func digest(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func inputMode(mode os.FileMode) string {
	bits := mode.Perm()
	if mode&os.ModeSetuid != 0 {
		bits |= 04000
	}
	if mode&os.ModeSetgid != 0 {
		bits |= 02000
	}
	if mode&os.ModeSticky != 0 {
		bits |= 01000
	}
	return fmt.Sprintf("%04o", bits)
}

func (p product) pack(members []privatezip.Member) ([]byte, error) {
	if p.role == "" {
		if err := releaseprofile.Application(members); err != nil {
			return nil, err
		}
		return apppacker.Pack(members[0].Data)
	}
	if err := releaseprofile.Private(p.role, members); err != nil {
		return nil, err
	}
	return privatezip.Archive(p.role, members)
}

func (p product) release(args []string, pub publisher) bool {
	paths, ok := p.paths(args)
	if !ok {
		return false
	}
	program, mode, ok := readInput(paths.program)
	if !ok {
		return false
	}
	record, ok := p.inspect(program)
	if !ok {
		return false
	}
	record.InputName, record.InputMode = p.program, inputMode(mode)
	record.InputSize, record.InputSHA256 = len(program), digest(program)
	record.VersionLabel = paths.label
	member := p.program
	if p.role == "" {
		if !record.compareChannel(paths.channel, program) {
			return false
		}
	} else {
		member = p.role + "/" + p.program
	}
	archive, err := p.pack([]privatezip.Member{{Name: member, Mode: 0755, Data: program}})
	if err != nil {
		return false
	}
	record.OutputName = filepath.Base(paths.out)
	record.OutputSize, record.OutputSHA256 = len(archive), digest(archive)
	raw, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return false
	}
	want := trust.InventoryEntry{Path: member, Mode: "0755", Executable: true, Size: uint64(len(program)), SHA256: record.InputSHA256}
	return pub.publish(paths.out, p.format, archive, append(raw, '\n'), want, record.OutputSHA256)
}
