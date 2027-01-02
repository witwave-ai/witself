package localcell

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func (s *updateCommandScope) useCommandTarget(ctx context.Context, target port.Target) error {
	return s.withCommandRead(ctx, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		// Cold admission reads the source store before entering its own reading.
		if s.coldAdmitting {
			return errUpdateCommandUnavailable
		}

		noVersions := target.PostgreSQL == "" && target.Server == "" && target.Worker == ""
		allVersions := target.PostgreSQL != "" && target.Server != "" && target.Worker != ""
		if !noVersions && !allVersions {
			return errUpdateStoreScope
		}
		switch {
		case s.target.Control == "":
			bound, err := s.store.underUpdateTarget(target.Control)
			if err != nil {
				return err
			}
			s.store = &bound
		case target == s.target:
			return nil
		case target.Control != s.target.Control || s.target.PostgreSQL != "":
			return errUpdateStoreScope
		}
		s.target = target
		return nil
	})
}

func (s *updateCommandScope) keptTargetVersions() (postgresql, server, worker string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.target.PostgreSQL, s.target.Server, s.target.Worker
}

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
