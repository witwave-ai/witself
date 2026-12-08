package localcell

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestDrillIsolation(t *testing.T) {
	testDrillPublish(t)
	testDrillHelpers(t)
	t.Run("writer_language", testDrillWriterLanguage)
	testDrillAutomaticConfig(t)
	testDrillStartupNames(t)
	testDrillMainClasses(t)
	testDrillMainConfig(t)
	testDrillPolicyOrder(t)
	testDrillOrdinaryConfig(t)
	testDrillArguments(t)
	testDrillFixedProfile(t)
	testDrillCopyRefusesVerified(t)
	testDrillStartupLocks(t)
	testDrillStartupContexts(t)
	testDrillStartupConfigs(t)
	testDrillStartupSources(t)
	testDrillStartupRecord(t)
	testDrillStartupClone(t)
	testDrillStartupFootprint(t)
	testDrillStartupPolicyFiles(t)
	testDrillStartupServiceMetadata(t)
	testDrillStartupListings(t)
	testDrillStartupPortBoundaries(t)
	testDrillStartupConfigSizes(t)
	testDrillStartupFinalRecord(t)
	testDrillStartupSizeless(t)
	testDrillStartupEntryType(t)
	testDrillStartupAdmissionGuards(t)
	testDrillPortsUncalled(t)
	testDrillReleaseNil(t)
	testDrillCloseCensus(t)
	testDrillSourcePorts(t)
	testDrillPortBudget(t)
	testDrillInvalidTuple(t)
	testDrillPortContexts(t)
	testDrillEndpointOwners(t)
	testDrillEndpointEvidence(t)
	testDrillReleaseOnce(t)
}

func testDrillWriterLanguage(t *testing.T) {
	for _, layout := range []int{0, 1} {
		cell := &Cell{cfg: Config{Root: testPrivateRoot(t)}}
		if runtime.GOOS != "windows" && testMkdir(cell.path("pg"), 0o700) != nil {
			t.Fatal("cannot make the writer fixture directory")
		}
		if cell.preparePostgresDirectory() != nil {
			t.Fatal("cannot prepare the writer fixture directory")
		}
		path := cell.path("pg", "postgresql.conf")
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("the writer fixture configuration must be absent before each write")
		}
		manifest := Manifest{Ports: Ports{Postgres: 55421}, PrincipalLayoutVersion: layout}
		if cell.configurePostgres(&manifest) != nil {
			t.Fatal("cannot write the fixture configuration")
		}
		main, err := readPostgresFile(path)
		if err != nil {
			t.Fatal("cannot read the fixture configuration")
		}
		if drillStartupPolicy([]string{"postgresql.conf"}, main, nil) != nil {
			t.Fatal("the normal writer and drill policy disagree")
		}
		hasWorkerLimit := slices.Contains(strings.Split(string(main), "\n"), "max_logical_replication_workers = 0")
		if layout == 0 && hasWorkerLimit {
			t.Fatal("the layout-zero configuration must omit the logical worker limit")
		}
		if layout == 1 && !hasWorkerLimit {
			t.Fatal("the layout-one configuration must include the whole logical worker limit line")
		}
	}
}

const drillNormalFixture = `listen_addresses = '127.0.0.1'
port = 55421
unix_socket_directories = ''
password_encryption = 'scram-sha-256'
logging_collector = off
log_destination = 'stderr'
max_logical_replication_workers = 0
`

func assertDrillRefusal(t testing.TB, err error, reason, failure string) {
	t.Helper()
	refusal, ok := err.(drillStartupError)
	if !ok || refusal.reason != reason || err.Error() != "drill startup refused" {
		t.Fatal(failure)
	}
}

