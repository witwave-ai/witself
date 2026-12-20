package pgstage

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const smokeSQL = `DO $proof$
BEGIN
 IF to_tsvector('english', 'running') <> '''run'':1'::tsvector
 OR convert(decode('a4a2', 'hex'), 'EUC_JP', 'UTF8') <> decode('e38182', 'hex')
 OR (timestamptz '2026-07-01 12:00:00+00' AT TIME ZONE 'America/New_York') <> timestamp '2026-07-01 08:00:00'
 THEN RAISE EXCEPTION 'runtime data mismatch';
 END IF;
END
$proof$ LANGUAGE plpgsql;`

// Smoke exercises a temporary cluster using the second relocated installation.
func Smoke(out string) (result error) {
	n, err := loadNativeInputs(filepath.Join(out, "artifacts"), phaseB)
	if err != nil {
		return err
	}
	tree := relocatedTree(filepath.Join(out, "prefix b"))
	bin := filepath.Join(tree, "postgresql/bin")
	if n.selection.Relocation.SelectedBin != bin {
		return errors.New("unexpected relocated bin")
	}
	if err := recheckMappedTree(tree, n.inventory); err != nil {
		return err
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()
	area := filepath.Join(out, "data")
	if err := os.Mkdir(area, 0700); err != nil {
		return err
	}
	defer func() { result = errors.Join(result, os.RemoveAll(area)) }()
	data := filepath.Join(area, "pg")
	pw := filepath.Join(area, "postgres.password")
	password := rand.Text()
	if err := writeNew(pw, []byte(password+"\n"), 0600); err != nil {
		return err
	}
	run := func(ctx context.Context, tool string, args ...string) error {
		cmd := exec.CommandContext(ctx, filepath.Join(bin, tool), args...)
		cmd.Stderr = os.Stderr
		if tool == "initdb" {
			// A killed initdb leaves its server process writing in the area that
			// is then removed. On TERM it ends that process first.
			cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
			cmd.WaitDelay = 10 * time.Second
		}
		if tool == "createdb" || tool == "psql" {
			cmd.Env = append(cmd.Environ(), "PGPASSWORD="+password, "PGCONNECT_TIMEOUT=3")
		}
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s failed: %w", tool, err)
		}
		return nil
	}
	if err := run(ctx, "initdb", "-D", data, "-U", "localcell", "--auth=scram-sha-256", "--pwfile="+pw, "--encoding=UTF8", "--locale=C"); err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	if err := listener.Close(); err != nil {
		return err
	}
	config := "listen_addresses = '127.0.0.1'\nport = " + port + "\nunix_socket_directories = ''\npassword_encryption = 'scram-sha-256'\nlogging_collector = off\nlog_destination = 'stderr'\n"
	if err := os.WriteFile(filepath.Join(data, "postgresql.conf"), []byte(config), 0600); err != nil {
		return err
	}
	// Let pg_ctl finish each transition even if the proof is cancelled.
	control := context.Background()
	stop := func() error { return run(control, "pg_ctl", "stop", "-D", data, "-m", "fast", "-w") }
	stopped := false
	defer func() {
		if !stopped {
			if _, err := os.Stat(filepath.Join(data, "postmaster.pid")); err == nil {
				result = errors.Join(result, stop())
			}
		}
	}()
	if err := run(control, "pg_ctl", "start", "-D", data, "-l", filepath.Join(out, "logs/postgres.log"), "-w"); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := run(ctx, "createdb", "--no-password", "-h", "127.0.0.1", "-p", port, "-U", "localcell", "--maintenance-db=template1", "--template=template0", "witself"); err != nil {
		return err
	}
	if err := run(ctx, "psql", "-X", "--no-password", "-h", "127.0.0.1", "-p", port, "-U", "localcell", "-d", "witself", "-v", "ON_ERROR_STOP=1", "-c", smokeSQL); err != nil {
		return err
	}
	if err := stop(); err != nil {
		return err
	}
	stopped = true
	cmd := exec.CommandContext(ctx, filepath.Join(bin, "pg_controldata"), data)
	cmd.Stderr = os.Stderr
	status, err := cmd.Output()
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(status)) {
		if value, ok := strings.CutPrefix(line, "Database cluster state:"); ok && strings.TrimSpace(value) == "shut down" {
			return errors.Join(recheckMappedTree(tree, n.inventory), ctx.Err())
		}
	}
	return errors.New("cluster did not shut down cleanly")
}
