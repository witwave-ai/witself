package pgstage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func installedPackages() (map[string]string, error) {
	raw, err := exec.Command("/usr/bin/dpkg-query", "-W", "-f=${db:Status-Status}\\t${binary:Package}\\t${Version}\\n").Output()
	if err != nil {
		return nil, err
	}
	packages := map[string]string{}
	for line := range strings.Lines(string(raw)) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(fields) != 3 {
			return nil, errors.New("invalid installed package row")
		}
		if fields[0] == "installed" {
			packages[fields[1]] = fields[2]
		}
	}
	return packages, nil
}

func recordBuild(out, builder string, p buildPins, windows string) (buildRecord, error) {
	disabled := false
	b := buildRecord{Builder: builder, SourceName: p.Source.Name, SourceSHA256: p.Source.SHA256, SourceDateEpoch: p.Epoch, CurrentMinor: p.CurrentMinor,
		ICU: &disabled, ToolVersions: map[string]string{}, SystemLibPQ: absent}
	locator, err := readRecord[struct {
		URL    string `json:"url"`
		SHA256 string `json:"sha256"`
		Major  int    `json:"major"`
	}](windows)
	if err != nil || locator.Major != sourceMajor {
		return b, errors.New("invalid Windows locator")
	}
	b.WindowsLocator = locator.URL
	b.Layout, err = readRecord[layoutRecord](filepath.Join(out, "layout.json"))
	if err != nil {
		return b, err
	}
	if err := validateLayout(b.Layout); err != nil {
		return b, err
	}
	b.ISA, err = programLine(b.Layout.CC, "-dumpmachine")
	if err != nil {
		return b, err
	}
	glibc, err := programLine("/usr/bin/getconf", "GNU_LIBC_VERSION")
	if err != nil {
		return b, err
	}
	b.Glibc = strings.TrimPrefix(glibc, "glibc ")
	libs, err := exec.Command("/sbin/ldconfig", "-p").Output()
	if err != nil {
		return b, err
	}
	if strings.Contains(string(libs), "libpq.so.") {
		b.SystemLibPQ = present
	}
	switch builder {
	case floor:
		if b.Glibc != floorGlibc || b.SystemLibPQ != absent {
			return b, errors.New("unexpected floor system")
		}
		b.ImageDigest = strings.TrimPrefix(p.Image, "ubuntu@")
		b.PackageSnapshot = p.Snapshot
	case native:
		if b.Glibc != nativeGlibc || b.SystemLibPQ != present {
			return b, errors.New("unexpected native system")
		}
	default:
		return b, errors.New("unknown builder")
	}
	b.Packages, err = installedPackages()
	if err != nil {
		return b, err
	}
	for _, tool := range []string{"gcc", "make", "ld", "as", "tar", "dpkg-query"} {
		b.ToolVersions[tool], err = programLine("/usr/bin/"+tool, "--version")
		if err != nil {
			return b, err
		}
	}
	b.CompilerVersion = b.ToolVersions["gcc"]
	return b, nil
}

func programVersion(file string) (string, error) {
	line, err := programLine(file, "--version")
	version, ok := strings.CutPrefix(line, filepath.Base(file)+" (PostgreSQL) ")
	if err != nil || !ok {
		return "", errors.New("program version unavailable")
	}
	return version, nil
}

// Prepare materializes the closed install selection and writes build evidence.
func Prepare(out, builder, pins, windows string) error {
	p, err := readPins(pins)
	if err != nil {
		return err
	}
	roles, err := installRoles()
	if err != nil {
		return err
	}
	rows, err := notices()
	if err != nil {
		return err
	}
	b, err := recordBuild(out, builder, p, windows)
	if err != nil {
		return err
	}
	return (preparation{roles: roles, zones: timezoneCount, notices: rows, build: b, version: programVersion}).run(out)
}

func relocatedTree(prefix string) string {
	return filepath.Join(prefix, "payload", generation, "postgresql")
}

// Index checks the packed archive and writes the phase B native test selection.
func Index(out string) error {
	if err := checkPrepared(out); err != nil {
		return err
	}
	art := filepath.Join(out, "artifacts")
	archive, _, err := trust.InspectArchive(context.Background(), filepath.Join(art, archiveName), "zip")
	if err != nil {
		return err
	}
	second := filepath.Join(out, "prefix b")
	s := artifactSelection{Phase: phaseB, Inventory: "inventory.json", Aliases: "aliases.json", Build: "build.json", SchemaTarget: schemaTarget,
		Archive:    &archiveSelection{File: archiveName, Size: archive.Size, SHA256: archive.SHA256},
		Relocation: &relocationSelection{Prefixes: []string{filepath.Join(out, "prefix-a"), second}, Generation: generation, SelectedBin: filepath.Join(relocatedTree(second), "postgresql/bin")}}
	if err := writeRecord(filepath.Join(art, artifactIndex), s); err != nil {
		return err
	}
	n, err := loadNativeInputs(art, phaseB)
	if err != nil {
		return err
	}
	return inspectStageArchive(context.Background(), n.archive, archive, n.inventory)
}

// VerifyCopy writes the publication receipt for a matching copy of the tested ZIP.
func VerifyCopy(out, file string, w io.Writer) error {
	n, err := loadNativeInputs(filepath.Join(out, "artifacts"), phaseB)
	if err != nil {
		return err
	}
	a := n.selection.Archive
	info, err := os.Lstat(file)
	if err != nil || !singleStageFile(info) || uint64(info.Size()) != a.Size {
		return errors.New("archive copy size or type mismatch")
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := verifySourceDigest(f, a.SHA256); err != nil {
		return errors.New("archive copy digest mismatch")
	}
	_, err = fmt.Fprintf(w, "%s %d %s\n", a.File, a.Size, a.SHA256)
	return err
}
