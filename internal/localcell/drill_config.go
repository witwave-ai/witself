package localcell

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	drillConfigMax     = 64 << 10
	drillLaunchConfig  = "launch.conf"
	drillLaunchPending = ".pending-launch.conf"
	drillLaunchHBA     = "launch.hba"
	drillLaunchIdent   = "launch.ident"
)

const drillLoopback = "127.0.0.1"

type drillStartupError struct{ reason string }

func (drillStartupError) Error() string { return "drill startup refused" }

// drillStartupPolicy takes exact, verified PGDATA leaves and configuration
// bytes. The caller must establish object types and distinguish absence from
// a failed read before supplying bytes.
func drillStartupPolicy(names []string, main, automatic []byte) error {
	for _, name := range names {
		if reason := drillStartupLeaf(name); reason != "" {
			return drillStartupError{reason: reason}
		}
	}
	if reason := drillOldConfig(automatic, true); reason != "" {
		return drillStartupError{reason: reason}
	}
	if reason := drillOldConfig(main, false); reason != "" {
		return drillStartupError{reason: reason}
	}
	return nil
}

func drillStartupLeaf(name string) string {
	if name != strings.TrimRight(name, " .") {
		return "startup_alias"
	}
	for _, ch := range name {
		if ch < ' ' || ch > '~' {
			return "startup_alias"
		}
	}
	folded := strings.ToLower(name)
	switch folded {
	case "standby.signal", "recovery.signal", "recovery.conf", "backup_label", "tablespace_map":
		return "signal"
	case "postmaster.pid":
		return "postmaster"
	case "postgresql.conf", "postgresql.auto.conf", "pg_hba.conf", "pg_ident.conf", "pg_tblspc":
		if folded != name {
			return "startup_alias"
		}
	}
	return ""
}

func drillOldConfig(data []byte, automatic bool) string {
	reason := "main_config"
	if automatic {
		reason = "auto_conf"
	}
	if len(data) > drillConfigMax {
		return reason
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		for _, ch := range line {
			if ch != '\t' && (ch < ' ' || ch > '~' || ch == '\\') {
				return reason
			}
		}
		line = strings.Trim(line, " \t")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if automatic {
			return reason
		}
		if reason := drillOldMainLine(line); reason != "" {
			return reason
		}
	}
	return ""
}

func drillOldMainLine(line string) string {
	key := line
	if end := strings.IndexAny(line, "= \t"); end >= 0 {
		key = line[:end]
	}
	switch strings.ToLower(key) {
	case "include", "include_if_exists", "include_dir":
		return "external_include"
	case "archive_mode", "archive_command", "archive_library", "archive_timeout", "restore_command",
		"archive_cleanup_command", "recovery_end_command":
		return "archive"
	case "shared_preload_libraries", "session_preload_libraries", "local_preload_libraries",
		"dynamic_library_path", "jit", "jit_provider":
		return "preload"
	}

	key, value, ok := strings.Cut(line, "=")
	if !ok {
		return "main_config"
	}
	value = strings.Trim(value, " \t")
	switch strings.Trim(key, " \t") {
	case "listen_addresses":
		if value == "'"+drillLoopback+"'" {
			return ""
		}
	case "port":
		port, err := strconv.ParseUint(value, 10, 16)
		if err == nil && port != 0 && strconv.FormatUint(port, 10) == value {
			return ""
		}
	case "unix_socket_directories":
		if value == "''" {
			return ""
		}
	case "password_encryption":
		if value == "'scram-sha-256'" {
			return ""
		}
	case "logging_collector":
		if value == "off" {
			return ""
		}
	case "log_destination":
		if value == "'stderr'" {
			return ""
		}
	case "max_logical_replication_workers":
		if value == "0" {
			return ""
		}
	}
	return "main_config"
}

type drillMarker string

// parseDrillMarker accepts the drill prefix and a 26-character unpadded
// base32 suffix. A later stage supplies the fresh marker.
func parseDrillMarker(text string) (drillMarker, bool) {
	suffix, ok := strings.CutPrefix(text, "drill-")
	if !ok || len(suffix) != 26 {
		return "", false
	}
	for _, ch := range suffix {
		if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567", ch) {
			return "", false
		}
	}
	return drillMarker(text), true
}

type drillProfile struct {
	main, hba, ident []byte
}

const drillPrivateSettings = `ssl=off
external_pid_file=''
logging_collector=off
log_destination='stderr'
archive_mode=off
archive_command=''
archive_library=''
restore_command=''
archive_cleanup_command=''
recovery_end_command=''
primary_conninfo=''
primary_slot_name=''
synchronous_standby_names=''
hot_standby=off
shared_preload_libraries=''
session_preload_libraries=''
local_preload_libraries=''
dynamic_library_path=''
jit=off
`

// renderDrillProfile takes the guard-selected port and a parsed marker.
func renderDrillProfile(port uint16, marker drillMarker) (drillProfile, bool) {
	parsed, ok := parseDrillMarker(string(marker))
	if port == 0 || !ok || parsed != marker {
		return drillProfile{}, false
	}
	main := fmt.Sprintf(`listen_addresses='%s'
port=%d
unix_socket_directories=''
cluster_name='%s'
%smax_worker_processes=0
max_logical_replication_workers=0
max_wal_senders=0
autovacuum=off
`, drillLoopback, port, marker, drillPrivateSettings)
	hba := fmt.Sprintf("host all all %s/32 reject\nhost replication all %s/32 reject\n", drillLoopback, drillLoopback)
	return drillProfile{main: []byte(main), hba: []byte(hba), ident: []byte{}}, true
}

// drillLaunchArgs uses the absolute roots supplied by the later launch boundary.
func drillLaunchArgs(profileDir, pgDir string) []string {
	return []string{
		"-D", pgDir,
		"-c", "data_directory=" + pgDir,
		"-c", "config_file=" + filepath.Join(profileDir, drillLaunchConfig),
		"-c", "hba_file=" + filepath.Join(profileDir, drillLaunchHBA),
		"-c", "ident_file=" + filepath.Join(profileDir, drillLaunchIdent),
	}
}
