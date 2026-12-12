package localcell

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/witwave-ai/witself/internal/runtimeconfig"
	"golang.org/x/sys/windows"
)

func drillPlatformProcessPath(ctx context.Context, root, pgDir string, clone *os.Root) (*os.File, error) {
	refusal := drillStartupError{reason: "profile_rebound"}
	if !drillProcessWindowsPath(root) || !drillProcessWindowsPath(pgDir) || !checkpointPathFits(pgDir, true) {
		return nil, refusal
	}
	profileDir := filepath.Dir(filepath.Dir(pgDir))
	for _, leaf := range [...]string{drillLaunchConfig, drillLaunchHBA, drillLaunchIdent, "drill.json", "allowance"} {
		if !checkpointPathFits(filepath.Join(profileDir, leaf), false) {
			return nil, refusal
		}
	}
	// The native guard validates local NTFS and opens each component
	// without following reparse points.
	if ctx.Err() != nil {
		return nil, refusal
	}
	named, err := runtimeconfig.WindowsPrivateHoldPath(pgDir)
	if err != nil {
		return nil, refusal
	}
	defer func() { _ = named.Close() }()
	var final [264]uint16
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(named.Fd()), &final[0], uint32(len(final)), 0)
	if err != nil || n >= uint32(len(final)) || windows.UTF16ToString(final[:n]) != `\\?\`+pgDir {
		return nil, refusal
	}
	if ctx.Err() != nil {
		return nil, refusal
	}
	held, err := drillPlatformOpen(clone, "pg", true)
	if err != nil {
		return nil, refusal
	}
	info, err := named.Stat()
	if drillReserveSame(held, info, err) && ctx.Err() == nil {
		return held, nil
	}
	_ = held.Close()
	return nil, refusal
}

func drillProcessWindowsPath(path string) bool {
	if !filepath.IsAbs(path) || len(path) < 3 || path[1:3] != `:\` ||
		(path[0] < 'A' || path[0] > 'Z') && (path[0] < 'a' || path[0] > 'z') ||
		filepath.Clean(path) != path || strings.ContainsAny(path[3:], "/:\x00") {
		return false
	}
	for part := range strings.SplitSeq(path[3:], `\`) {
		if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
	}
	return true
}
