//go:build !windows

package localcell

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

const markOperationDir = "journal/updates/" + journalUpdateTestID

type markFixture struct {
	t        *testing.T
	cell     *Cell
	manifest *Manifest
}

func newMarkFixture(t *testing.T) markFixture {
	t.Helper()
	c, m := unitCell(t)
	return markFixture{t, c, m}
}

func (f markFixture) path(name string) string { return f.cell.path(filepath.FromSlash(name)) }

func (f markFixture) write(name, data string) {
	f.t.Helper()
	path := f.path(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f markFixture) remove(name string) {
	f.t.Helper()
	if err := os.RemoveAll(f.path(name)); err != nil {
		f.t.Fatal(err)
	}
}

func (f markFixture) updateManifest(change func(*Manifest)) {
	f.t.Helper()
	change(f.manifest)
	if err := writeAtomic(f.path("manifest.json"), f.manifest, nil); err != nil {
		f.t.Fatal(err)
	}
}

func (f markFixture) fence(id string) {
	f.t.Helper()
	f.write("journal/maintenance.json", string(updateMaintenanceBytes(maintenanceFence{
		Generation: 2, OperationID: id, Since: time.Unix(1, 0).UTC(),
	})))
}

func (f markFixture) moveTicket(change func(*update.MoveTicket)) {
	f.t.Helper()
	ticket := update.MoveTicket{
		Version: 1, Generation: 2, InstallationID: f.manifest.InstallationID,
		OperationID: journalUpdateTestID, Root: f.cell.cfg.Root, Lineage: "lineage",
		OldMove: update.DataMove{From: "pg", To: "source/pg"}, NewMove: update.DataMove{From: "copy/pg", To: "pg"},
		OldData: "old_data", NewData: "new_data", OldInventory: strings.Repeat("a", 64),
		OldControl: strings.Repeat("c", 64), OldState: update.MoveSourceExact, NewInventory: strings.Repeat("b", 64),
		Witness: strings.Repeat("d", 64),
		Target:  update.ManifestTuple{PostgreSQLVersion: "16.10", ServerVersion: "1.2.3", WorkerVersion: "1.2.3"},
	}
	ticket.Final.Attempt = "attempt_abcdefghijklmnop"
	ticket.Final.Digest = strings.Repeat("e", 64)
	if change != nil {
		change(&ticket)
	}
	data, err := ticket.Canonical()
	if err != nil {
		f.t.Fatal(err)
	}
	f.write(markOperationDir+"/move.json", string(data))
}

func (f markFixture) firstMove() {
	f.t.Helper()
	f.remove("pg")
	f.write("journal/operations.jsonl", journalUpdateTestOpen(journalUpdateTestID))
	f.fence(journalUpdateTestID)
	f.write(markOperationDir+"/source/pg/PG_VERSION", "16\n")
	f.write(markOperationDir+"/copy/pg/PG_VERSION", "16\n")
	f.moveTicket(nil)
}

func (f markFixture) check(ctx context.Context, want update.NextProof, unreadable bool) {
	f.t.Helper()
	got, err := f.cell.readUpdateMark(ctx)
	if got != want || (err != nil) != unreadable {
		f.t.Fatalf("mark = %d, error = %v, want mark %d and error presence %t", got, err, want, unreadable)
	}
}

func TestReadUpdateMark(t *testing.T) {
	for _, row := range []struct {
		name       string
		prepare    func(markFixture)
		want       update.NextProof
		unreadable bool
	}{
		{name: "begun", want: update.NextExact},
		{name: "no_pg_directory", prepare: func(f markFixture) { f.remove("pg") }, want: update.NextExact},
		{name: "missing_manifest", prepare: func(f markFixture) { f.remove("manifest.json") }, want: update.NextOther},
		{name: "uninstalled", prepare: func(f markFixture) {
			f.updateManifest(func(m *Manifest) { m.Installed = false })
		}, want: update.NextOther},
		{name: "retained", prepare: func(f markFixture) {
			f.updateManifest(func(m *Manifest) { m.RemovalRetained = true })
		}, want: update.NextOther},
		{name: "abandoned_install", prepare: func(f markFixture) {
			f.write("journal/operations.jsonl", journalUpdateTestLine("install", "operation", "started", ""))
			f.write("journal/maintenance.json", "broken")
		}, want: update.NextOther},
		{name: "entry", prepare: func(f markFixture) { f.write("witself-service-host", "entry") }, want: update.NextOther},
		{name: "entry_next", prepare: func(f markFixture) { f.write(".witself-service-host.next", "entry") }, want: update.NextOther},
		{name: "descriptor", prepare: func(f markFixture) { f.write("service/descriptor.json", "descriptor") }, want: update.NextOther},
		{name: "open_update", prepare: func(f markFixture) {
			f.write("journal/operations.jsonl", journalUpdateTestOpen(journalUpdateTestID))
		}, want: update.NextExact},
		{name: "fence_only", prepare: func(f markFixture) { f.fence(journalUpdateTestID) }, want: update.NextExact},
		{name: "open_start", prepare: func(f markFixture) {
			f.write("journal/operations.jsonl", journalUpdateTestLine("start", "operation", "started", ""))
		}, want: update.NextExact},
		{name: "damaged_manifest", prepare: func(f markFixture) { f.write("manifest.json", "broken") }, unreadable: true},
		{name: "damaged_journal", prepare: func(f markFixture) { f.write("journal/operations.jsonl", "broken\n") }, unreadable: true},
		{name: "damaged_fence", prepare: func(f markFixture) { f.write("journal/maintenance.json", "broken") }, unreadable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newMarkFixture(t)
			if row.prepare != nil {
				row.prepare(f)
			}
			f.check(t.Context(), row.want, row.unreadable)
		})
	}
}

