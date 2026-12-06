package localcell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/witwave-ai/witself/internal/runtimeconfig"
	"golang.org/x/sys/windows"
)

func TestDrillCopyWindows(t *testing.T) {
	drillAssert(t, drillCopySupported, "Windows adapter did not advertise copy support")
	ctx := context.Background()
	for _, row := range []struct {
		name string
		run  func(*testing.T, string, *os.Root)
	}{
		{"in_place", func(t *testing.T, _ string, root *os.Root) {
			const size = 64<<10 + 19
			drillCopyWindowsSlot(t, root, "slot", size)
			anchor := drillCopyWindowsGet(ctx, t, root, "slot", false)
			writer := drillCopyWindowsGet(ctx, t, root, "slot", true)
			info, err := writer.Stat()
			drillAssert(t, err == nil, "reserved writer stat failed")
			drillAssert(t, drillReserveSame(anchor, info, err), "reserved writer identity changed")
			drillAssert(t, info.Size() == size, "reserved writer length changed before writing")
			drillAssert(t, drillPlatformVerify(anchor, size) == nil, "reserved allocation changed before writing")
			drillAssert(t, drillCopySingleLink(writer), "reserved writer link count changed")
			payload := bytes.Repeat([]byte{31}, size)
			n, err := writer.WriteAt(payload, 0)
			drillAssert(t, err == nil, "positional fixture write failed")
			drillAssert(t, n == len(payload), "positional fixture write was short")
			drillAssert(t, writer.Sync() == nil, "positional fixture sync failed")
			reopened := drillCopyWindowsGet(ctx, t, root, "slot", false)
			info, err = reopened.Stat()
			drillAssert(t, err == nil, "reopened fixture stat failed")
			drillAssert(t, drillReserveSame(writer, info, err), "reopen lost writer identity")
			drillAssert(t, writer.Close() == nil, "reserved writer close failed")
			data, err := io.ReadAll(reopened)
			drillAssert(t, err == nil, "reopened allocation read failed")
			drillAssert(t, bytes.Equal(data, payload), "reopened allocation bytes changed")
			drillAssert(t, drillPlatformVerify(reopened, size) == nil, "reopened allocation proof failed")
			t.Log("windows in-place allocation verified")
		}},
		{"missing", func(t *testing.T, _ string, root *os.Root) {
			f, err := drillCopyOpen(ctx, root, "absent", true)
			if f != nil {
				defer func() { _ = f.Close() }()
			}
			names, listErr := drillRootNames(root)
			drillAssert(t, listErr == nil, "missing fixture listing failed")
			drillAssert(t, len(names) == 0, "missing fixture name appeared")
			drillCopyWindowsRefused(t, f, err, "existing writer created a missing file")
			drillAssert(t, errors.Is(err, fs.ErrNotExist), "missing slot did not return a not-exist error")
			t.Log("windows missing file refused")
		}},
		{"junction", func(t *testing.T, path string, root *os.Root) {
			drillAssert(t, drillPlatformMkdir(nil, root, root, "unused", "private-dir") == nil, "junction referent creation failed")
			drillCopyWindowsSlot(t, root, "private-dir/slot", 4096)
			seed := drillCopyWindowsGet(ctx, t, root, "private-dir/slot", true)
			n, err := seed.WriteAt([]byte{17}, 0)
			drillAssert(t, err == nil, "junction referent seed write failed")
			drillAssert(t, n == 1, "junction referent seed write was short")
			drillAssert(t, seed.Close() == nil, "junction referent seed close failed")
			createTestJunction(t, filepath.Join(path, "junction"), filepath.Join(path, "private-dir"))
			f, err := drillCopyOpen(ctx, root, "junction/slot", true)
			drillCopyWindowsRefused(t, f, err, "junction resolved to a writer")
			safe := drillCopyWindowsGet(ctx, t, root, "private-dir/slot", false)
			var data [1]byte
			n, err = safe.ReadAt(data[:], 0)
			drillAssert(t, err == nil, "junction referent read failed")
			drillAssert(t, n == 1, "junction referent read was short")
			drillAssert(t, data[0] == 17, "junction referent bytes changed")
			drillAssert(t, drillPlatformVerify(safe, 4096) == nil, "junction referent allocation changed")
			t.Log("windows junction refused")
		}},
		{"acl", func(t *testing.T, path string, root *os.Root) {
			drillAssert(t, os.WriteFile(filepath.Join(path, "inherited"), []byte{25}, 0o600) == nil, "inherited ACL fixture creation failed")
			f, err := drillCopyOpen(ctx, root, "inherited", true)
			drillCopyWindowsRefused(t, f, err, "writer accepted inherited ACL")
			drillCopyWindowsClass(t, err, "validation")
			t.Log("windows ACL refused")
		}},
		{"read_refusals", func(t *testing.T, path string, root *os.Root) {
			t.Run("junction", func(t *testing.T) {
				drillAssert(t, drillPlatformMkdir(nil, root, root, "unused", "private-dir") == nil, "reader junction referent creation failed")
				drillCopyWindowsSlot(t, root, "private-dir/slot", 0)
				createTestJunction(t, filepath.Join(path, "junction"), filepath.Join(path, "private-dir"))
				f, err := drillCopyOpen(ctx, root, "junction/slot", false)
				if f != nil {
					defer func() { _ = f.Close() }()
				}
				drillAssert(t, f == nil, "junction resolved to a reader")
				drillAssert(t, err != nil, "reader junction refusal returned no error")
				drillAssert(t, runtimeconfig.WindowsPrivateFailureClass(err) == "validation", "reader junction refusal bypassed private validation")
				t.Log("windows reader junction refused")
			})
			t.Run("acl", func(t *testing.T) {
				drillAssert(t, root.WriteFile("inherited", []byte{25}, 0o600) == nil, "reader inherited ACL fixture creation failed")
				f, err := drillCopyOpen(ctx, root, "inherited", false)
				if f != nil {
					defer func() { _ = f.Close() }()
				}
				drillAssert(t, f == nil, "reader accepted inherited ACL")
				drillAssert(t, err != nil, "reader inherited ACL refusal returned no error")
				drillAssert(t, runtimeconfig.WindowsPrivateFailureClass(err) == "validation", "reader ACL refusal bypassed private validation")
				t.Log("windows reader ACL refused")
			})
		}},
		{"hardlink_count", func(t *testing.T, path string, root *os.Root) {
			drillCopyWindowsSlot(t, root, "one", 4096)
			original := drillCopyWindowsGet(ctx, t, root, "one", false)
			drillAssert(t, drillCopySingleLink(original), "single fixture link failed proof")
			drillAssert(t, os.Link(filepath.Join(path, "one"), filepath.Join(path, "two")) == nil, "hard-link fixture creation failed")
			alias := drillCopyWindowsGet(ctx, t, root, "two", false)
			info, err := alias.Stat()
			drillAssert(t, err == nil, "hard-link alias stat failed")
			drillAssert(t, drillReserveSame(original, info, err), "hard-link alias identity differs")
			drillAssert(t, !drillCopySingleLink(alias), "native hard-link alias count was accepted")
			drillAssert(t, !drillCopySingleLink(original), "native hard-link original count was accepted")
			t.Log("windows hard-link count verified")
		}},
		{"sharing", func(t *testing.T, path string, root *os.Root) {
			drillCopyWindowsSlot(t, root, "slot", 4096)
			baseline := drillCopyWindowsGet(ctx, t, root, "slot", false)
			before, err := io.ReadAll(baseline)
			drillAssert(t, err == nil, "share fixture snapshot failed")
			drillAssert(t, len(before) == 4096, "share fixture has wrong initial length")
			name, err := windows.UTF16PtrFromString(filepath.Join(path, "slot"))
			drillAssert(t, err == nil, "share fixture name refused")
			held, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
			drillAssert(t, err == nil, "required share blocker failed")
			defer func() { _ = windows.CloseHandle(held) }()
			f, err := drillCopyOpen(ctx, root, "slot", true)
			drillCopyWindowsRefused(t, f, err, "share blocker permitted writer")
			drillCopyWindowsClass(t, err, "sharing_violation")
			read := drillCopyWindowsGet(ctx, t, root, "slot", false)
			data, err := io.ReadAll(read)
			drillAssert(t, err == nil, "share fixture final read failed")
			drillAssert(t, len(data) == len(before), "share refusal changed slot length")
			drillAssert(t, bytes.Equal(data, before), "share refusal changed slot bytes")
			t.Log("windows sharing refused")
		}},
		{"record_replace", func(t *testing.T, _ string, root *os.Root) {
			drillCopyWindowsSlot(t, root, drillRootRecordName, 0)
			old := drillCopyWindowsGet(ctx, t, root, drillRootRecordName, false)
			staged, err := drillPlatformCreate(nil, root, root, "unused", drillReservePending)
			drillAssert(t, err == nil, "private staged fixture creation failed")
			drillAssert(t, staged != nil, "private staged fixture returned no handle")
			defer func() { _ = staged.Close() }()
			data := []byte("next")
			n, err := staged.Write(data)
			drillAssert(t, err == nil, "private stage write failed")
			drillAssert(t, n == len(data), "private stage write was short")
			drillAssert(t, staged.Sync() == nil, "private stage file sync failed")
			pending := drillCopyWindowsGet(ctx, t, root, drillReservePending, false)
			info, err := pending.Stat()
			drillAssert(t, err == nil, "staged fixture stat failed")
			drillAssert(t, drillReserveSame(staged, info, err), "staged fixture binding failed")
			drillAssert(t, root.Rename(drillReservePending, drillRootRecordName) == nil, "replacement with old reader held failed")
			next := drillCopyWindowsGet(ctx, t, root, drillRootRecordName, false)
			info, err = next.Stat()
			drillAssert(t, err == nil, "published record stat failed")
			drillAssert(t, drillReserveSame(staged, info, err), "published record lost staged writer identity")
			drillAssert(t, !drillReserveSame(old, info, err), "published record retained old reader identity")
			drillAssert(t, staged.Close() == nil, "published stage writer close failed")
			after, err := io.ReadAll(next)
			drillAssert(t, err == nil, "record replacement read failed")
			drillAssert(t, bytes.Equal(after, data), "record replacement bytes incorrect")
			t.Log("windows record replacement verified")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			path, root := drillReserveWindowsRoot(t)
			row.run(t, path, root)
		})
	}
}

