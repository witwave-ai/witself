//go:build linux

package localcell

import (
	"errors"
	"os"
	"syscall"
	"testing"
)

func TestUpdateColdPGSourceShape(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*testing.T, *Cell)
		want   error
	}{
		{"stale_pid_file", func(t *testing.T, c *Cell) {
			updateColdNativeWrite(t, c.path("pg", "postmaster.pid"), []byte("2147483647\n"))
		}, errUpdatePGPID},
		{"private_directory", func(t *testing.T, c *Cell) {
			updateHoldCheck(t, os.Chmod(c.path("pg"), 0o750))
		}, errUpdatePGLayout},
		{"tablespace_entry", func(t *testing.T, c *Cell) {
			updateHoldCheck(t, os.Mkdir(c.path("pg", "pg_tblspc", "16384"), 0o700))
		}, errUpdatePGLayout},
		{"linked_entry", func(t *testing.T, c *Cell) {
			updateHoldCheck(t, os.Symlink("PG_VERSION", c.path("pg", "linked")))
		}, errUpdatePGLayout},
		{"hardlink", func(t *testing.T, c *Cell) {
			updateHoldCheck(t, os.Link(c.path("pg", "PG_VERSION"), c.path("pg", "linked")))
		}, errUpdatePGLayout},
		{"unsupported_object", func(t *testing.T, c *Cell) {
			updateHoldCheck(t, syscall.Mkfifo(c.path("pg", "pipe"), 0o600))
		}, errUpdatePGLayout},
		{"pending_name", func(t *testing.T, c *Cell) {
			updateColdNativeWrite(t, c.path("pg", ".pending-foreign"), nil)
		}, errUpdatePGLayout},
		{"prepared_file", func(t *testing.T, c *Cell) {
			updateColdNativeWrite(t, c.path("pg", "pg_twophase", "00000006"), []byte("prepared transaction"))
		}, errUpdatePGPrepared},
		{"external_config", func(t *testing.T, c *Cell) {
			updateColdNativeWrite(t, c.path("pg", "postgresql.auto.conf"), []byte("include '/dev/null'\n"))
		}, errUpdatePGConfig},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := updateColdNativeFixture(t)
			row.change(t, cell)
			assertUpdateColdNativeRefusal(t, cell, row.want)
		})
	}
}

func TestUpdateColdPreparedAssignment(t *testing.T) {
	cell := updateColdNativeFixture(t)
	updateHoldCheck(t, os.Remove(cell.path("pg", "postgresql.auto.conf")))
	if _, err := cell.readUpdateColdPG(t.Context()); err != nil {
		t.Fatalf("absent auto configuration refused: %v", err)
	}
	updateColdNativeWrite(t, cell.path("pg", "postgresql.auto.conf"), []byte("max_prepared_transactions = '9'\n"))
	_, err := cell.readUpdateColdPG(t.Context())
	if !errors.Is(err, errUpdatePGSetting) {
		t.Fatalf("quoted auto configuration missed the effective-setting refusal: %v", err)
	}
}