func TestReadUpdateMarkReadsDatabaseMarkFirst(t *testing.T) {
	for _, record := range []string{"manifest.json", "journal/operations.jsonl", "journal/maintenance.json", markOperationDir + "/move.json"} {
		t.Run(record, func(t *testing.T) {
			f := newMarkFixture(t)
			f.firstMove()
			f.write(record, "broken\n")
			f.write("pg/PG_VERSION", "16\n")
			f.check(t.Context(), update.NextAbsent, false)
		})
	}
}

func TestReadUpdateMarkFirstMove(t *testing.T) {
	const ticket = markOperationDir + "/move.json"
	for _, row := range []struct {
		name       string
		change     func(markFixture)
		want       update.NextProof
		unreadable bool
	}{
		{name: "exact", want: update.NextAbsent},
		{name: "line_without_fence", change: func(f markFixture) { f.remove("journal/maintenance.json") }, want: update.NextAbsent},
		{name: "fence_without_line", change: func(f markFixture) { f.remove("journal/operations.jsonl") }, want: update.NextAbsent},
		{name: "fence_other_operation", change: func(f markFixture) { f.fence("other_operation") }, want: update.NextOther},
		{name: "root_pg_stands", change: func(f markFixture) {
			f.write("pg/other", "data")
		}, want: update.NextOther},
		{name: "copy_pg_missing", change: func(f markFixture) {
			f.remove(markOperationDir + "/copy/pg")
			f.write("service/descriptor.json", "descriptor")
		}, want: update.NextOther},
		{name: "copy_pg_missing_marked", change: func(f markFixture) { f.remove(markOperationDir + "/copy/pg") }, want: update.NextExact},
		{name: "source_pg_missing", change: func(f markFixture) { f.remove(markOperationDir + "/source/pg") }, want: update.NextOther},
		{name: "copy_version_missing", change: func(f markFixture) { f.remove(markOperationDir + "/copy/pg/PG_VERSION") }, want: update.NextOther},
		{name: "source_version_missing", change: func(f markFixture) { f.remove(markOperationDir + "/source/pg/PG_VERSION") }, want: update.NextOther},
		{name: "ticket_missing", change: func(f markFixture) { f.remove(ticket) }, want: update.NextOther},
		{name: "ticket_damaged", change: func(f markFixture) { f.write(ticket, "broken") }, want: update.NextOther},
		{name: "ticket_not_canonical", change: func(f markFixture) {
			data, err := os.ReadFile(f.path(ticket))
			if err != nil {
				f.t.Fatal(err)
			}
			f.write(ticket, string(data)+"\n")
		}, want: update.NextOther},
		{name: "different_installation", change: func(f markFixture) {
			f.moveTicket(func(m *update.MoveTicket) { m.InstallationID = "other_installation" })
		}, want: update.NextOther},
		{name: "different_root", change: func(f markFixture) {
			f.moveTicket(func(m *update.MoveTicket) { m.Root += "-other" })
		}, want: update.NextOther},
		{name: "different_operation", change: func(f markFixture) {
			f.moveTicket(func(m *update.MoveTicket) { m.OperationID = "other_operation" })
		}, want: update.NextOther},
		{name: "different_generation", change: func(f markFixture) {
			f.moveTicket(func(m *update.MoveTicket) { m.Generation++ })
		}, want: update.NextOther},
		{name: "ticket_oversized", change: func(f markFixture) {
			f.write(ticket, strings.Repeat("x", 1<<20+1))
		}, unreadable: true},
		{name: "ticket_nonprivate", change: func(f markFixture) {
			if err := os.Chmod(f.path(ticket), 0o644); err != nil {
				f.t.Fatal(err)
			}
		}, unreadable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newMarkFixture(t)
			f.firstMove()
			if row.change != nil {
				row.change(f)
			}
			f.check(t.Context(), row.want, row.unreadable)
		})
	}
}

