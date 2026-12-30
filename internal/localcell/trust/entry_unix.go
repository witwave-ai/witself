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

// The entry is a symbolic link directly below the root. After a committed
// switch it may still name the previous service host. The journal selects the
// activated generation.
//
// The leaf repeats hostentry.BinaryName (internal/localcell/hostentry/mapping.go:16),
// because that package imports this one.
const (
	installationEntryName      = "witself-service-host"
	installationEntryTemporary = ".witself-service-host.next"
)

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
	// Compare the full text even when it exceeds the length ValidPath accepts.
	var buffer [unix.PathMax + 1]byte
	n, err := unix.Readlinkat(int(root.Fd()), leaf, buffer[:])
	if errors.Is(err, unix.ENOENT) {
		return found, nil
	}
	if err != nil || n == len(buffer) {
		return found, ReasonStateIO
	}
	found.kind, found.text = installationEntryShapeless, string(buffer[:n])
	if installationEntryShape(found.text) {
		found.kind = installationEntryValid
	}
	return found, nil
}

func readRunningHostEntry(root string) (installationEntryFound, error) {
	dir, err := openInstallationRoot(root)
	if err != nil {
		return installationEntryFound{}, err
	}
	defer func() { _ = dir.Close() }()
	return readInstallationEntry(dir, installationEntryName)
}

func installationEntryReferences(s *writerSession, generation string) error {
	found, err := readInstallationEntry(s.dir, installationEntryName)
	if err != nil {
		return err
	}
	switch found.kind {
	case installationEntryShapeless, installationEntryForeign:
		return ReasonEntryInvalid
	case installationEntryValid:
		if strings.SplitN(found.text, "/", 3)[1] == generation {
			return ReasonGenerationReferenced
		}
	}
	return nil
}

// publishInstallationEntry replaces what the caller expects at the leaf, or
// nothing when expected is nil, with a link of the given text.
func publishInstallationEntry(ctx context.Context, s *writerSession, expected *string, text string) (RepublishResult, error) {
	return writeInstallationEntry(ctx, s, expected, text, nil)
}

func expectInstallationEntry(dir *os.File, leaf string, text *string) error {
	found, err := readInstallationEntry(dir, leaf)
	if err != nil {
		return err
	}
	if text == nil && found.kind != installationEntryAbsent || text != nil && (!found.link() || found.text != *text) {
		return ReasonEntryInvalid
	}
	return nil
}

func writeInstallationEntry(ctx context.Context, s *writerSession, expected *string, text string, before func(string) error) (RepublishResult, error) {
	var result RepublishResult
	if ctx.Err() != nil {
		return result, ReasonStateIO
	}
	if !installationEntryShape(text) {
		return result, ReasonEntryInvalid
	}
	if err := expectInstallationEntry(s.dir, installationEntryName, expected); err != nil {
		return result, err
	}
	check := func(step string) error {
		if err := s.before(ctx, step); err != nil || before == nil {
			return err
		}
		return before(step)
	}
	left, err := readInstallationEntry(s.dir, installationEntryTemporary)
	if err != nil {
		return result, err
	}
	if left.kind == installationEntryForeign {
		result.Leaf = installationEntryTemporary
		return result, ReasonEntryInvalid
	}
	root := int(s.dir.Fd())
	if left.link() {
		if err := check("entry clear"); err != nil {
			return result, err
		}
		if before != nil {
			if err := expectInstallationEntry(s.dir, installationEntryTemporary, &left.text); err != nil {
				return result, err
			}
		}
		result.MayHaveWritten = true
		if unix.Unlinkat(root, installationEntryTemporary, 0) != nil {
			return result, ReasonStateIO
		}
	}
	if err := check("entry link"); err != nil {
		return result, err
	}
	result.MayHaveWritten = true
	if unix.Symlinkat(text, root, installationEntryTemporary) != nil {
		return result, ReasonStateIO
	}
	if err := check("entry rename"); err != nil {
		return result, err
	}
	if before != nil {
		if err := expectInstallationEntry(s.dir, installationEntryName, expected); err != nil {
			return result, err
		}
		if err := expectInstallationEntry(s.dir, installationEntryTemporary, &text); err != nil {
			return result, err
		}
	}
	if unix.Renameat(root, installationEntryTemporary, root, installationEntryName) != nil {
		return result, ReasonStateIO
	}
	if err := check("entry sync"); err != nil {
		return result, err
	}
	if s.dir.Sync() != nil {
		return result, ReasonStateIO
	}
	if before != nil {
		if err := check("entry readback"); err != nil {
			return result, err
		}
	}
	if err := expectInstallationEntry(s.dir, installationEntryName, &text); err != nil {
		return result, err
	}
	result.Written = true
	return result, nil
}

