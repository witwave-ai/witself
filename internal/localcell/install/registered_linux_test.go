package install

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const (
	registeredHost  = "witself-service-host"
	registeredOther = "lc_ponmlkjihgfedcba"
)

// registeredLogin gives the unit folder of a login that exists only for this test.
func registeredLogin(t *testing.T) (home, units string) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("the renderer refuses the user number 0")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	removeMust(t, err)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	units = filepath.Join(home, "config", "systemd", "user")
	removeMust(t, os.MkdirAll(units, 0o700))
	return home, units
}

func registeredName(id string) string { return "witself-cell-" + id + ".service" }

func registeredText(t *testing.T, id, root, host string) []byte {
	t.Helper()
	text, err := localcell.RenderSystemdUserUnit(localcell.ServiceDescriptor{
		InstallationID: id, UID: strconv.Itoa(os.Getuid()), Root: root,
		Runtime: "local", Scope: "user", Adapter: "systemd-user",
		Payload: localcell.ServicePayload{Host: filepath.Join(root, host), Generation: "fixture"},
	})
	removeMust(t, err)
	return text
}

func registeredWrite(t *testing.T, units, id, root string) {
	t.Helper()
	removeWrite(t, units, registeredName(id), registeredText(t, id, root, registeredHost))
}

// registeredAsked answers both questions and keeps what was asked.
type registeredAsked struct {
	status   func(root string) (StatusResult, error)
	update   UpdateStatusResult
	roots    []string
	updates  []string
	contexts []context.Context
}

// registeredStopped answers for every root as a stopped cell with this ID.
func registeredStopped(id string) *registeredAsked {
	return &registeredAsked{status: func(string) (StatusResult, error) {
		return StatusResult{InstallationID: id, State: "stopped"}, nil
	}}
}

func (a *registeredAsked) find(t *testing.T) []RegisteredCell {
	t.Helper()
	return registeredCells(t.Context(), func(ctx context.Context, root string) (StatusResult, error) {
		a.roots, a.contexts = append(a.roots, root), append(a.contexts, ctx)
		return a.status(root)
	}, func(ctx context.Context, root, installation string, busy bool) UpdateStatusResult {
		a.updates, a.contexts = append(a.updates, fmt.Sprint(root, " ", installation, " ", busy)), append(a.contexts, ctx)
		return a.update
	})
}

func registeredWant(t *testing.T, got []RegisteredCell, want ...RegisteredCell) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("registered cells %+v, want %+v", got, want)
	}
}