func testDrillAutomaticConfig(t *testing.T) {
	t.Helper()
	for _, row := range []struct{ name, data, failure string }{
		{"auto_conf", "port = 55421\n", "the automatic assignment must be refused"},
		{"automatic_include", "include 'settings.conf'\n", "the automatic include must be refused"},
		{"auto_continuation", "# comment with continuation\\\n", "the automatic continuation must be refused"},
		{"auto_oversize", "#" + strings.Repeat("a", 64<<10), "the oversized automatic file must be refused"},
	} {
		t.Run(row.name, func(t *testing.T) {
			names := []string{"postgresql.conf", "postgresql.auto.conf"}
			main, automatic := []byte(drillNormalFixture), []byte(row.data)
			assertDrillRefusal(t, drillStartupPolicy(names, main, automatic), "auto_conf", row.failure)
		})
	}
	t.Run("auto_control_byte", func(t *testing.T) {
		names := []string{"postgresql.conf", "postgresql.auto.conf"}
		main := []byte(drillNormalFixture)
		for _, automatic := range []string{"#\x00\n", "#\r", "#\x7f\n", "# annoté\n", "\xef\xbb\xbf# comment\n"} {
			assertDrillRefusal(t, drillStartupPolicy(names, main, []byte(automatic)),
				"auto_conf", "the automatic control or non-ASCII byte must be refused")
		}
	})
	t.Run("auto_comment_tab", func(t *testing.T) {
		names := []string{"postgresql.auto.conf"}
		if drillStartupPolicy(names, nil, []byte("# comment\ttext\n")) != nil {
			t.Fatal("a tab in an automatic comment must be accepted")
		}
		assertDrillRefusal(t, drillStartupPolicy(names, nil, []byte("# comment\x0btext\n")),
			"auto_conf", "a vertical tab in an automatic comment must be refused")
	})
}

func testDrillStartupNames(t *testing.T) {
	t.Helper()
	for _, row := range []struct{ name, leaf, reason, failure string }{
		{"signal/standby", "standby.signal", "signal", "the standby signal must be refused"},
		{"signal/recovery", "recovery.signal", "signal", "the recovery signal must be refused"},
		{"signal/legacy", "recovery.conf", "signal", "the legacy recovery file must be refused"},
		{"signal/backup_label", "backup_label", "signal", "the backup label must be refused"},
		{"signal/tablespace_map", "tablespace_map", "signal", "the tablespace map must be refused"},
		{"postmaster_file", "postmaster.pid", "postmaster", "the postmaster identity file must be refused"},
		{"startup_alias/trailing", "postgresql.auto.conf. ", "startup_alias", "the trailing alias must be refused"},
		{"startup_alias/trailing_space", "backup_label ", "startup_alias", "the trailing-space alias must be refused"},
		{"startup_alias/non_ascii", "pK", "startup_alias", "the non-ASCII leaf must be refused"},
	} {
		t.Run(row.name, func(t *testing.T) {
			names := []string{"postgresql.conf", row.leaf}
			main := []byte(drillNormalFixture)
			assertDrillRefusal(t, drillStartupPolicy(names, main, nil), row.reason, row.failure)
		})
	}
	t.Run("startup_alias/trailing_dot", func(t *testing.T) {
		for _, leaf := range []string{"backup_label.", "postgresql.conf."} {
			assertDrillRefusal(t, drillStartupPolicy([]string{leaf}, nil, nil), "startup_alias",
				"the trailing-dot alias must be refused")
		}
	})
	t.Run("startup_alias/control", func(t *testing.T) {
		for ch := 0; ch <= 0x20; ch++ {
			control := string([]byte{byte(ch)})
			if ch == 0x20 {
				control = "\x7f"
			}
			for _, leaf := range []string{"name" + control + "tail", "backup_label" + control} {
				assertDrillRefusal(t, drillStartupPolicy([]string{leaf}, nil, nil), "startup_alias",
					"the control byte in a startup leaf must be refused")
			}
		}
	})
	t.Run("startup_alias/case", func(t *testing.T) {
		main := []byte(drillNormalFixture)
		for _, leaf := range []string{"Postgresql.conf", "Postgresql.auto.conf", "Pg_hba.conf", "Pg_ident.conf", "Pg_tblspc"} {
			names := []string{leaf}
			assertDrillRefusal(t, drillStartupPolicy(names, main, nil), "startup_alias", "the case alias must be refused")
		}
	})
}

