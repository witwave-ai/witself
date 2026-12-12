//go:build windows

package localcell

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"golang.org/x/sys/windows"

	"github.com/witwave-ai/witself/internal/runtimeconfig"
)

func testDrillLaunchWindowsPaths(t *testing.T) {
	refusal := drillStartupError{reason: "profile_rebound"}

	// C:foo is drive-relative, C:\foo is the rooted boundary, and the empty
	// path is refused. The held PGDATA stays the same for every root argument.
	t.Run("windows_path_drive", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		root := f.r.c.cfg.Root
		pg := f.r.c.path("recovery", drillSequenceID, drillReserveClone, "pg")
		held, err := drillPlatformProcessPath(t.Context(), root, pg, f.h.state.clone)
		_ = held.Close()
		drillAssert(t, held != nil && err == nil, "Windows rooted drive control could not hold PGDATA")

		relative := filepath.VolumeName(root) + filepath.Base(root)
		for _, invalid := range []string{relative, ""} {
			held, err = drillPlatformProcessPath(t.Context(), invalid, pg, f.h.state.clone)
			_ = held.Close()
			drillAssert(t, held == nil && err == refusal, "Windows path refusal differed for drive")
		}
	})

	t.Run("windows_path_letter", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		root := f.r.c.cfg.Root
		pg := f.r.c.path("recovery", drillSequenceID, drillReserveClone, "pg")
		held, err := drillPlatformProcessPath(t.Context(), root, pg, f.h.state.clone)
		_ = held.Close()
		drillAssert(t, held != nil && err == nil, "Windows letter control could not hold PGDATA")

		const failure = "Windows path refusal differed for letter"
		for _, letter := range []byte{'@', '[', '`', '{', '1'} {
			held, err = drillPlatformProcessPath(t.Context(), string(letter)+root[1:], pg, f.h.state.clone)
			_ = held.Close()
			drillAssert(t, held == nil && err == refusal, failure)
		}
		for _, letter := range []byte{'A', 'Z', 'a', 'z'} {
			drillAssert(t, drillProcessWindowsPath(string(letter)+root[1:]), failure)
		}
	})

	// The refused side uses an existing directory on a disposable local
	// non-NTFS volume, supplied as WITSELF_TEST_DRILL_NON_NTFS at a canonical
	// drive path within the UTF-16 reserve. A host without one runs the
	// accepted side on local NTFS and reports the refused side as not run.
	t.Run("windows_path_volume", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		root := f.r.c.cfg.Root
		pg := f.r.c.path("recovery", drillSequenceID, drillReserveClone, "pg")
		held, err := drillPlatformProcessPath(t.Context(), root, pg, f.h.state.clone)
		_ = held.Close()
		drillAssert(t, held != nil && err == nil, "Windows local NTFS control could not hold PGDATA")

		foreign := os.Getenv("WITSELF_TEST_DRILL_NON_NTFS")
		if foreign == "" {
			_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no owner-supplied directory on a local non-NTFS volume\n", t.Name())
			return
		}
		driveRoot := filepath.VolumeName(foreign) + "\\"
		drillAssert(t, foreign != driveRoot && drillProcessWindowsPath(foreign) && checkpointPathFits(foreign, true),
			"Windows non-NTFS fixture needs a canonical drive path within the reserve")
		volume, err := windows.UTF16PtrFromString(driveRoot)
		drillAssert(t, err == nil && volume != nil, "Windows non-NTFS fixture needs a valid volume name")
		drive := windows.GetDriveType(volume)
		drillAssert(t, drive == windows.DRIVE_FIXED || drive == windows.DRIVE_REMOVABLE,
			"Windows non-NTFS fixture needs a local volume")
		var fileSystem [32]uint16
		err = windows.GetVolumeInformation(volume, nil, 0, nil, nil, nil, &fileSystem[0], uint32(len(fileSystem)))
		drillAssert(t, err == nil && !strings.EqualFold(windows.UTF16ToString(fileSystem[:]), "NTFS"),
			"Windows non-NTFS fixture needs a different file system")
		plain, err := os.Open(foreign)
		drillAssert(t, err == nil && plain != nil, "Windows non-NTFS fixture could not open the existing name")
		t.Cleanup(func() { _ = plain.Close() })
		info, err := plain.Stat()
		drillAssert(t, err == nil && info != nil && info.IsDir(), "Windows non-NTFS fixture must be an existing directory")
		processWindowsFinalName(t, plain, foreign, "Windows non-NTFS fixture did not have its exact final name")

		// The first question precedes the name open. The second is reachable
		// only after an open has produced a handle with the exact final name.
		checks := 0
		ctx := drillStartupProbe{t.Context(), func(string) { checks++ }}
		held, err = drillPlatformProcessPath(ctx, root, foreign, f.h.state.clone)
		_ = held.Close()
		drillAssert(t, held == nil && err == refusal, "Windows volume check changed its typed refusal")
		drillAssert(t, checks == 1, "Windows path refusal differed for volume")
	})

	// PG and pg name the same directory on a case-insensitive volume.
	// The bounced name is refused and the exact final name is accepted.
	t.Run("windows_path_alias", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		root := f.r.c.cfg.Root
		pg := f.r.c.path("recovery", drillSequenceID, drillReserveClone, "pg")
		alias := filepath.Join(filepath.Dir(pg), "PG")
		named, err := runtimeconfig.WindowsPrivateHoldPath(alias)
		drillAssert(t, err == nil && named != nil, "Windows case alias could not pass the private hold")
		t.Cleanup(func() { _ = named.Close() })
		processWindowsFinalName(t, named, pg, "Windows case alias did not resolve to the canonical spelling")

		held, err := drillPlatformProcessPath(t.Context(), root, pg, f.h.state.clone)
		_ = held.Close()
		drillAssert(t, held != nil && err == nil, "Windows exact-name control could not hold PGDATA")
		held, err = drillPlatformProcessPath(t.Context(), root, alias, f.h.state.clone)
		_ = held.Close()
		drillAssert(t, held == nil && err == refusal, "Windows path refusal differed for alias")
	})

	// The clean root is accepted. Adding one trailing colon or a full stream
	// suffix refuses it. These root arguments do not change the held PGDATA.
	t.Run("windows_path_ads", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		root := f.r.c.cfg.Root
		pg := f.r.c.path("recovery", drillSequenceID, drillReserveClone, "pg")
		held, err := drillPlatformProcessPath(t.Context(), root, pg, f.h.state.clone)
		_ = held.Close()
		drillAssert(t, held != nil && err == nil, "Windows stream-free control could not hold PGDATA")

		for _, name := range []string{root + ":", root + ":stream:$DATA"} {
			drillAssert(t, filepath.IsAbs(name) && filepath.Clean(name) == name, "Windows stream fixture lost its rooted spelling")
			held, err = drillPlatformProcessPath(t.Context(), name, pg, f.h.state.clone)
			_ = held.Close()
			drillAssert(t, held == nil && err == refusal, "Windows path refusal differed for ads")
		}
	})

	// The existing PGDATA directory passes the native hold. A final junction
	// to that same directory returns no name handle from the native hold.
	t.Run("windows_path_reparse", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		root := f.r.c.cfg.Root
		pg := f.r.c.path("recovery", drillSequenceID, drillReserveClone, "pg")
		junction := filepath.Join(t.TempDir(), "junction")
		createTestJunction(t, junction, pg)
		drillAssert(t, drillProcessWindowsPath(junction) && checkpointPathFits(junction, true), "Windows junction fixture missed the native path guard")
		named, err := runtimeconfig.WindowsPrivateHoldPath(junction)
		_ = named.Close()
		drillAssert(t, named == nil && err != nil, "Windows junction returned a private name handle")

		plain, err := os.Open(junction)
		drillAssert(t, err == nil && plain != nil, "Windows junction fixture did not resolve through an ordinary open")
		t.Cleanup(func() { _ = plain.Close() })
		processWindowsFinalName(t, plain, pg, "Windows junction fixture did not resolve to the held PGDATA")
		held, err := drillPlatformProcessPath(t.Context(), root, pg, f.h.state.clone)
		_ = held.Close()
		drillAssert(t, held != nil && err == nil, "Windows non-reparse control could not hold PGDATA")
		held, err = drillPlatformProcessPath(t.Context(), root, junction, f.h.state.clone)
		_ = held.Close()
		drillAssert(t, held == nil && err == refusal, "Windows path refusal differed for reparse")
	})

	// Before adding the 34-unit reserve, 224 and 225 UTF-16 units are
	// accepted, 226 first refuses, and 250 is well beyond the boundary.
	// Supplementary-plane characters count as two units each.
	t.Run("windows_path_utf16", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		root := f.r.c.cfg.Root
		parent := testPrivateRoot(t)
		for _, units := range []int{224, 225, 226, 250} {
			fixed := len(utf16.Encode([]rune(filepath.Join(parent, "x", "clone", "pg")))) - 1
			padding := units - fixed
			drillAssert(t, padding >= 2, "Windows UTF-16 fixture needs a shorter temporary parent")
			component := strings.Repeat("𐐷", padding/2) + strings.Repeat("x", padding%2)
			clonePath := filepath.Join(parent, component, "clone")
			pg := filepath.Join(clonePath, "pg")
			drillAssert(t, len(utf16.Encode([]rune(pg))) == units, "Windows UTF-16 fixture missed its exact code-unit count")
			drillAssert(t, testMkdir(filepath.Dir(clonePath), 0o700) == nil, "Windows UTF-16 fixture could not create the padded parent")
			drillAssert(t, testMkdir(clonePath, 0o700) == nil, "Windows UTF-16 fixture could not create its clone directory")
			drillAssert(t, testMkdir(pg, 0o700) == nil, "Windows UTF-16 fixture could not create its PGDATA")
			clone, err := os.OpenRoot(clonePath)
			drillAssert(t, err == nil && clone != nil, "Windows UTF-16 fixture could not hold its clone")
			t.Cleanup(func() { _ = clone.Close() })

			held, err := drillPlatformProcessPath(t.Context(), root, pg, clone)
			_ = held.Close()
			if units <= 225 {
				drillAssert(t, held != nil && err == nil, "Windows UTF-16 accepted side could not hold PGDATA")
			} else {
				drillAssert(t, held == nil && err == refusal, "Windows path refusal differed for utf16")
			}
		}
	})
}

func processWindowsFinalName(t *testing.T, file *os.File, expected, failure string) {
	t.Helper()
	var name [264]uint16
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(file.Fd()), &name[0], uint32(len(name)), 0)
	drillAssert(t, err == nil && n < uint32(len(name)) && windows.UTF16ToString(name[:n]) == "\\\\?\\"+expected, failure)
}
