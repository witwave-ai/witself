package localcell

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"slices"
	"strings"
)

// The transfer seams receive only the files already opened for this leaf.
var (
	drillCopyReadAt  func(*os.File, []byte, int64) (int, error)
	drillCopyWriteAt func(*os.File, []byte, int64) (int, error)
	// Test fault on the scoped writer open result, before classification.
	drillCopyWriterOpened func(*os.File) error
	drillCopyWriterSync   = (*os.File).Sync
	drillCopyWriterClose  = (*os.File).Close
)

func drillCopyTransfer(ctx context.Context, source, writer *os.File, size int64, buffer []byte) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	hash := sha256.New()
	for off := int64(0); off < size; {
		if err := ctx.Err(); err != nil {
			return digest, drillCopyCancelled(err)
		}
		chunk := buffer[:min(int64(len(buffer)), size-off)]
		var n int
		var err error
		if read := drillCopyReadAt; read != nil {
			n, err = read(source, chunk, off)
		} else {
			n, err = source.ReadAt(chunk, off)
		}
		if n != len(chunk) || err != nil {
			return digest, drillCopySourceReadFailure(ctx)
		}
		if err := ctx.Err(); err != nil {
			return digest, drillCopyCancelled(err)
		}
		if write := drillCopyWriteAt; write != nil {
			n, err = write(writer, chunk, off)
		} else {
			n, err = writer.WriteAt(chunk, off)
		}
		if n != len(chunk) || err != nil {
			return digest, drillCopyWriteFailure(ctx, err)
		}
		_, _ = hash.Write(chunk)
		off += int64(n)
	}
	if err := ctx.Err(); err != nil {
		return digest, drillCopyCancelled(err)
	}
	var tail [1]byte
	if n, err := source.ReadAt(tail[:], size); n != 0 || err != io.EOF {
		return digest, drillCopySourceReadFailure(ctx)
	}
	copy(digest[:], hash.Sum(nil))
	return digest, nil
}

func drillCopySourceReadFailure(ctx context.Context) error {
	return drillCopyFailure(ctx, nil, "source_changed")
}

func drillCopyWriteFailure(ctx context.Context, err error) error {
	return drillCopyFailure(ctx, err, "copy_io")
}

// drillCopyOpenFailure preserves the closed cause from the retrying open.
func drillCopyOpenFailure(ctx context.Context, err error, phase string) error {
	if cut := ctx.Err(); cut != nil {
		return drillCopyCancelled(cut)
	}
	if refused, ok := err.(drillCopyError); ok {
		if refused.reason == "copy_io" {
			refused.reason = phase
		}
		return refused
	}
	return drillCopyFailure(ctx, err, phase)
}