func drillCopyWindowsSlot(t *testing.T, root *os.Root, name string, length uint64) {
	t.Helper()
	f, err := drillPlatformCreate(nil, root, root, "unused", name)
	drillAssert(t, err == nil, "private fixture file creation failed")
	drillAssert(t, f != nil, "private fixture creation returned no handle")
	defer func() { _ = f.Close() }()
	if length > 0 {
		drillAssert(t, drillPlatformAllocate(f, 0, length) == nil, "fixture allocation failed")
	}
	drillAssert(t, f.Sync() == nil, "fixture file sync failed")
	drillAssert(t, f.Close() == nil, "fixture file close failed")
}

func drillCopyWindowsGet(ctx context.Context, t *testing.T, root *os.Root, name string, write bool) *os.File {
	t.Helper()
	f, err := drillCopyOpen(ctx, root, name, write)
	drillAssert(t, err == nil, "checked fixture open failed")
	drillAssert(t, f != nil, "checked fixture open returned no handle")
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func drillCopyWindowsRefused(t *testing.T, f *os.File, err error, message string) {
	t.Helper()
	if f != nil {
		_ = f.Close()
	}
	drillAssert(t, f == nil, message)
	drillAssert(t, err != nil, "refused fixture open returned no error")
}

func drillCopyWindowsClass(t *testing.T, err error, want string) {
	t.Helper()
	got := runtimeconfig.WindowsPrivateFailureClass(err)
	if got == want {
		return
	}
	switch got {
	case "none":
		drillAssert(t, false, "unexpected refusal class: none")
	case "sharing_violation":
		drillAssert(t, false, "unexpected refusal class: sharing violation")
	case "access_denied":
		drillAssert(t, false, "unexpected refusal class: access denied")
	case "validation":
		drillAssert(t, false, "unexpected refusal class: validation")
	case "other":
		drillAssert(t, false, "unexpected refusal class: other")
	default:
		drillAssert(t, false, "unexpected refusal class: unknown")
	}
}