func testDrillMainClasses(t *testing.T) {
	t.Helper()
	for _, class := range []struct {
		name, failure string
		keys          []string
	}{
		{"external_include", "the external include key must be refused",
			[]string{"include", "include_if_exists", "include_dir"}},
		{"archive", "the archive or recovery key must be refused",
			[]string{"archive_mode", "archive_command", "archive_library", "archive_timeout",
				"restore_command", "archive_cleanup_command", "recovery_end_command"}},
		{"preload", "the preload key must be refused",
			[]string{"shared_preload_libraries", "session_preload_libraries", "local_preload_libraries",
				"dynamic_library_path", "jit", "jit_provider"}},
	} {
		t.Run(class.name, func(t *testing.T) {
			for _, key := range class.keys {
				name := key
				if key == "jit_provider" {
					name = "jit_engine"
				}
				t.Run(name, func(t *testing.T) {
					names := []string{"postgresql.conf"}
					for _, assignment := range []string{
						key + " 'x'", key + "\t'x'", key + " = 'x'", key + "='x'", strings.ToUpper(key) + "\t'x'",
					} {
						main := []byte(drillNormalFixture + assignment + "\n")
						assertDrillRefusal(t, drillStartupPolicy(names, main, nil), class.name, class.failure)
					}
				})
			}
		})
	}
}

func testDrillMainConfig(t *testing.T) {
	t.Helper()
	for _, row := range []struct {
		name, failure string
		lines         []string
	}{
		{"unknown_guc", "the unlisted main setting or syntax must be refused", []string{
			"data_directory = 'elsewhere'", "hba_file = 'elsewhere'", "external_pid_file = 'elsewhere'",
			"primary_conninfo = 'external'", "primary_slot_name = 'external'", "ssl = on",
			"ssl_cert_file = 'elsewhere'", "krb_server_keyfile = 'elsewhere'", "bonjour = on",
			"search_path = 'elsewhere'", "PORT = 55421", "port = 55421 # suffix", "port = 55421 = 1",
		}},
		{"main_syntax", "a main line without an assignment must be refused", []string{"port 55421"}},
		{"main_endpoint", "the alternate main endpoint must be refused", []string{
			"listen_addresses = '*'", "listen_addresses = 'localhost'", "listen_addresses = 127.0.0.1",
			"listen_addresses = '127.0.0.1,0.0.0.0'", "listen_addresses = '127.0.0.10'",
			"listen_addresses = '127.0.0.1 '", "listen_addresses = localhost",
			"listen_addresses = '0.0.0.0,127.0.0.1'",
		}},
		{"main_socket", "the enabled main socket must be refused", []string{"unix_socket_directories = 'elsewhere'"}},
		{"main_port_overflow", "the out-of-range main port must be refused", []string{"port = 65536"}},
		{"main_port_zero", "the zero main port must be refused", []string{"port = 0"}},
		{"main_port_spelling", "noncanonical main ports must be refused", []string{
			"port = 055421", "port = +55421", "port = -55421", "port = 01024", "port = +1",
		}},
		{"main_logging", "the active main logging collector must be refused", []string{
			"logging_collector = on", "logging_collector = OFF", "logging_collector = 'off'",
		}},
		{"main_log_destination", "the alternate main log destination must be refused", []string{"log_destination = 'csvlog'"}},
		{"main_scram", "the alternate main encryption method must be refused", []string{"password_encryption = 'md5'"}},
		{"main_logical_workers", "the positive main logical worker limit must be refused", []string{"max_logical_replication_workers = 1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			names := []string{"postgresql.conf"}
			for _, line := range row.lines {
				main := []byte(drillNormalFixture + line + "\n")
				assertDrillRefusal(t, drillStartupPolicy(names, main, nil), "main_config", row.failure)
			}
		})
	}
	for _, row := range []struct{ name, line, failure string }{
		{"main_port_min", "port = 1", "the smallest main port must be accepted"},
		{"main_port_max", "port = 65535", "the largest main port must be accepted"},
		{"main_port_compact", "port=5432", "the compact main port must be accepted"},
		{"main_logging_off", "logging_collector = off", "the exact main logging collector off value must be accepted"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if drillStartupPolicy([]string{"postgresql.conf"}, []byte(row.line+"\n"), nil) != nil {
				t.Fatal(row.failure)
			}
		})
	}
	t.Run("main_comment_tab", func(t *testing.T) {
		names := []string{"postgresql.conf"}
		if drillStartupPolicy(names, []byte("# comment\ttext\n"), nil) != nil {
			t.Fatal("a tab in a main comment must be accepted")
		}
		assertDrillRefusal(t, drillStartupPolicy(names, []byte("# comment\x0btext\n"), nil),
			"main_config", "a vertical tab in a main comment must be refused")
	})
}

