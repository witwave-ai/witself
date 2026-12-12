//go:build windows

package localcell

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"testing"
	"unicode/utf16"

	"golang.org/x/sys/windows"

	"github.com/witwave-ai/witself/internal/runtimeconfig"
)

func testDrillLaunchLinuxAdmission(*testing.T) {}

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
			func() {
				defer func() {
					if recover() != nil {
						t.Error("Windows drive spelling check panicked")
					}
				}()
				held, err = drillPlatformProcessPath(t.Context(), invalid, pg, f.h.state.clone)
				_ = held.Close()
				drillAssert(t, held == nil && err == refusal, "Windows path refusal differed for drive")
			}()
		}
	})

	// A drive root is an accepted spelling of the root, which is checked for
	// its spelling only; X:\ is its shortest form, three bytes.
	t.Run("windows_path_drive_root", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		volume := filepath.VolumeName(f.r.c.cfg.Root)
		drillAssert(t, len(volume) == 2 && volume[1] == ':', "Windows drive root fixture needs a drive-letter root")
		drillAssert(t, drillProcessWindowsPath(volume+`\`), "Windows drive root was not an accepted root spelling")
	})

	// Each spelling names the fixture's root or held PGDATA through Win32
	// normalization and is refused by the spelling check, before the first
	// context question. The canonical spellings are accepted in the rows above.
	for _, row := range []struct{ name, failure string }{
		{"windows_path_root_trailing_separator", "Windows spelling refusal differed for root_trailing_separator"},
		{"windows_path_root_doubled_separator", "Windows spelling refusal differed for root_doubled_separator"},
		{"windows_path_root_trailing_dot", "Windows spelling refusal differed for root_trailing_dot"},
		{"windows_path_root_trailing_space", "Windows spelling refusal differed for root_trailing_space"},
		{"windows_path_pgdata_trailing_separator", "Windows spelling refusal differed for pgdata_trailing_separator"},
		{"windows_path_pgdata_doubled_separator", "Windows spelling refusal differed for pgdata_doubled_separator"},
		{"windows_path_pgdata_dot_component", "Windows spelling refusal differed for pgdata_dot_component"},
		{"windows_path_pgdata_parent_component", "Windows spelling refusal differed for pgdata_parent_component"},
		{"windows_path_pgdata_forward_slash", "Windows spelling refusal differed for pgdata_forward_slash"},
		{"windows_path_pgdata_trailing_dot", "Windows spelling refusal differed for pgdata_trailing_dot"},
		{"windows_path_pgdata_trailing_space", "Windows spelling refusal differed for pgdata_trailing_space"},
		{"windows_path_pgdata_verbatim_prefix", "Windows spelling refusal differed for pgdata_verbatim_prefix"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDrillProcessFixture(t)
			root := f.r.c.cfg.Root
			pg := f.r.c.path("recovery", drillSequenceID, drillReserveClone, "pg")
			clone := filepath.Dir(pg)
			spelledRoot, spelledPG := root, pg
			switch strings.TrimPrefix(row.name, "windows_path_") {
			case "root_trailing_separator":
				spelledRoot = root + `\`
			case "root_doubled_separator":
				spelledRoot = filepath.Dir(root) + `\\` + filepath.Base(root)
			case "root_trailing_dot":
				spelledRoot = root + "."
			case "root_trailing_space":
				spelledRoot = root + " "
			case "pgdata_trailing_separator":
				spelledPG = pg + `\`
			case "pgdata_doubled_separator":
				spelledPG = clone + `\\pg`
			case "pgdata_dot_component":
				spelledPG = clone + `\.\pg`
			case "pgdata_parent_component":
				spelledPG = clone + `\..\` + drillReserveClone + `\pg`
			case "pgdata_forward_slash":
				spelledPG = clone + "/pg"
			case "pgdata_trailing_dot":
				spelledPG = clone + `.\pg`
			case "pgdata_trailing_space":
				// Win32 drops a trailing space only at the end of the whole path.
				spelledPG = pg + " "
			case "pgdata_verbatim_prefix":
				spelledPG = `\\?\` + pg
			}
			drillAssert(t, (spelledRoot != root || spelledPG != pg) && processWindowsSameDirectory(spelledRoot, root) &&
				processWindowsSameDirectory(spelledPG, pg) && checkpointPathFits(spelledPG, true),
				"Windows spelling fixture does not name its directory within the reserve")
			questions := 0
			ctx := drillStartupProbe{t.Context(), func(string) { questions++ }}
			held, err := drillPlatformProcessPath(ctx, spelledRoot, spelledPG, f.h.state.clone)
			_ = held.Close()
			drillAssert(t, held == nil && err == refusal && questions == 0, row.failure)
		})
	}

	// Two long components, each given a short name by the volume itself, make
	// a PGDATA spelling within the reserve whose final name passes the 264-unit
	// buffer. The proof refuses it at the buffer bound, without a panic.
	t.Run("windows_path_final_long", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		root := f.r.c.cfg.Root
		processWindowsExactName(t, root, "Windows final-name fixture root did not have its exact final name")
		long := filepath.Join(root, "finalname"+strings.Repeat("a", 141), "finalname"+strings.Repeat("b", 141))
		drillAssert(t, os.MkdirAll(filepath.Join(long, "pg"), 0o700) == nil, "Windows final-name fixture could not create its long directories")
		verbatim, err := syscall.UTF16PtrFromString(`\\?\` + long)
		drillAssert(t, err == nil, "Windows final-name fixture could not encode its long name")
		var short [1024]uint16
		n, err := syscall.GetShortPathName(verbatim, &short[0], uint32(len(short)))
		drillAssert(t, err == nil && n > 0 && n < uint32(len(short)), "Windows final-name fixture could not read its short name")
		spelling := strings.TrimPrefix(syscall.UTF16ToString(short[:n]), `\\?\`)
		if filepath.Base(spelling) == filepath.Base(long) || filepath.Base(filepath.Dir(spelling)) == filepath.Base(filepath.Dir(long)) {
			_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: this volume gave the long components no short name\n", t.Name())
			return
		}
		pg := filepath.Join(spelling, "pg")
		drillAssert(t, drillProcessWindowsPath(pg) && checkpointPathFits(pg, true) && processWindowsSameDirectory(pg, filepath.Join(long, "pg")) &&
			len(utf16.Encode([]rune(`\\?\`+filepath.Join(long, "pg")))) >= 264,
			"Windows final-name fixture needs a short spelling of a final name past the buffer")
		named, err := runtimeconfig.WindowsPrivateHoldPath(pg)
		drillAssert(t, err == nil && named != nil, "Windows final-name fixture's short spelling did not pass the private hold")
		var final [264]uint16
		n, err = windows.GetFinalPathNameByHandle(windows.Handle(named.Fd()), &final[0], uint32(len(final)), 0)
		_ = named.Close()
		drillAssert(t, err == nil && n > uint32(len(final)), "Windows final-name fixture's final name did not pass the buffer")
		var held *os.File
		panicked := false
		func() {
			defer func() { panicked = recover() != nil }()
			held, err = drillPlatformProcessPath(t.Context(), root, pg, f.h.state.clone)
		}()
		_ = held.Close()
		drillAssert(t, !panicked && held == nil && err == refusal, "Windows long final name was not refused at the buffer")
	})

	// An existing directory other than the clone's PGDATA, both with their
	// exact final names, reaches the identity comparison after the second
	// question and is refused. Neither handle outlives the call.
	t.Run("windows_path_wrong_pgdata", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		root := f.r.c.cfg.Root
		clone, pg := processWindowsClone(t, root)
		wrong := filepath.Join(root, "wrong-pgdata")
		drillAssert(t, testMkdir(wrong, 0o700) == nil, "Windows wrong PGDATA fixture could not create its directory")
		processWindowsExactName(t, wrong, "Windows wrong PGDATA fixture did not have its exact final name")
		questions := 0
		ctx := drillStartupProbe{t.Context(), func(string) { questions++ }}
		var held *os.File
		var err error
		released := processWindowsReleased(func() {
			held, err = drillPlatformProcessPath(ctx, root, wrong, clone)
			_ = held.Close()
		}, wrong, pg)
		drillAssert(t, held == nil && err == refusal && questions == 2, "Windows path refusal differed for wrong_pgdata")
		drillAssert(t, released, "Windows wrong PGDATA left a directory handle open")
	})

	// After an accepted call returns and its handle is closed, PGDATA can be
	// renamed and opened alone: the proof's name handle did not outlive it.
	t.Run("windows_path_name_release", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		root := f.r.c.cfg.Root
		clone, pg := processWindowsClone(t, root)
		var held *os.File
		var err error
		released := processWindowsReleased(func() {
			held, err = drillPlatformProcessPath(t.Context(), root, pg, clone)
			_ = held.Close()
		}, pg)
		drillAssert(t, held != nil && err == nil, "Windows name release control could not hold PGDATA")
		drillAssert(t, released, "Windows name handle outlived the accepted call")
	})

	// At the proof's second question the held name cannot be renamed, and the
	// proof then accepts the unchanged directory.
	t.Run("windows_path_rename_during_proof", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		root := f.r.c.cfg.Root
		clone, pg := processWindowsClone(t, root)
		questions, renamed := 0, false
		ctx := drillStartupProbe{t.Context(), func(string) {
			questions++
			if questions == 2 && os.Rename(pg, pg+"-renamed") == nil {
				renamed = true
				_ = os.Rename(pg+"-renamed", pg)
			}
		}}
		held, err := drillPlatformProcessPath(ctx, root, pg, clone)
		_ = held.Close()
		drillAssert(t, questions == 3 && !renamed && held != nil && err == nil, "Windows held name was renamed during the proof")
	})

	// Each cut is taken at one context question of the proof and refused there.
	// The entry cut meets a PGDATA that cannot be opened and the second-question
	// cut a clone without PGDATA, so a later question cannot stand in for them.
	for _, row := range []struct {
		name, failure  string
		cut, questions int
	}{
		{"windows_path_entry_cut", "Windows path refusal differed for entry_cut", -1, 1},
		{"windows_path_second_question_cut", "Windows path refusal differed for second_question_cut", 2, 2},
		{"windows_path_identity_question_cut", "Windows path refusal differed for identity_question_cut", 3, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDrillProcessFixture(t)
			root, clone := f.r.c.cfg.Root, f.h.state.clone
			pg := f.r.c.path("recovery", drillSequenceID, drillReserveClone, "pg")
			processWindowsExactName(t, pg, "Windows cut fixture's PGDATA did not have its exact final name")
			switch row.cut {
			case -1:
				pg = filepath.Join(filepath.Dir(pg), "absent")
				_, err := os.Stat(pg)
				drillAssert(t, os.IsNotExist(err) && drillProcessWindowsPath(pg) && checkpointPathFits(pg, true),
					"Windows entry cut fixture needs an absent PGDATA within the spelling guard")
			case 2:
				empty, err := os.OpenRoot(t.TempDir())
				drillAssert(t, err == nil, "Windows cut fixture could not hold a clone without PGDATA")
				t.Cleanup(func() { _ = empty.Close() })
				clone = empty
			}
			ctx, cut := context.WithCancel(t.Context())
			defer cut()
			if row.cut < 0 {
				cut()
			}
			questions := 0
			probe := drillStartupProbe{ctx, func(string) {
				questions++
				if questions == row.cut {
					cut()
				}
			}}
			held, err := drillPlatformProcessPath(probe, root, pg, clone)
			_ = held.Close()
			drillAssert(t, held == nil && err == refusal && questions == row.questions, row.failure)
		})
	}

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
		// A temporary directory may be spelled with a short name. The proof
		// compares final names, so the fixture resolves its parent first.
		parent, resolveErr := filepath.EvalSymlinks(testPrivateRoot(t))
		drillAssert(t, resolveErr == nil, "Windows UTF-16 fixture could not resolve its temporary parent")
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

// processWindowsExactName opens dir and requires its final name to be its own
// spelling, so that a control on it reaches the guard it is written for.
func processWindowsExactName(t *testing.T, dir, failure string) {
	t.Helper()
	plain, err := os.Open(dir)
	drillAssert(t, err == nil && plain != nil, failure)
	defer func() { _ = plain.Close() }()
	processWindowsFinalName(t, plain, dir, failure)
}

// processWindowsClone creates root\clone-only\pg, which no fixture handle
// holds, checks the PGDATA's exact final name and holds the clone as a root.
func processWindowsClone(t *testing.T, root string) (*os.Root, string) {
	t.Helper()
	clonePath := filepath.Join(root, "clone-only")
	pg := filepath.Join(clonePath, "pg")
	drillAssert(t, testMkdir(clonePath, 0o700) == nil && testMkdir(pg, 0o700) == nil, "Windows clone fixture could not create its directories")
	processWindowsExactName(t, pg, "Windows clone fixture's PGDATA did not have its exact final name")
	clone, err := os.OpenRoot(clonePath)
	drillAssert(t, err == nil && clone != nil, "Windows clone fixture could not hold its clone")
	t.Cleanup(func() { _ = clone.Close() })
	return clone, pg
}

// processWindowsSameDirectory reports whether spelling names directory dir.
func processWindowsSameDirectory(spelling, dir string) bool {
	spelled, err := os.Stat(spelling)
	original, originalErr := os.Stat(dir)
	return err == nil && originalErr == nil && spelled.IsDir() && os.SameFile(spelled, original)
}

// processWindowsReleased runs call with the collector paused, so no finalizer
// can close a dropped handle first. Each directory must then be renamed away
// and back, which a handle without delete sharing denies, and opened for
// reading while sharing nothing, which any handle with data access denies.
func processWindowsReleased(call func(), dirs ...string) bool {
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	call()
	for _, dir := range dirs {
		if os.Rename(dir, dir+"-released") != nil || os.Rename(dir+"-released", dir) != nil {
			return false
		}
		name, err := syscall.UTF16PtrFromString(dir)
		if err != nil {
			return false
		}
		alone, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if err != nil {
			return false
		}
		_ = syscall.CloseHandle(alone)
	}
	return true
}