func TestReadUpdateMarkWrongName(t *testing.T) {
	for _, row := range []struct {
		name                             string
		directory, firstMove, unreadable bool
	}{
		{name: "pg", directory: true},
		{name: "pg/PG_VERSION"},
		{name: "service", directory: true},
		{name: "service/descriptor.json"},
		{name: "witself-service-host"},
		{name: ".witself-service-host.next"},
		{name: "manifest.json", unreadable: true},
		{name: "journal", directory: true},
		{name: "journal/operations.jsonl", unreadable: true},
		{name: "journal/maintenance.json", unreadable: true},
		{name: "journal/updates", directory: true, firstMove: true},
		{name: markOperationDir, directory: true, firstMove: true},
		{name: markOperationDir + "/move.json", firstMove: true},
		{name: markOperationDir + "/copy", directory: true, firstMove: true},
		{name: markOperationDir + "/copy/pg", directory: true, firstMove: true},
		{name: markOperationDir + "/copy/pg/PG_VERSION", firstMove: true},
		{name: markOperationDir + "/source", directory: true, firstMove: true},
		{name: markOperationDir + "/source/pg", directory: true, firstMove: true},
		{name: markOperationDir + "/source/pg/PG_VERSION", firstMove: true},
	} {
		kinds := []string{"link", "directory"}
		if row.directory {
			kinds = []string{"link", "file", "public_directory"}
		}
		for _, kind := range kinds {
			t.Run(row.name+"/"+kind, func(t *testing.T) {
				f := newMarkFixture(t)
				if row.firstMove {
					f.firstMove()
				}
				path := f.path(row.name)
				var err error
				if row.directory && kind != "file" {
					if err := os.MkdirAll(path, 0o700); err != nil {
						t.Fatal(err)
					}
					if kind == "link" {
						outside := path + "-other"
						if err := os.Rename(path, outside); err != nil {
							t.Fatal(err)
						}
						err = os.Symlink(outside, path)
					} else {
						err = os.Chmod(path, 0o755)
					}
				} else {
					f.remove(row.name)
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					switch kind {
					case "link":
						err = os.Symlink("absent", path)
					case "directory":
						err = os.Mkdir(path, 0o700)
					case "file":
						err = os.WriteFile(path, nil, 0o600)
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				want := update.NextOther
				if row.unreadable {
					want = 0
				}
				f.check(t.Context(), want, row.unreadable)
			})
		}
	}
}

func TestReadUpdateMarkUnreadableAndCancelled(t *testing.T) {
	t.Run("unreadable_name", func(t *testing.T) {
		f := newMarkFixture(t)
		f.cell.cfg.Root = f.path(strings.Repeat("x", 4096))
		got, err := f.cell.readUpdateMark(t.Context())
		if got != 0 || !errors.Is(err, syscall.ENAMETOOLONG) {
			t.Fatalf("unreadable mark = %d, error = %v", got, err)
		}
	})
	t.Run("cancelled_before_database", func(t *testing.T) {
		f := newMarkFixture(t)
		f.write("pg/PG_VERSION", "16\n")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		got, err := f.cell.readUpdateMark(ctx)
		if got != 0 || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled mark = %d, error = %v", got, err)
		}
	})
}

func TestReadUpdateMarkLeavesTreeAlone(t *testing.T) {
	for _, name := range []string{"begun", "first_move"} {
		t.Run(name, func(t *testing.T) {
			f := newMarkFixture(t)
			want := update.NextExact
			if name == "first_move" {
				f.firstMove()
				want = update.NextAbsent
			} else {
				f.write("journal/operations.jsonl", journalUpdateTestClosed())
			}
			before := markSnapshot(t, f.cell.cfg.Root)
			oldSync, oldDirectorySync := syncFile, syncJournalDirectory
			t.Cleanup(func() { syncFile, syncJournalDirectory = oldSync, oldDirectorySync })
			syncFile = func(*os.File) error { t.Fatal("mark reader synced a file"); return nil }
			syncJournalDirectory = func(string) error { t.Fatal("mark reader synced a journal directory"); return nil }
			f.check(t.Context(), want, false)
			if after := markSnapshot(t, f.cell.cfg.Root); !reflect.DeepEqual(before, after) {
				t.Fatal("mark reader changed the names, sizes, times, permissions or contents")
			}
		})
	}
}

type markMember struct {
	size, modified int64
	mode           os.FileMode
	contents       string
}

func markSnapshot(t *testing.T, root string) map[string]markMember {
	t.Helper()
	snapshot := make(map[string]markMember)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		member := markMember{size: info.Size(), modified: info.ModTime().UnixNano(), mode: info.Mode()}
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			member.contents = string(data)
		}
		snapshot[path] = member
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}