func testDrillPolicyOrder(t *testing.T) {
	t.Helper()
	main, automatic := []byte("archive_command = 'x'\n"), []byte("port = 55421\n")
	t.Run("policy_order/name_first", func(t *testing.T) {
		assertDrillRefusal(t, drillStartupPolicy([]string{"backup_label"}, main, automatic), "signal",
			"the startup name refusal must precede both configuration refusals")
	})
	t.Run("policy_order/automatic_before_main", func(t *testing.T) {
		names := []string{"postgresql.conf", "postgresql.auto.conf"}
		assertDrillRefusal(t, drillStartupPolicy(names, main, automatic), "auto_conf",
			"the automatic configuration refusal must precede the main refusal")
	})
}

func testDrillOrdinaryConfig(t *testing.T) {
	t.Helper()
	const inertPrefix = " \t\r\n\t# cluster_name = 'copied'\r\n#"
	otherPort := strings.Replace(drillNormalFixture, "port = 55421", "port = 41009", 1)
	for _, row := range []struct {
		name, main, automatic, failure string
		names                          []string
	}{
		{"normal_lf", drillNormalFixture, "", "the ordinary LF main configuration must be accepted",
			[]string{"postgresql.conf"}},
		{"normal_crlf", strings.ReplaceAll(otherPort, "\n", "\r\n"), "",
			"the ordinary CRLF main configuration must be accepted", []string{"postgresql.conf"}},
		{"auto_inert", drillNormalFixture, inertPrefix + strings.Repeat("a", (64<<10)-len(inertPrefix)),
			"the bounded inert automatic configuration must be accepted", []string{"postgresql.conf", "postgresql.auto.conf"}},
		{"normal_absent", "", "", "absent configurations must be accepted",
			[]string{"PG_VERSION", "pg_hba.conf", "pg_ident.conf", "pg_tblspc", "postmaster.opts"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			main, automatic := []byte(row.main), []byte(row.automatic)
			beforeMain, beforeAutomatic := bytes.Clone(main), bytes.Clone(automatic)
			beforeNames := slices.Clone(row.names)
			if drillStartupPolicy(row.names, main, automatic) != nil {
				t.Fatal(row.failure)
			}
			profile := testRenderDrillProfile(t)
			if string(profile.main) != drillExpectedMain || string(profile.hba) != drillExpectedHBA || len(profile.ident) != 0 {
				t.Fatal("the accepted inputs must yield the same fixed profile")
			}
			if !bytes.Equal(main, beforeMain) || !bytes.Equal(automatic, beforeAutomatic) || !slices.Equal(row.names, beforeNames) {
				t.Fatal("the approved configuration and listing must stay unchanged")
			}
		})
	}
}

func testDrillArguments(t *testing.T) {
	t.Helper()
	for _, row := range []struct {
		name, failure string
		start, end    int
	}{
		{"config", "the explicit main selector must name the drill profile", 4, 6},
		{"data", "the two data selectors must name the clone", 0, 4},
		{"hba", "the explicit host access selector must name the drill profile", 6, 8},
		{"ident", "the explicit identity map selector must name the drill profile", 8, 10},
		{"saved_opts", "the saved options must never extend drill arguments", 0, 10},
	} {
		t.Run("argv/"+row.name, func(t *testing.T) {
			drillDir := filepath.Join(t.TempDir(), "drill's space")
			pgDir := filepath.Join(drillDir, "clone", "pg")
			if row.name == "saved_opts" {
				if os.MkdirAll(pgDir, 0o700) != nil ||
					os.WriteFile(filepath.Join(pgDir, "postmaster.opts"), []byte("-c ssl=on\n"), 0o600) != nil {
					t.Fatal("cannot prepare the saved options fixture")
				}
			}
			want := []string{
				"-D", pgDir,
				"-c", "data_directory=" + pgDir,
				"-c", "config_file=" + filepath.Join(drillDir, "launch.conf"),
				"-c", "hba_file=" + filepath.Join(drillDir, "launch.hba"),
				"-c", "ident_file=" + filepath.Join(drillDir, "launch.ident"),
			}
			got := drillLaunchArgs(drillDir, pgDir)
			if len(got) != len(want) || !slices.Equal(got[row.start:row.end], want[row.start:row.end]) {
				t.Fatal(row.failure)
			}
			if !slices.Equal(got, want) {
				t.Fatal("the complete drill argument order and boundaries must match")
			}
		})
	}
}

