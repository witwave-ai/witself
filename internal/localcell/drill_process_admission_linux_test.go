package localcell

import (
	"context"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
)

func testDrillLaunchWindowsPaths(*testing.T) {}

// Each row plants one root or PGDATA spelling, clone or cut. A refusal returns
// no handle; the control returns the held PGDATA. Neither leaves a new
// descriptor below the subtest's own directory, except the returned handle.
// A counted row asks exactly its questions; a walk row adds one per component.
func TestDrillLaunchAdmissionPaths(t *testing.T) {
	for _, row := range []struct {
		name, failure                string
		cut, questions, walk         int
		accepted, cloneWithoutPGDATA bool
	}{
		{"control", "process path control did not hold PGDATA alone", 0, 3, 1, true, false},
		{"relative", "process path refusal differed for relative", 0, 0, 0, false, false},
		{"wrong_pgdata", "process path refusal differed for wrong_pgdata", 0, 2, 1, false, false},
		{"symlink_root", "process path refusal differed for symlink_root", 0, -1, 0, false, false},
		{"root_trailing_separator", "process path refusal differed for root_trailing_separator", 0, 0, 0, false, false},
		{"root_trailing_dot", "process path refusal differed for root_trailing_dot", 0, 0, 0, false, false},
		{"pgdata_relative", "process path refusal differed for pgdata_relative", 0, 0, 0, false, false},
		{"pgdata_dot_component", "process path refusal differed for pgdata_dot_component", 0, 0, 0, false, false},
		{"pgdata_parent_component", "process path refusal differed for pgdata_parent_component", 0, 0, 0, false, false},
		{"clone_without_pg", "process path refusal differed for clone_without_pg", 0, 1, 0, false, true},
		{"entry_cut_clone_without_pg", "process path refusal differed for entry_cut_clone_without_pg", -1, 1, 0, false, true},
		{"second_question_cut", "process path refusal differed for second_question_cut", 2, 2, 0, false, false},
		{"last_walk_question_cut", "process path refusal differed for last_walk_question_cut", 2, 2, 1, false, false},
		{"final_question_cut", "process path refusal differed for final_question_cut", 3, 3, 1, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDrillProcessFixture(t)
			scope := processDescriptorScope(t, f)
			root, clone := f.r.c.cfg.Root, f.h.state.clone
			pg := f.r.c.path("recovery", drillSequenceID, drillReserveClone, "pg")
			switch row.name {
			case "relative":
				root = filepath.Base(root)
			case "wrong_pgdata":
				pg = t.TempDir()
			case "symlink_root":
				alias := filepath.Join(t.TempDir(), "alias")
				drillAssert(t, os.Symlink(root, alias) == nil, "could not plant path alias")
				info, err := os.Lstat(alias)
				target, readErr := os.Readlink(alias)
				drillAssert(t, err == nil && info.Mode()&os.ModeSymlink != 0 && readErr == nil && target == root,
					"path fixture did not link to the intended root")
				pg = filepath.Join(alias, "recovery", drillSequenceID, drillReserveClone, "pg")
			case "root_trailing_separator":
				root += "/"
			case "root_trailing_dot":
				root += "/."
			case "pgdata_relative":
				pg = strings.TrimPrefix(pg, "/")
			case "pgdata_dot_component":
				pg = filepath.Dir(pg) + "/./pg"
			case "pgdata_parent_component":
				pg = filepath.Dir(pg) + "/../" + drillReserveClone + "/pg"
			}
			if row.cloneWithoutPGDATA {
				empty, err := os.OpenRoot(t.TempDir())
				drillAssert(t, err == nil, "path fixture could not hold a clone without PGDATA")
				t.Cleanup(func() { _ = empty.Close() })
				clone = empty
			}
			components := len(strings.Split(strings.TrimPrefix(pg, "/"), "/"))
			cutAt, questions := 0, 0
			if row.cut > 0 {
				cutAt = row.cut + row.walk*components
			}
			ctx, cut := context.WithCancel(t.Context())
			defer cut()
			if row.cut < 0 {
				cut()
			}
			probe := drillStartupProbe{ctx, func(string) {
				questions++
				if questions == cutAt {
					cut()
				}
			}}
			var held *os.File
			var err error
			leaked := processLeakedBelow(t, scope, func() *os.File {
				held, err = drillPlatformProcessPath(probe, root, pg, clone)
				return held
			})
			_ = held.Close()
			result := held == nil && err == (drillStartupError{reason: "profile_rebound"})
			if row.accepted {
				result = held != nil && err == nil
			}
			counted := row.questions < 0 || questions == row.questions+row.walk*components
			if !result || !counted || len(leaked) != 0 {
				t.Logf("questions %d, components %d, descriptors left open below the subtest directory %q", questions, components, leaked)
			}
			drillAssert(t, result && counted && len(leaked) == 0, row.failure)
		})
	}
}

// processDescriptorScope is the subtest's own temporary directory, links
// resolved: every fixture of the subtest lies below it and no other test's does.
func processDescriptorScope(t *testing.T, f drillProcessFixture) string {
	t.Helper()
	scope, err := filepath.EvalSymlinks(filepath.Dir(t.TempDir()))
	root, rootErr := filepath.EvalSymlinks(f.r.c.cfg.Root)
	drillAssert(t, err == nil && rootErr == nil && strings.HasPrefix(root, scope+"/"),
		"descriptor scope does not contain the fixture root")
	return scope
}

// processOpenBelow maps each descriptor of this process whose link names dir
// or a path below it to that link.
func processOpenBelow(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	drillAssert(t, err == nil, "descriptor census could not list the process descriptors")
	open := map[string]string{}
	for _, entry := range entries {
		link, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if err == nil && (link == dir || strings.HasPrefix(link, dir+"/")) {
			open[entry.Name()] = link
		}
	}
	return open
}

// processLeakedBelow runs call with the collector paused, so no finalizer can
// close a dropped file first, and names every descriptor below dir that call
// left open, other than the handle it returned, relative to dir.
func processLeakedBelow(t *testing.T, dir string, call func() *os.File) []string {
	t.Helper()
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	before := processOpenBelow(t, dir)
	returned := call()
	var leaked []string
	for fd, link := range processOpenBelow(t, dir) {
		if before[fd] != link && (returned == nil || fd != strconv.Itoa(int(returned.Fd()))) {
			leaked = append(leaked, strings.TrimPrefix(link, dir))
		}
	}
	return leaked
}
