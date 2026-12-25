//go:build linux || darwin

package trust

import (
	"context"
	"errors"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
)

// The entry is a symbolic link directly below the root whose text names the
// activated generation's service host. It is never a selection: the journal
// alone says which generation is activated.
//
// The leaf repeats hostentry.BinaryName (internal/localcell/hostentry/mapping.go:16),
// because that package imports this one.
const (
	installationEntryName      = "witself-service-host"
	installationEntryTemporary = ".witself-service-host.next"
)

// One byte more than ValidPath allows, so a longer text cannot look complete.
const installationEntryBuffer = 1024 + 1

type installationEntryKind int

const (
	installationEntryAbsent    installationEntryKind = iota
	installationEntryValid                           // the owner's link, and its text has the shape
	installationEntryShapeless                       // the owner's link with any other text
	installationEntryForeign                         // anything else at the name
)

// The text is set for the owner's links only. A text that fills the buffer is
// cut there and never has the shape.
type installationEntryFound struct {
	kind installationEntryKind
	text string
}

func (f installationEntryFound) link() bool {
	return f.kind == installationEntryValid || f.kind == installationEntryShapeless
}

func installationEntryText(generation, host string) string {
	return "payload/" + generation + "/" + host
}

func installationEntryShape(text string) bool {
	if !ValidPath(text) || path.Clean(text) != text {
		return false
	}
	parts := strings.Split(text, "/")
	return len(parts) >= 3 && parts[0] == "payload" && validGenerationName(parts[1])
}

// readInstallationEntry is the one validator of the two names. It reads the
// link's own text below the held root and never looks at the target.
func readInstallationEntry(root *os.File, leaf string) (installationEntryFound, error) {
	var found installationEntryFound
	info, err := root.Stat()
	if err != nil {
		return found, ReasonStateIO
	}
	if !installationDirectoryInfo(info) {
		return found, ReasonEntryInvalid
	}
	var stat unix.Stat_t
	err = unix.Fstatat(int(root.Fd()), leaf, &stat, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return found, nil
	}
	if err != nil {
		return found, ReasonStateIO
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFLNK || stat.Uid != uint32(os.Geteuid()) {
		found.kind = installationEntryForeign
		return found, nil
	}
	buffer := make([]byte, installationEntryBuffer)
	n, err := unix.Readlinkat(int(root.Fd()), leaf, buffer)
	if errors.Is(err, unix.ENOENT) {
		return found, nil
	}
	if err != nil {
		return found, ReasonStateIO
	}
	found.kind, found.text = installationEntryShapeless, string(buffer[:n])
	if n < len(buffer) && installationEntryShape(found.text) {
		found.kind = installationEntryValid
	}
	return found, nil
}

// publishInstallationEntry replaces what the caller expects at the leaf, or
// nothing when expected is nil, with a link of the given text.
func publishInstallationEntry(ctx context.Context, s *writerSession, expected *string, text string) error {
	if ctx.Err() != nil {
		return ReasonStateIO
	}
	if !installationEntryShape(text) {
		return ReasonEntryInvalid
	}
	found, err := readInstallationEntry(s.dir, installationEntryName)
	if err != nil {
		return err
	}
	if expected == nil && found.kind != installationEntryAbsent || expected != nil && (!found.link() || found.text != *expected) {
		return ReasonEntryInvalid
	}
	left, err := readInstallationEntry(s.dir, installationEntryTemporary)
	if err != nil {
		return err
	}
	if left.kind == installationEntryForeign {
		return ReasonEntryInvalid
	}
	root := int(s.dir.Fd())
	if left.link() {
		if err := s.before(ctx, "entry clear"); err != nil {
			return err
		}
		if unix.Unlinkat(root, installationEntryTemporary, 0) != nil {
			return ReasonStateIO
		}
	}
	if err := s.before(ctx, "entry link"); err != nil {
		return err
	}
	if unix.Symlinkat(text, root, installationEntryTemporary) != nil {
		return ReasonStateIO
	}
	if err := s.before(ctx, "entry rename"); err != nil {
		return err
	}
	if unix.Renameat(root, installationEntryTemporary, root, installationEntryName) != nil {
		return ReasonStateIO
	}
	if err := s.before(ctx, "entry sync"); err != nil {
		return err
	}
	if s.dir.Sync() != nil {
		return ReasonStateIO
	}
	found, err = readInstallationEntry(s.dir, installationEntryName)
	if err != nil {
		return err
	}
	if !found.link() || found.text != text {
		return ReasonEntryInvalid
	}
	return nil
}

// Republish makes the root's entry name the activated generation's service
// host. It never starts or stops anything. A root whose fences are held
// answers with the session's own ReasonInstallationBusy.
func Republish(ctx context.Context, root string) error {
	return withWriterSession(ctx, root, func(s *writerSession) error {
		if err := admitWriterSession(ctx, s); err != nil {
			return err
		}
		return republishInstallationEntry(ctx, s)
	})
}

// A pending or missing activation refuses before the entry is looked at.
// Only a link of the owner is ours to replace.
func republishInstallationEntry(ctx context.Context, s *writerSession) error {
	journal, err := loadHandoff(s.root)
	if err != nil {
		return err
	}
	var active string
	for name, record := range journal.Generations {
		switch record.State {
		case "activating":
			return ReasonHandoffTransition
		case "activated":
			active = name
		}
	}
	if active == "" {
		return ReasonHandoffTransition
	}
	g, err := LoadGeneration(s.root, active)
	if err != nil {
		return err
	}
	text := installationEntryText(active, g.Host)
	found, err := readInstallationEntry(s.dir, installationEntryName)
	if err != nil {
		return err
	}
	var expected *string
	switch {
	case found.kind == installationEntryForeign:
		return ReasonEntryInvalid
	case found.link() && found.text == text:
		return nil
	case found.link():
		expected = &found.text
	}
	return publishInstallationEntry(ctx, s, expected, text)
}
