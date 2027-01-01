package localcell

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// The target programs read only the candidate. Source and witness reads keep
// the source cell's programs.
func (s updateStore) withUpdateTargetPostgres(ctx context.Context, intent updatePermitIntent, needPostgres bool, use func(*Cell) error) error {
	if needPostgres && filepath.Base(intent.Program) != "postgres" || !updateProcessHolds(ctx, s) {
		return errUpdatePGControl
	}
	root := s.hold.directories[0]
	dir := filepath.Dir(intent.Program)
	type targetTool struct {
		name, digest string
		stat         unix.Stat_t
	}
	tools := []targetTool{{name: filepath.Join(dir, "pg_controldata"), digest: s.targetControlDigest}}
	if needPostgres {
		tools = append(tools, targetTool{name: intent.Program, digest: intent.ProgramDigest})
	}
	for i := range tools {
		tool := &tools[i]
		f, err := openUpdateCapacityEntry(root, tool.name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY)
		if err != nil {
			return errUpdatePGControl
		}
		defer func() { _ = f.Close() }()
		if unix.Fstat(int(f.Fd()), &tool.stat) != nil || tool.stat.Mode&unix.S_IFMT != unix.S_IFREG || tool.stat.Nlink != 1 {
			return errUpdatePGControl
		}
		hash := sha256.New()
		if _, err := io.Copy(hash, checkpointContextReader{ctx: ctx, reader: f}); err != nil || hex.EncodeToString(hash.Sum(nil)) != tool.digest {
			return errUpdatePGControl
		}
	}
	if !updateProcessHolds(ctx, s) {
		return errUpdatePGControl
	}
	cfg := s.cell.cfg
	cfg.Binaries.PostgresDir = filepath.Join(cfg.Root, dir)
	err := use(&Cell{cfg: cfg})
	for _, tool := range tools {
		if named, err := updateCopyStat(root, tool.name); err != nil || !sameUpdateCopySource(named, tool.stat) {
			return errUpdatePGControl
		}
	}
	return err
}