func TestRegisteredUnits(t *testing.T) {
	for _, row := range []struct {
		name  string
		write func(t *testing.T, home, units, root string)
		found bool
	}{
		{"one_unit", func(t *testing.T, _, units, root string) { registeredWrite(t, units, removeID, root) }, true},
		{"changed_description", func(t *testing.T, _, units, root string) {
			text := string(registeredText(t, removeID, root, registeredHost))
			changed := strings.Replace(text, "Description=Witself", "Description=Witselg", 1)
			if changed == text {
				t.Fatal("the unit has no description to change")
			}
			removeWrite(t, units, registeredName(removeID), []byte(changed))
		}, false},
		{"other_host", func(t *testing.T, _, units, root string) {
			removeWrite(t, units, registeredName(removeID), registeredText(t, removeID, root, "other"))
		}, false},
		{"other_names", func(t *testing.T, _, units, root string) {
			text := registeredText(t, removeID, root, registeredHost)
			removeWrite(t, units, "."+registeredName(removeID)+".pending", text)
			removeWrite(t, units, "other.service", text)
			removeWrite(t, units, "default.target.wants/"+registeredName(removeID), text)
		}, false},
		{"link_to_a_good_unit", func(t *testing.T, home, units, root string) {
			registeredWrite(t, filepath.Join(home, "elsewhere"), removeID, root)
			removeMust(t, os.Symlink(filepath.Join(home, "elsewhere", registeredName(removeID)), filepath.Join(units, registeredName(removeID))))
		}, false},
		{"relative_folder", func(t *testing.T, home, _, root string) {
			registeredWrite(t, home, removeID, root)
			t.Chdir(home)
			t.Setenv("XDG_CONFIG_HOME", "relative")
		}, false},
		{"missing_folder", func(t *testing.T, _, units, _ string) { removeMust(t, os.Remove(units)) }, false},
		{"folder_is_a_file", func(t *testing.T, _, units, _ string) {
			removeMust(t, os.Remove(units))
			removeMust(t, os.WriteFile(units, nil, 0o600))
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			home, units := registeredLogin(t)
			root := filepath.Join(home, "cell")
			row.write(t, home, units, root)
			asked := registeredStopped(removeID)
			got := asked.find(t)
			if row.found {
				registeredWant(t, got, RegisteredCell{Root: root})
				return
			}
			registeredWant(t, got)
			if len(asked.roots) != 0 || len(asked.updates) != 0 {
				t.Fatalf("asked for the status of %q and the update of %q", asked.roots, asked.updates)
			}
		})
	}
	// Each name needs exactly one of the renderer's four escapes, and the blank none.
	for _, row := range []struct{ name, root string }{
		{"blank", "local cell"}, {"quote", `a"b`}, {"percent", "100%"}, {"dollar", "$HOME"}, {"backslash", `a\b`},
		{"all", `a "b" 100% $HOME \c\\d $$ %%`},
	} {
		t.Run("escaped_"+row.name, func(t *testing.T) {
			home, units := registeredLogin(t)
			root := filepath.Join(home, row.root)
			registeredWrite(t, units, removeID, root)
			registeredWant(t, registeredStopped(removeID).find(t), RegisteredCell{Root: root})
		})
	}
	t.Run("fifo", func(t *testing.T) {
		_, units := registeredLogin(t)
		removeMust(t, unix.Mkfifo(filepath.Join(units, registeredName(removeID)), 0o600))
		done := make(chan []RegisteredCell, 1)
		go func() { done <- registeredStopped(removeID).find(t) }()
		select {
		case got := <-done:
			registeredWant(t, got)
		case <-time.After(5 * time.Second):
			t.Fatal("a FIFO with the name of a unit stopped the search")
		}
	})
	// The IDs sort the other way round than the roots.
	t.Run("sorted_by_root", func(t *testing.T) {
		home, units := registeredLogin(t)
		first, second := filepath.Join(home, "a"), filepath.Join(home, "b")
		registeredWrite(t, units, "lc_z", first)
		registeredWrite(t, units, "lc_a", second)
		asked := &registeredAsked{status: func(root string) (StatusResult, error) {
			return StatusResult{InstallationID: map[string]string{first: "lc_z", second: "lc_a"}[root], State: "stopped"}, nil
		}}
		registeredWant(t, asked.find(t), RegisteredCell{Root: first}, RegisteredCell{Root: second})
	})
}

func registeredUpdate(token update.ResultToken, reason update.ResultReason) UpdateStatusResult {
	return UpdateStatusResult{UpdateResult: UpdateResult{Token: token, Reason: reason}}
}