const drillFixtureMarker = "drill-ABCDEFGHIJKLMNOPQRSTUVWXYZ"

const drillExpectedMain = `listen_addresses='127.0.0.1'
port=55421
unix_socket_directories=''
cluster_name='drill-ABCDEFGHIJKLMNOPQRSTUVWXYZ'
ssl=off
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
max_worker_processes=0
max_logical_replication_workers=0
max_wal_senders=0
autovacuum=off
`

const drillExpectedHBA = "host all all 127.0.0.1/32 reject\nhost replication all 127.0.0.1/32 reject\n"

func testRenderDrillProfile(t *testing.T) drillProfile {
	t.Helper()
	marker, ok := parseDrillMarker(drillFixtureMarker)
	if !ok {
		t.Fatal("cannot parse the valid profile marker fixture")
	}
	profile, ok := renderDrillProfile(55421, marker)
	if !ok {
		t.Fatal("cannot render the valid drill profile fixture")
	}
	return profile
}

func testDrillFixedProfile(t *testing.T) {
	t.Helper()
	for _, row := range []struct {
		name, failure string
		want          []string
	}{
		{"loopback", "the profile must use canonical IPv4 loopback", []string{"listen_addresses='127.0.0.1'"}},
		{"port", "the profile must use the selected port", []string{"port=55421"}},
		{"socket", "the profile must disable Unix sockets", []string{"unix_socket_directories=''"}},
		{"archive", "the profile must disable all archive and standby hooks", []string{
			"archive_mode=off", "archive_command=''", "archive_library=''", "restore_command=''",
			"archive_cleanup_command=''", "recovery_end_command=''", "primary_conninfo=''", "primary_slot_name=''",
			"synchronous_standby_names=''", "hot_standby=off",
		}},
		{"preload", "the profile must disable all preload mechanisms", []string{
			"shared_preload_libraries=''", "session_preload_libraries=''", "local_preload_libraries=''",
			"dynamic_library_path=''", "jit=off",
		}},
		{"workers", "the profile must disable all optional workers", []string{
			"max_worker_processes=0", "max_logical_replication_workers=0", "max_wal_senders=0", "autovacuum=off",
		}},
		{"tls", "the profile must disable TLS", []string{"ssl=off"}},
		{"log", "the profile must use stderr and omit alternate process files", []string{
			"external_pid_file=''", "logging_collector=off", "log_destination='stderr'",
		}},
		{"marker", "the profile must use only the validated marker", []string{"cluster_name='drill-ABCDEFGHIJKLMNOPQRSTUVWXYZ'"}},
	} {
		t.Run("fixed/"+row.name, func(t *testing.T) {
			profile := testRenderDrillProfile(t)
			keys := make([]string, 0, len(row.want))
			for _, line := range row.want {
				key, _, _ := strings.Cut(line, "=")
				keys = append(keys, key)
			}
			if !slices.Equal(drillSettingLines(string(profile.main), keys), row.want) {
				t.Fatal(row.failure)
			}
		})
	}
	t.Run("fixed/hba", func(t *testing.T) {
		profile := testRenderDrillProfile(t)
		if string(profile.hba) != drillExpectedHBA || len(profile.ident) != 0 {
			t.Fatal("the host access rules must reject both classes with an empty identity map")
		}
	})
	t.Run("fixed/pending_leaf", func(t *testing.T) {
		if drillLaunchPending != ".pending-launch.conf" {
			t.Fatal("the pending profile must use its fixed leaf")
		}
	})
	t.Run("fixed/zero_port", func(t *testing.T) {
		marker, ok := parseDrillMarker(drillFixtureMarker)
		if !ok {
			t.Fatal("cannot parse the valid profile marker fixture")
		}
		if _, ok := renderDrillProfile(0, marker); ok {
			t.Fatal("the zero launch port must be refused")
		}
	})
	t.Run("fixed/zero_marker", func(t *testing.T) {
		if _, ok := renderDrillProfile(65535, ""); ok {
			t.Fatal("the empty launch marker must be refused")
		}
	})
	t.Run("fixed/converted_marker", func(t *testing.T) {
		for _, marker := range []string{
			drillFixtureMarker + "'\nssl=on",
			drillFixtureMarker + "A",
			strings.ToLower(drillFixtureMarker),
			"drill-",
		} {
			if _, ok := renderDrillProfile(55421, drillMarker(marker)); ok {
				t.Fatal("an invalid converted launch marker must be refused")
			}
		}
		if _, ok := renderDrillProfile(55421, drillMarker(drillFixtureMarker)); !ok {
			t.Fatal("a valid converted launch marker must be accepted")
		}
	})
	t.Run("fixed/upper_port", func(t *testing.T) {
		marker, ok := parseDrillMarker("drill-ABCDEFGHIJKLMNOPQRST234567")
		if !ok {
			t.Fatal("cannot parse the alternate valid marker fixture")
		}
		profile, ok := renderDrillProfile(65535, marker)
		if !ok || !slices.Equal(drillSettingLines(string(profile.main), []string{"port"}), []string{"port=65535"}) {
			t.Fatal("the largest launch port must be rendered unchanged")
		}
	})
	t.Run("fixed/marker_prefix", func(t *testing.T) {
		for _, text := range []string{"other-ABCDEFGHIJKLMNOPQRSTUVWXYZ", "ABCDEFGHIJKLMNOPQRSTUVWXYZ", "drill_ABCDEFGHIJKLMNOPQRSTUVWXYZ"} {
			if _, ok := parseDrillMarker(text); ok {
				t.Fatal("the alternate launch marker prefix must be refused")
			}
		}
	})
	t.Run("fixed/marker_length", func(t *testing.T) {
		for _, length := range []int{0, 25, 26, 27} {
			if _, ok := parseDrillMarker("drill-" + strings.Repeat("A", length)); ok != (length == 26) {
				t.Fatal("only a 26-character launch marker suffix must be accepted")
			}
		}
	})
	t.Run("fixed/marker_alphabet", func(t *testing.T) {
		const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
		const failure = "a non-base32 launch marker byte must be refused"
		padding := strings.Repeat("A", 25)
		for value := range 256 {
			if strings.IndexByte(alphabet, byte(value)) >= 0 {
				continue
			}
			disallowed := string([]byte{byte(value)})
			for _, suffix := range []string{disallowed + padding, padding + disallowed} {
				if _, ok := parseDrillMarker("drill-" + suffix); ok {
					t.Fatal(failure)
				}
			}
		}
		if _, ok := parseDrillMarker("drill-" + strings.Repeat("A", 24) + "é"); ok {
			t.Fatal(failure)
		}
	})
	t.Run("fixed/second_marker", func(t *testing.T) {
		marker, ok := parseDrillMarker("drill-ABCDEFGHIJKLMNOPQRST234567")
		if !ok {
			t.Fatal("cannot parse the alternate valid marker fixture")
		}
		profile, ok := renderDrillProfile(55421, marker)
		main := string(profile.main)
		if !ok || strings.Contains(main, drillFixtureMarker) ||
			!slices.Equal(drillSettingLines(main, []string{"cluster_name"}), []string{"cluster_name='drill-ABCDEFGHIJKLMNOPQRST234567'"}) {
			t.Fatal("the second launch marker must appear exactly once without the fixture marker")
		}
	})
	t.Run("fixed/low_port", func(t *testing.T) {
		marker, ok := parseDrillMarker(drillFixtureMarker)
		if !ok {
			t.Fatal("cannot parse the valid profile marker fixture")
		}
		for _, row := range []struct {
			port uint16
			want string
		}{
			{1, "port=1"}, {9, "port=9"}, {80, "port=80"}, {1024, "port=1024"}, {9999, "port=9999"},
		} {
			profile, ok := renderDrillProfile(row.port, marker)
			if !ok || !slices.Equal(drillSettingLines(string(profile.main), []string{"port"}), []string{row.want}) {
				t.Fatal("the low launch port must appear once as plain decimal")
			}
		}
	})
}

func drillSettingLines(main string, keys []string) []string {
	var selected []string
	for _, line := range strings.Split(main, "\n") {
		name := strings.TrimLeft(line, " \t\f\v\r")
		end := strings.IndexFunc(name, func(ch rune) bool {
			return ch != '_' && ch != '.' && (ch < '0' || ch > '9') && (ch < 'a' || ch > 'z') && (ch < 'A' || ch > 'Z')
		})
		if end >= 0 {
			name = name[:end]
		}
		if slices.Contains(keys, strings.ToLower(name)) {
			selected = append(selected, line)
		}
	}
	return selected
}