// Republish makes the root's entry name the activated generation's service
// host, and then the record service/binding.json the generation itself. A record
// that names another activation is advanced. One that is missing or damaged is
// written only when the service descriptor names the entry as its host. Republish
// never starts or stops anything. A root whose fences are held answers with the
// session's own ReasonInstallationBusy.
//
// The id is the installation the caller means. The session checks the root's
// structure and takes its fences first. A root that by then holds another
// installation is refused with ReasonInstallationInvalid before its journal, its
// trust records or its entry are judged, so nothing is written to an
// installation the caller never saw.
//
// The result says whether the entry and the record were right or were written,
// whether a write of either may have happened, and which name refused. An error
// alone does not say that nothing was written; the result does. A cancelled
// context is answered before anything is looked at. The caller's check must
// admit the republication inside the session before its first look and again
// before each publication step.
func Republish(ctx context.Context, root, id string, check func(context.Context) error) (RepublishResult, error) {
	var result RepublishResult
	if ctx.Err() != nil || check == nil {
		return result, ReasonStateIO
	}
	err := withWriterSession(ctx, root, func(s *writerSession) error {
		if s.id != id {
			return ReasonInstallationInvalid
		}
		if err := admitWriterSession(ctx, s); err != nil {
			return err
		}
		if err := check(ctx); err != nil {
			return err
		}
		var err error
		result, err = republishInstallationEntry(ctx, s, check)
		return err
	})
	return republishOutcome(result, err), err
}

// republishOutcome takes the session's last answer into the result. Beside an
// error the record is not known to be right or written, and neither is the
// entry, unless the error is the record's own: the entry's step had ended then,
// or its first look had found the entry right. What may have been written, what
// was due and the name that refused stay.
func republishOutcome(result RepublishResult, err error) RepublishResult {
	if err != nil {
		result.BindingRight, result.BindingWritten = false, false
		if !result.BindingRefused {
			result.Right, result.Written = false, false
		}
	}
	return result
}

// A pending or missing activation refuses before the entry is looked at.
// Only a link of the owner is ours to replace.
//
// The record service/binding.json is looked at twice. The first look stands
// before the entry's first change and only refuses, so that a name in the way or
// a failed read leaves everything as it was. The second one decides, after the
// entry is right. Republish supplies its check. The lower-level writer fixtures
// exercise the step directly in their own session.
func republishInstallationEntry(ctx context.Context, s *writerSession, checks ...func(context.Context) error) (RepublishResult, error) {
	var result RepublishResult
	journal, err := loadHandoff(s.root)
	if err != nil {
		return result, err
	}
	var active string
	var revision uint64
	for name, record := range journal.Generations {
		switch record.State {
		case "activating":
			return result, ReasonHandoffTransition
		case "activated":
			active, revision = name, record.Revision
		}
	}
	if active == "" {
		return result, ReasonHandoffTransition
	}
	g, err := LoadGeneration(s.root, active)
	if err != nil {
		return result, err
	}
	text := installationEntryText(active, g.Host)
	found, err := readInstallationEntry(s.dir, installationEntryName)
	if err != nil {
		return result, err
	}
	if found.kind == installationEntryForeign {
		result.Leaf = installationEntryName
		return result, ReasonEntryInvalid
	}
	right := found.link() && found.text == text
	_, bindingNext, err := judgeServiceBinding(s.root, active, revision)
	if err == ReasonServiceBindingInvalid {
		result.Leaf = ServiceBindingLeaf
		return result, err
	}
	if err != nil {
		result.Right, result.BindingRefused = right, true
		return result, err
	}
	if right {
		result.Right = true
	} else {
		var expected *string
		if found.link() {
			expected = &found.text
		}
		if len(checks) != 0 {
			if err := checks[0](ctx); err != nil {
				return result, err
			}
		}
		if result, err = publishInstallationEntry(ctx, s, expected, text); err != nil {
			return result, err
		}
	}
	if len(checks) != 0 {
		if err := checks[0](ctx); err != nil {
			result.BindingDue, result.BindingRefused = bindingNext != nil, true
			return result, err
		}
	}
	return republishServiceBinding(ctx, s, active, revision, result)
}