func (s *drillCopyState) copyFile(ctx context.Context, entry checkpointInventoryEntry, buffer []byte) error {
	source, err := drillCopyOpenRetry(ctx, s.source, entry.Path, false, s.budget, s.ops)
	if err != nil {
		return drillCopyOpenFailure(ctx, err, "source_changed")
	}
	defer func() { _ = source.Close() }()
	if info, err := source.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() != *entry.Size {
		return drillCopyFailure(ctx, err, "source_changed")
	}
	anchor, err := drillCopyOpenRetry(ctx, s.clone, entry.Path, false, s.budget, s.ops)
	if err != nil {
		return drillCopyOpenFailure(ctx, err, "target_shape")
	}
	defer func() {
		if anchor != nil {
			_ = anchor.Close()
		}
	}()
	if err := drillCopyCheckFile(ctx, anchor, *entry.Size, true); err != nil {
		return drillCopyOpenFailure(ctx, err, "target_shape")
	}
	s.stage("copy_before_writer")
	writer, err := drillCopyOpenRetry(ctx, s.clone, entry.Path, true, s.budget, s.ops, drillCopyWriterOpened)
	if err != nil {
		return drillCopyOpenFailure(ctx, err, "copy_io")
	}
	defer func() {
		if writer != nil {
			_ = writer.Close()
		}
	}()
	writerInfo, err := writer.Stat()
	if !drillReserveSame(anchor, writerInfo, err) {
		return drillCopyFailure(ctx, err, "target_moved")
	}
	if drillReserveSame(source, writerInfo, err) || !drillCopySingleLink(writer) {
		return drillCopyFailure(ctx, nil, "target_alias")
	}
	s.stage("copy_before_write_pair")
	if !drillCopySameName(ctx, s.clone, entry.Path, writer) {
		return drillCopyFailure(ctx, nil, "target_moved")
	}
	err = anchor.Close()
	anchor = nil
	if err != nil {
		return drillCopyFailure(ctx, err, "copy_io")
	}
	digest, err := drillCopyTransfer(ctx, source, writer, *entry.Size, buffer)
	if err != nil {
		return err
	}
	if hex.EncodeToString(digest[:]) != entry.SHA256 {
		return drillCopyFailure(ctx, nil, "source_changed")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	if err := drillCopyWriterSync(writer); err != nil {
		return drillCopyFailure(ctx, err, "copy_io")
	}
	s.stage("copy_file_synced")
	if !drillCopySameName(ctx, s.clone, entry.Path, writer) {
		return drillCopyFailure(ctx, nil, "target_moved")
	}
	err = drillCopyWriterClose(writer)
	writer = nil
	s.stage("copy_file_closed")
	if err != nil {
		return drillCopyWriteFailure(ctx, err)
	}
	return drillCopyContextResult(ctx)
}

func (c *Cell) runDrillCopy(ctx context.Context, s *drillCopyState) (checkpointVerifyResult, error) {
	if !drillCopySupported {
		return "", drillCopyFailure(ctx, nil, "unsupported_fs")
	}
	if err := c.checkDrillCopyBindings(ctx, s); err != nil {
		return "", err
	}
	buffer := make([]byte, 128<<10)
	for _, entry := range s.inventory.Entries {
		if entry.Type == "file" {
			if err := s.copyFile(ctx, entry, buffer); err != nil {
				return "", err
			}
		}
	}
	if err := c.checkCopyRecord(ctx, s); err != nil {
		return "", err
	}
	if err := c.publishDrillCopyRecord(ctx, s, "copied"); err != nil {
		return "", err
	}
	c.drillRootStage("copy_copied")
	if err := c.verifyClone(ctx, s); err != nil {
		return "", err
	}
	c.drillRootStage("copy_proved")
	if err := c.checkCopyRecord(ctx, s); err != nil {
		return "", err
	}
	if err := c.publishDrillCopyRecord(ctx, s, "verified"); err != nil {
		return "", err
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return "", err
	}
	return checkpointIntegrityVerified, nil
}

func (c *Cell) verifyClone(ctx context.Context, s *drillCopyState) error {
	if err := c.checkDrillCopyBindings(ctx, s); err != nil {
		return err
	}
	if err := drillCopyCheckTree(ctx, s.clone, s.planned, false); err != nil {
		if ctx.Err() == nil && s.copyMissingCustody(ctx) {
			return drillCopyFailure(ctx, nil, "missing_custody")
		}
		return drillCopyOpenFailure(ctx, err, "target_shape")
	}
	for _, entry := range s.inventory.Entries {
		if entry.Type != "file" {
			continue
		}
		leaf, err := drillCopyOpenRetry(ctx, s.clone, entry.Path, false, s.budget, s.ops)
		if err != nil {
			return drillCopyOpenFailure(ctx, err, "target_shape")
		}
		checked := drillCopyCheckFile(ctx, leaf, *entry.Size, true)
		if checked == nil && drillCopyDigest(ctx, leaf, entry) != nil {
			checked = drillCopyFailure(ctx, nil, "copy_mismatch")
		}
		if err := drillCopyCloseChecked(leaf, checked); err != nil {
			return drillCopyOpenFailure(ctx, err, "copy_io")
		}
	}
	allowance, err := drillCopyOpenRetry(ctx, s.drill, drillReserveAllowance, false, s.budget, s.ops)
	if err != nil {
		return drillCopyOpenFailure(ctx, err, "target_shape")
	}
	if err := drillCopyCloseChecked(allowance, drillCopyCheckFile(ctx, allowance, int64(s.allowance), true)); err != nil {
		return drillCopyOpenFailure(ctx, err, "copy_io")
	}
	return drillCopyContextResult(ctx)
}

// Diagnose an exact missing custody name only after the whole tree refused.
func (s *drillCopyState) copyMissingCustody(ctx context.Context) bool {
	if names, err := drillRootNames(s.clone); err == nil && !slices.Contains(names, "run") {
		return true
	}
	for name, expected := range s.planned {
		if ctx.Err() != nil {
			return false
		}
		if name != "run" && !strings.HasPrefix(name, "run/") {
			continue
		}
		dir, err := drillReserveRoot(s.clone, name)
		if err != nil {
			continue
		}
		names, err := drillRootNames(dir)
		if dir.Close() != nil || err != nil {
			continue
		}
		for _, child := range expected {
			if !slices.Contains(names, child) {
				return true
			}
		}
	}
	return false
}
