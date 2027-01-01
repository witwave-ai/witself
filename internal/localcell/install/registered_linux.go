package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/hostentry"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

// A cell that does not answer in this time is listed without an open update.
const registeredCellTimeout = 10 * time.Second

// RegisteredCells lists the cells that have a unit in this login's systemd folder, sorted by root.
// No record names every root, so that folder is the only index. Nothing is unsafe when a cell stays
// unseen: no cell runs the client program, and every release that reads the records of an open update
// can go on with it. Unseen are a cell without a registration or with one that was cut before its unit
// had only one name, a cell of another login (sudo is one) or under another XDG_CONFIG_HOME, and an
// update before its opening line. A root that cannot be read is listed, and it is open only if the
// records of its update still say held. Nothing is written, and no lock is waited for.
func RegisteredCells(ctx context.Context) []RegisteredCell {
	return registeredCells(ctx, func(ctx context.Context, root string) (StatusResult, error) {
		return installationStatus(ctx, root, false)
	}, UpdateStatus)
}

func registeredCells(ctx context.Context, status func(context.Context, string) (StatusResult, error),
	updateStatus func(context.Context, string, string, bool) UpdateStatusResult) []RegisteredCell {
	// Without a usable folder the adapter gives a bare name, and "." must not be read for it.
	unit := plannedPaths(localcell.NewServiceAdapter(), localcell.ServiceDescriptor{}).unit
	if !filepath.IsAbs(unit) {
		return nil
	}
	dir, err := os.OpenFile(filepath.Dir(unit), os.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil
	}
	var cells []RegisteredCell
	for _, name := range names {
		id, root := registeredUnit(dir, name)
		if root == "" {
			continue
		}
		bounded, cancel := context.WithTimeout(ctx, registeredCellTimeout)
		answer, err := status(bounded, root)
		// Without an installation, or with another one, the unit is a leftover.
		if err == nil && answer.InstallationID == id || err != nil && !errors.Is(err, StatusNotInstalled) {
			got := updateStatus(bounded, root, id, answer.State == "busy")
			cells = append(cells, RegisteredCell{Root: root, Open: got.Token == update.ResultHeld ||
				got.Token == update.ResultUnfinished && got.Reason == update.ReasonBusy})
		}
		cancel()
	}
	slices.SortFunc(cells, func(a, b RegisteredCell) int { return strings.Compare(a.Root, b.Root) })
	return cells
}

// registeredUnit gives the ID and the root of a unit that this program would write with the same
// bytes, and no root for any other file. The renderer refuses control characters, so the root is
// safe to print.
func registeredUnit(dir *os.File, name string) (id, root string) {
	id = strings.TrimSuffix(strings.TrimPrefix(name, "witself-cell-"), ".service")
	if name != "witself-cell-"+id+".service" {
		return "", ""
	}
	f, err := registrationFile(dir, name, unix.O_RDONLY)
	if err != nil {
		return "", ""
	}
	text, err := registrationBytes(f)
	if f.Close() != nil || err != nil {
		return "", ""
	}
	_, line, _ := strings.Cut(text, "\nExecStart=\"")
	line, _, _ = strings.Cut(line, "\n")
	// RenderSystemdUserUnit escapes these four.
	host := strings.NewReplacer(`\\`, `\`, `\"`, `"`, "%%", "%", "$$", "$").Replace(strings.TrimSuffix(line, `"`))
	want, err := localcell.RenderSystemdUserUnit(localcell.ServiceDescriptor{
		InstallationID: id, UID: strconv.Itoa(os.Getuid()), Root: filepath.Dir(host),
		Runtime: "local", Scope: "user", Adapter: "systemd-user",
		// The unit does not name the generation, but the renderer wants one.
		Payload: localcell.ServicePayload{Host: host, Generation: "any"},
	})
	if err != nil || text != string(want) || filepath.Base(host) != hostentry.BinaryName {
		return "", ""
	}
	return id, filepath.Dir(host)
}