func TestRegisteredQuestions(t *testing.T) {
	held := registeredUpdate(update.ResultHeld, update.ReasonActivationPending)
	for _, row := range []struct {
		name   string
		status StatusResult
		err    error
		listed bool
		busy   bool
	}{
		{"not_installed", StatusResult{}, StatusNotInstalled, false, false},
		{"another_installation", StatusResult{InstallationID: registeredOther, State: "stopped"}, nil, false, false},
		{"unreadable", StatusResult{}, StatusUnreadable, true, false},
		{"busy", StatusResult{InstallationID: removeID, State: "busy"}, nil, true, true},
		{"unfinished", StatusResult{InstallationID: removeID, State: "unfinished"}, nil, true, false},
		{"stopped", StatusResult{InstallationID: removeID, State: "stopped"}, nil, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			home, units := registeredLogin(t)
			root := filepath.Join(home, "cell")
			registeredWrite(t, units, removeID, root)
			asked := &registeredAsked{update: held, status: func(string) (StatusResult, error) { return row.status, row.err }}
			got := asked.find(t)
			if !slices.Equal(asked.roots, []string{root}) {
				t.Fatalf("asked for the status of %q", asked.roots)
			}
			var want []RegisteredCell
			var updates []string
			if row.listed {
				want = []RegisteredCell{{Root: root, Open: true}}
				updates = []string{fmt.Sprint(root, " ", removeID, " ", row.busy)}
			}
			if !slices.Equal(asked.updates, updates) {
				t.Fatalf("asked for the updates %q, want %q", asked.updates, updates)
			}
			registeredWant(t, got, want...)
		})
	}
	for _, row := range []struct {
		name   string
		update UpdateStatusResult
		open   bool
	}{
		{"unfinished_busy", registeredUpdate(update.ResultUnfinished, update.ReasonBusy), true},
		{"unfinished_records_not_readable", registeredUpdate(update.ResultUnfinished, update.ReasonRecordsNotReadable), false},
		{"unfinished_state_unclear", registeredUpdate(update.ResultUnfinished, update.ReasonStateUnclear), false},
		{"held", held, true},
		{"updated", registeredUpdate(update.ResultUpdated, ""), false},
		{"not_updated", registeredUpdate(update.ResultNotUpdated, update.ReasonDiscarded), false},
		{"not_updated_not_ready", registeredUpdate(update.ResultNotUpdatedNotReady, update.ReasonDiscarded), false},
		{"updated_not_ready_settlement_unfinished", registeredUpdate(update.ResultUpdatedNotReady, update.ReasonSettlementUnfinished), false},
		{"updated_not_ready_data_held", registeredUpdate(update.ResultUpdatedNotReady, update.ReasonDataHeld), false},
		{"nothing_to_say", UpdateStatusResult{}, false},
	} {
		t.Run("answer_"+row.name, func(t *testing.T) {
			home, units := registeredLogin(t)
			root := filepath.Join(home, "cell")
			registeredWrite(t, units, removeID, root)
			asked := registeredStopped(removeID)
			asked.update = row.update
			registeredWant(t, asked.find(t), RegisteredCell{Root: root, Open: row.open})
		})
	}
	t.Run("own_time_for_each_cell", func(t *testing.T) {
		home, units := registeredLogin(t)
		registeredWrite(t, units, removeID, filepath.Join(home, "a"))
		registeredWrite(t, units, registeredOther, filepath.Join(home, "b"))
		asked := &registeredAsked{}
		asked.status = func(string) (StatusResult, error) {
			if len(asked.roots) == 2 && (asked.contexts[0].Err() == nil || asked.contexts[2].Err() != nil) {
				t.Error("the time of the first cell still ran, or the second had none")
			}
			return StatusResult{}, StatusUnreadable
		}
		if got := asked.find(t); len(got) != 2 || len(asked.contexts) != 4 {
			t.Fatalf("found %+v with %d questions, want two cells with two each", got, len(asked.contexts))
		}
		var ends [4]time.Time
		for i, ctx := range asked.contexts {
			end, ok := ctx.Deadline()
			if !ok || time.Until(end) > 10*time.Second {
				t.Fatalf("question %d has no limit of ten seconds", i)
			}
			ends[i] = end
		}
		if !ends[0].Equal(ends[1]) || !ends[2].Equal(ends[3]) || ends[0].Equal(ends[2]) {
			t.Fatal("the two cells do not have one limit each")
		}
	})
}

// Everything is real here, except that no systemd knows the unit.
func TestRegisteredCells(t *testing.T) {
	for _, row := range []struct {
		name             string
		unit, line, held bool
		listed, open     bool
	}{
		{name: "no_unit"}, // The installation stands, but nothing names it.
		{name: "unit", unit: true, listed: true},
		{name: "open_line", unit: true, line: true, listed: true},
		{name: "open_line_and_held_lock", unit: true, line: true, held: true, listed: true, open: true},
		{name: "held_lock", unit: true, held: true, listed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if os.Getuid() == 0 {
				t.Skip("the renderer refuses the user number 0")
			}
			r, _ := removeFixture(t)
			home := removeLogin(t, r.Root)
			removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
			if row.unit {
				registeredWrite(t, filepath.Join(home, "config", "systemd", "user"), removeID, r.Root)
			}
			if row.line {
				removeOpenOperation(t, r.Root, "update")
			}
			if row.held {
				removeHeld(t, r.Root, ".owner.lock")
			}
			var want []RegisteredCell
			if row.listed {
				want = []RegisteredCell{{Root: r.Root, Open: row.open}}
			}
			before := removeSnapshot(t, filepath.Dir(r.Root))
			registeredWant(t, RegisteredCells(t.Context()), want...)
			if !maps.Equal(before, removeSnapshot(t, filepath.Dir(r.Root))) {
				t.Fatal("the search changed the cell or the login")
			}
		})
	}
}
