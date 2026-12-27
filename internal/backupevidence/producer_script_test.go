//go:build !windows

// The backup producer is a Bash tool for macOS and Linux operators.
package backupevidence

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	producerCell       = "civo-sandbox-use1-serving"
	producerRelease    = "1.2.3"
	producerImage      = "pgvector/pgvector:pg18"
	producerContext    = "civo-hermetic-test"
	producerMount      = "/var/lib/postgresql"
	producerLabel      = "com.witwave.witself.backup-id="
	containerPrefix    = "witself-pgverify-"
	volumePrefix       = "witself-pgverify-data-"
	stubContainerID    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	stubOtherID        = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	stubDockerContext  = "hermetic-docker+1"
	stubRemoteHost     = "ssh://example.invalid"
	stubLocalHost      = "unix:///fixture.sock"
	stubEndpointFormat = "{{.Endpoints.docker.Host}}"
	stubIDLabelFormat  = `{{.Id}} {{index .Config.Labels "com.witwave.witself.backup-id"}}`
	stubMountsFormat   = "{{json .Mounts}}"
	stubVolLabelFormat = `{{index .Labels "com.witwave.witself.backup-id"}}`
)

func TestProducerScript(t *testing.T) {
	script, err := filepath.Abs("../../scripts/civo-pre-migration-backup.sh")
	if err != nil {
		t.Fatal(err)
	}
	scriptBytes, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(scriptBytes))
	bash, perl, dirs := producerTools(t)

	const MiB = 1024 * 1024
	small := strconv.Itoa(256 * MiB)
	// 3456 MiB + 1 byte for source and growth, 2048 MiB WAL and 52 MiB
	// overhead. The extra byte requires rounding up to 5557 MiB.
	large := strconv.FormatInt(3072*int64(MiB)+1, 10)
	fit := strconv.FormatInt(7000*int64(MiB), 10)
	short := strconv.FormatInt(6000*int64(MiB), 10)
	free := "8192000"
	newRun := func(t *testing.T, mode, scenario, size, memory, available string) producerRun {
		t.Helper()
		return runProducer(t, bash, perl, dirs, script, mode, scenario, size, memory, available)
	}

	t.Run("01_default_tmpfs", func(t *testing.T) {
		// The uncapped estimate is 916 MiB, making 1428 MiB an exact fit.
		run := newRun(t, "", "", small, strconv.Itoa(1428*MiB), free)
		run.requireVerified(t, "container tmpfs", digest)
		run.requireMount(t, "--tmpfs", producerMount+":rw,nosuid,nodev,noexec,size=4g")
		if run.volumeCreated() {
			t.Fatal("default tmpfs restore created a named volume")
		}
		run.requireRemoved(t)
	})
	t.Run("02_larger_tmpfs", func(t *testing.T) {
		run := newRun(t, "tmpfs", "", large, fit, free)
		run.requireVerified(t, "container tmpfs", digest)
		run.requireMount(t, "--tmpfs", producerMount+":rw,nosuid,nodev,noexec,size=5557m")
		run.requireRemoved(t)
	})
	t.Run("03_tmpfs_too_small", func(t *testing.T) {
		run := newRun(t, "tmpfs", "", large, short, free)
		run.requireEarlyRefusal(t, "restore needs 5557 MiB plus a 512 MiB server allowance; Docker MemTotal is 6000 MiB. Use --restore-storage volume.")
	})

	invalidNumbers := []struct{ name, value string }{
		{"empty", ""}, {"zero", "0"}, {"non_numeric", "invalid"}, {"16_digits", "1000000000000000"},
	}
	t.Run("04_invalid_memory", func(t *testing.T) {
		for _, input := range invalidNumbers {
			t.Run(input.name, func(t *testing.T) {
				run := newRun(t, "tmpfs", "", small, input.value, free)
				run.requireEarlyRefusal(t, "Docker MemTotal is invalid")
			})
		}
	})
	t.Run("05_invalid_source_size", func(t *testing.T) {
		for _, input := range invalidNumbers {
			t.Run(input.name, func(t *testing.T) {
				run := newRun(t, "tmpfs", "", input.value, fit, free)
				run.requireEarlyRefusal(t, "source pg_database_size is invalid")
			})
		}
	})
	t.Run("06_volume", func(t *testing.T) {
		run := newRun(t, "volume", "", large, short, free)
		id := run.requireVerified(t, "container volume", digest)
		if !strings.HasPrefix(run.output, "Docker context: "+stubDockerContext+"\nDocker daemon: daemon-a\n") {
			t.Fatalf("producer did not announce its Docker context and daemon:\n%s", run.output)
		}
		container, volume := producerNames(id)
		if !strings.Contains(run.output, "Restoring into Docker volume "+volume+" (plaintext until removed)...") {
			t.Fatalf("producer did not announce restore volume %s", volume)
		}
		if !slices.ContainsFunc(run.docker, func(call []string) bool {
			return slices.Equal(call, []string{"volume", "create", "--label", producerLabel + id, volume})
		}) {
			t.Fatalf("missing named volume creation with the backup label: %s", volume)
		}
		run.requireMount(t, "--mount", "type=volume,source="+volume+",target="+producerMount)
		if !slices.ContainsFunc(run.docker, func(call []string) bool {
			return len(call) > 4 && call[0] == "run" && call[1] == "--detach" && slices.Contains(call, container)
		}) {
			t.Fatalf("named volume suffix does not match restore container %s", container)
		}
		for _, call := range run.docker {
			if slices.Contains(call, "--tmpfs") {
				t.Fatalf("volume mode used --tmpfs: %q", call)
			}
		}
		run.requireRemoved(t)
	})
	t.Run("07_volume_preflight", func(t *testing.T) {
		t.Run("too_small", func(t *testing.T) {
			run := newRun(t, "volume", "", large, fit, "5242880")
			run.requireEarlyRefusal(t, "restore needs 5557 MiB; Docker volume has 5120 MiB available")
			run.requireRemoved(t)
		})
		for _, scenario := range []string{"one_df_line", "three_df_lines", "invalid_df_number"} {
			t.Run(scenario, func(t *testing.T) {
				run := newRun(t, "volume", scenario, large, fit, free)
				run.requireEarlyRefusal(t, "could not read Docker volume free space")
				run.requireRemoved(t)
			})
		}
	})
	t.Run("08_volume_collision", func(t *testing.T) {
		run := newRun(t, "volume", "volume_collision", large, fit, free)
		_, volume := producerNames(run.requireStatus(t, "pending"))
		run.requireFailure(t, "could not prove restore volume "+volume+" is absent before creation")
		if strings.Contains(run.output, "may hold a plaintext restore") {
			t.Fatal("pre-existing volume refusal reported a leftover restore")
		}
		if run.volumeCreated() {
			t.Fatal("attempted creation over the pre-existing volume")
		}
		if label := run.volumeLabel(t, volume); label != "pre-existing-backup" {
			t.Fatalf("pre-existing volume label changed to %q", label)
		}
		run.requireNoVolumeRemoval(t)
	})
	t.Run("09_restore_failure", func(t *testing.T) {
		run := newRun(t, "volume", "restore_failure", large, fit, free)
		run.requireFailure(t, "restore verification failed; encrypted artifact remains marked pending")
		run.requireStatus(t, "pending")
		run.requireRemoved(t)
	})
	for _, scenario := range []string{"10_detach_failure", "10b_partial_detach"} {
		t.Run(scenario, func(t *testing.T) {
			run := newRun(t, "volume", scenario, large, fit, free)
			run.requireFailure(t, "could not start the disposable restore container")
			id := run.requireStatus(t, "pending")
			run.requireRemoved(t)
			if scenario == "10b_partial_detach" {
				container, _ := producerNames(id)
				if !slices.ContainsFunc(run.docker, func(call []string) bool {
					return slices.Equal(call, []string{"container", "inspect", "--format", stubIDLabelFormat, container})
				}) {
					t.Fatal("partial detach cleanup did not inspect ID and label together by name")
				}
				if !slices.ContainsFunc(run.docker, func(call []string) bool {
					return slices.Equal(call, []string{"stop", "--time", "10", stubContainerID})
				}) || !slices.ContainsFunc(run.docker, func(call []string) bool {
					return slices.Equal(call, []string{"rm", "--volumes", stubContainerID})
				}) {
					t.Fatal("partial detach cleanup did not stop and remove the inspected container ID")
				}
			}
		})
	}
	t.Run("11_volume_label_changed", func(t *testing.T) {
		run := newRun(t, "volume", "volume_label_changed", large, fit, free)
		_, volume := producerNames(run.requireStatus(t, "pending"))
		run.requireFailure(t, "refusing to remove unverified volume "+volume)
		run.requireNoVolumeRemoval(t)
		if label := run.volumeLabel(t, volume); label != "another-backup" {
			t.Fatalf("relabeled volume was not preserved: label=%q", label)
		}
	})
	t.Run("12_volume_rm_fails", func(t *testing.T) {
		run := newRun(t, "volume", "volume_rm_fails", large, fit, free)
		id := run.requireStatus(t, "pending")
		_, volume := producerNames(id)
		run.requireFailure(t, volume+" may hold a plaintext restore")
		run.requireFailure(t, "docker volume rm "+volume)
		if !slices.ContainsFunc(run.docker, func(call []string) bool {
			return slices.Equal(call, []string{"volume", "rm", volume})
		}) {
			t.Fatalf("docker volume rm was never attempted for %s", volume)
		}
		if label := run.volumeLabel(t, volume); label != id {
			t.Fatalf("volume left after failed removal has label %q, want %q", label, id)
		}
	})
	t.Run("13_listings_fail", func(t *testing.T) {
		run := newRun(t, "volume", "listings_fail", large, fit, free)
		// Check refusal before pending, so a fail-open proof mutation has a
		// diagnostic that identifies the missing cleanup refusal.
		run.requireFailure(t, "could not prove restore container "+containerPrefix)
		run.requireFailure(t, "could not prove restore volume "+volumePrefix)
		_, volume := producerNames(run.requireStatus(t, "pending"))
		run.requireFailure(t, volume+" may hold a plaintext restore")
	})
	for _, signal := range []struct {
		name string
		exit int
	}{
		{"TERM", 143},
		// The Perl launcher resets inherited dispositions before Bash installs its traps.
		{"INT", 130},
		{"HUP", 129},
		{"QUIT", 131},
	} {
		t.Run("14_signal_"+signal.name, func(t *testing.T) {
			run := newRun(t, "volume", signal.name, large, fit, free)
			if run.exit != signal.exit {
				t.Fatalf("%s exit = %d, want %d:\n%s", signal.name, run.exit, signal.exit, run.output)
			}
			run.requireStatus(t, "pending")
			run.requireRemoved(t)
		})
	}
	t.Run("15_bad_storage_flag", func(t *testing.T) {
		run := newRun(t, "disk", "", small, fit, free)
		run.requireFailure(t, "--restore-storage must be tmpfs or volume")
		if len(run.docker) != 0 || len(run.kube) != 0 {
			t.Fatalf("invalid storage flag reached Docker or kubectl: docker=%q kubectl=%q", run.docker, run.kube)
		}
	})
	t.Run("16_typed_inspect_failure", func(t *testing.T) {
		t.Run("volume", func(t *testing.T) {
			run := newRun(t, "volume", "volume_inspect_fails", large, fit, free)
			id := run.requireStatus(t, "pending")
			_, volume := producerNames(id)
			run.requireFailure(t, "could not prove restore volume "+volume+" is absent")
			run.requireFailure(t, "Docker volume "+volume+" may hold a plaintext restore")
			run.requireFailure(t, "docker volume rm "+volume)
			run.requireNoVolumeRemoval(t)
			if label := run.volumeLabel(t, volume); label != id {
				t.Fatalf("uninspectable restore volume label = %q, want %q", label, id)
			}
			if len(run.entries(t, "containers")) != 0 {
				t.Fatal("volume inspect failure left the restore container")
			}
		})
		t.Run("container", func(t *testing.T) {
			run := newRun(t, "tmpfs", "container_inspect_fails", large, fit, free)
			id := run.requireStatus(t, "pending")
			container, _ := producerNames(id)
			run.requireFailure(t, "could not prove restore container "+container+" is absent")
			run.requireFailure(t, containerCleanupWarning(container))
			if _, err := os.Stat(filepath.Join(run.root, "containers", container)); err != nil {
				t.Fatalf("uninspectable restore container was not preserved: %v", err)
			}
		})
	})
	t.Run("17_second_term", func(t *testing.T) {
		for _, signal := range []string{"TERM", "INT", "HUP"} {
			t.Run(signal, func(t *testing.T) {
				scenario := "second_" + strings.ToLower(signal)
				run := newRun(t, "volume", scenario, large, fit, free)
				if run.exit != 143 {
					t.Fatalf("TERM followed by %s exited %d, want 143:\n%s", signal, run.exit, run.output)
				}
				run.requireStatus(t, "pending")
				sent, err := os.ReadFile(filepath.Join(run.root, "second-signal-sent"))
				if err != nil || string(sent) != scenario {
					t.Fatalf("docker stop did not send %s as the second signal: marker=%q err=%v", signal, sent, err)
				}
				run.requireRemoved(t)
			})
		}
	})
	t.Run("18_volume_creation", func(t *testing.T) {
		t.Run("unexpected_label", func(t *testing.T) {
			run := newRun(t, "volume", "create_wrong_label", large, fit, free)
			_, volume := producerNames(run.requireStatus(t, "pending"))
			run.requireFailure(t, "restore volume "+volume+" has an unexpected backup-id label")
			run.requireNoVolumeRemoval(t)
			if label := run.volumeLabel(t, volume); label != "another-backup" {
				t.Fatalf("volume created with a foreign label was not preserved: label=%q", label)
			}
		})
		t.Run("partial_creation", func(t *testing.T) {
			run := newRun(t, "volume", "create_then_fail", large, fit, free)
			_, volume := producerNames(run.requireStatus(t, "pending"))
			run.requireFailure(t, "could not create restore volume "+volume)
			if !slices.ContainsFunc(run.docker, func(call []string) bool {
				return slices.Equal(call, []string{"volume", "rm", volume})
			}) {
				t.Fatalf("partial creation did not trigger removal of volume %s", volume)
			}
			run.requireRemoved(t)
		})
	})
	t.Run("19_container_label_changed", func(t *testing.T) {
		run := newRun(t, "volume", "container_label_changed", large, fit, free)
		container, volume := producerNames(run.requireStatus(t, "pending"))
		run.requireFailure(t, "refusing to remove unverified container "+container)
		warning := containerCleanupWarning(container)
		run.requireFailure(t, warning)
		volumeWarning := "Docker volume " + volume + " may hold a plaintext restore"
		run.requireFailure(t, volumeWarning)
		if strings.Index(run.output, warning) >= strings.Index(run.output, volumeWarning) {
			t.Fatal("container cleanup instructions must precede the volume warning")
		}
		if contents, err := os.ReadFile(filepath.Join(run.root, "containers", container)); err != nil ||
			string(contents) != "another-backup\n"+volume+"\n"+stubContainerID {
			t.Fatalf("relabeled container was not preserved: state=%q err=%v", contents, err)
		}
	})
	t.Run("20_data_directory_outside_mount", func(t *testing.T) {
		for _, scenario := range []string{"unrelated_path", "sibling_path"} {
			t.Run(scenario, func(t *testing.T) {
				run := newRun(t, "volume", scenario, large, fit, free)
				run.requireFailure(t, "restore PostgreSQL data_directory is outside "+producerMount)
				run.requireStatus(t, "pending")
				run.requireRemoved(t)
			})
		}
	})
	// With WAL capped, these source sizes need exactly 4 GiB and 4 GiB + 1 byte.
	const exactSource, aboveSource = "1860406841", "1860406842"
	t.Run("21_tmpfs_threshold", func(t *testing.T) {
		t.Run("exact", func(t *testing.T) {
			run := newRun(t, "tmpfs", "", exactSource, fit, free)
			run.requireMount(t, "--tmpfs", producerMount+":rw,nosuid,nodev,noexec,size=4g")
			run.requireVerified(t, "container tmpfs", digest)
			run.requireRemoved(t)
		})
		t.Run("one_byte_over", func(t *testing.T) {
			run := newRun(t, "tmpfs", "", aboveSource, fit, free)
			run.requireMount(t, "--tmpfs", producerMount+":rw,nosuid,nodev,noexec,size=4097m")
			run.requireVerified(t, "container tmpfs", digest)
			run.requireRemoved(t)
		})
	})
	t.Run("22_volume_threshold", func(t *testing.T) {
		t.Run("exact", func(t *testing.T) {
			run := newRun(t, "volume", "", exactSource, fit, "4194304")
			run.requireVerified(t, "container volume", digest)
			run.requireRemoved(t)
		})
		t.Run("one_kib_short", func(t *testing.T) {
			run := newRun(t, "volume", "", exactSource, fit, "4194303")
			run.requireEarlyRefusal(t, "restore needs 4096 MiB; Docker volume has 4095 MiB available")
			run.requireRemoved(t)
		})
	})
	t.Run("23_failed_capture_with_output", func(t *testing.T) {
		t.Run("memory", func(t *testing.T) {
			run := newRun(t, "tmpfs", "memory_capture_fails", small, fit, free)
			run.requireEarlyRefusal(t, "could not read Docker MemTotal")
		})
		t.Run("source_size", func(t *testing.T) {
			run := newRun(t, "tmpfs", "size_capture_fails", small, fit, free)
			run.requireEarlyRefusal(t, "could not read pg_database_size from the source PostgreSQL")
		})
		t.Run("volume_space", func(t *testing.T) {
			run := newRun(t, "volume", "df_capture_fails", small, fit, free)
			run.requireEarlyRefusal(t, "could not read Docker volume free space")
		})
		t.Run("pgvector", func(t *testing.T) {
			run := newRun(t, "volume", "pgvector_capture_fails", small, fit, free)
			run.requireFailure(t, "could not read pgvector availability from the restore image")
			run.requireStatus(t, "pending")
			run.requireRemoved(t)
		})
	})
	t.Run("24_force_rm_fallback", func(t *testing.T) {
		run := newRun(t, "volume", "force_rm", large, fit, free)
		run.requireVerified(t, "container volume", digest)
		plain := slices.IndexFunc(run.docker, func(call []string) bool {
			return slices.Equal(call, []string{"rm", "--volumes", stubContainerID})
		})
		if plain < 0 || !slices.ContainsFunc(run.docker[plain+1:], func(call []string) bool {
			return slices.Equal(call, []string{"rm", "--volumes", "--force", stubContainerID})
		}) {
			t.Fatal("plain removal by container ID was not followed by forced removal")
		}
		run.requireRemoved(t)
	})
	t.Run("25_dead_output_reader", func(t *testing.T) {
		for _, scenario := range []string{"dead_stdout", "dead_stdout_and_stderr"} {
			t.Run(scenario, func(t *testing.T) {
				run := newRun(t, "volume", scenario, large, fit, free)
				dir, manifest := run.readManifest(t)
				_, volume := producerNames(manifest.BackupID)
				artifact := filepath.Join(dir, manifest.BackupID+".dump.age")
				if slices.ContainsFunc(run.age, func(call []string) bool {
					return slices.Equal(call, []string{"--decrypt", "-i", filepath.Join(run.root, "identity"), artifact})
				}) {
					t.Fatal("closing the output pipe did not prevent decryption of the retained artifact")
				}
				if slices.ContainsFunc(run.docker, func(call []string) bool {
					return len(call) > 3 && slices.Equal(call[:2], []string{"exec", "-i"}) && call[3] == "pg_restore"
				}) {
					t.Fatal("closing the output pipe did not prevent pg_restore")
				}
				if manifest.Restore.Status != "pending" {
					t.Fatalf("manifest status = %q, want pending", manifest.Restore.Status)
				}
				detach := slices.IndexFunc(run.docker, func(call []string) bool {
					return len(call) > 1 && call[0] == "run" && call[1] == "--detach"
				})
				if detach < 0 {
					t.Fatal("closing the output pipe did not reach detach")
				}
				mount := slices.IndexFunc(run.docker[detach+1:], func(call []string) bool {
					return slices.Equal(call, []string{"container", "inspect", "--format", stubMountsFormat, stubContainerID})
				})
				if mount < 0 {
					t.Fatal("closing the output pipe interrupted the run before the mount check")
				}
				afterMount := run.docker[detach+1+mount+1:]
				if len(afterMount) == 0 ||
					!slices.Equal(afterMount[0], []string{"volume", "inspect", "--format", stubVolLabelFormat, volume}) {
					t.Fatal("closing the output pipe interrupted the run before the mount-time volume-label check")
				}
				label, err := os.ReadFile(filepath.Join(run.root, "mount-volume-label-inspect-completed"))
				if err != nil || string(label) != manifest.BackupID {
					t.Fatalf("mount-time volume-label inspect did not complete: label=%q err=%v", label, err)
				}
				if run.exit != 141 {
					t.Fatalf("closing the output pipe after detach exited %d, want 141:\n%s", run.exit, run.output)
				}
				run.requireRemoved(t)
			})
		}
	})
	t.Run("26_missing_tmpdir", func(t *testing.T) {
		// Bash 5.1+ uses a pipe for short here-strings. This row checks that the
		// run stays fail-closed. Row 33 isolates the temporary-file case.
		run := newRun(t, "tmpfs", "missing_tmpdir", large, fit, free)
		if run.exit == 0 {
			t.Fatal("missing TMPDIR allowed verification with a still-listed container")
		}
		if len(run.entries(t, "output")) == 0 {
			run.requireFailure(t, "expected exactly one ready PostgreSQL primary pod")
			t.Log("the earlier pod-selection here-string failed before a manifest could be written")
			return
		}
		container, _ := producerNames(run.requireStatus(t, "pending"))
		run.requireFailure(t, "could not prove restore container "+container+" is absent")
		if _, err := os.Stat(filepath.Join(run.root, "containers", container)); err != nil {
			t.Fatalf("missing TMPDIR row did not preserve the uninspectable container: %v", err)
		}
	})
	t.Run("27_daemon_identity_at_proof", func(t *testing.T) {
		for _, test := range []struct{ scenario, message string }{
			{"daemon_changed", "Docker daemon changed during the backup"},
			{"daemon_unreadable", "could not read the Docker daemon ID"},
		} {
			t.Run(test.scenario, func(t *testing.T) {
				run := newRun(t, "volume", test.scenario, large, fit, free)
				if _, err := os.Stat(filepath.Join(run.root, "untrusted-daemon-listing")); !os.IsNotExist(err) {
					t.Fatalf("absence proof listed objects without a matching daemon ID: %v", err)
				}
				run.requireFailure(t, test.message)
				id := run.requireStatus(t, "pending")
				container, volume := producerNames(id)
				run.requireFailure(t, "could not prove restore container "+container+" is absent")
				run.requireFailure(t, "could not prove restore volume "+volume+" is absent")
				if strings.Contains(run.output, "Verified pre-migration backup:") {
					t.Fatal("untrusted daemon result was reported as verified")
				}
				if len(run.entries(t, "containers")) != 1 || run.volumeLabel(t, volume) != id {
					t.Fatal("original daemon did not retain the restore objects")
				}
			})
		}
	})
	t.Run("28_container_identity", func(t *testing.T) {
		t.Run("renamed", func(t *testing.T) {
			run := newRun(t, "tmpfs", "container_renamed", large, fit, free)
			container, _ := producerNames(run.requireStatus(t, "pending"))
			run.requireFailure(t, "could not prove restore container "+container+" is absent")
			entries := run.entries(t, "containers")
			if len(entries) != 1 || entries[0].Name() != container+"-renamed" {
				t.Fatal("renamed container did not survive the failed typed inspection")
			}
			state, err := os.ReadFile(filepath.Join(run.root, "containers", entries[0].Name()))
			if err != nil || !strings.HasSuffix(string(state), "\n"+stubContainerID) {
				t.Fatalf("renamed container lost its original ID: state=%q err=%v", state, err)
			}
		})
		t.Run("name_reused", func(t *testing.T) {
			run := newRun(t, "volume", "container_replaced", large, fit, free)
			container, _ := producerNames(run.requireStatus(t, "pending"))
			run.requireFailure(t, "could not prove restore container "+container+" is absent")
			entries := run.entries(t, "containers")
			if len(entries) != 1 || entries[0].Name() != container {
				t.Fatal("original container was not removed or the replacement did not survive")
			}
			state, err := os.ReadFile(filepath.Join(run.root, "containers", container))
			if err != nil || string(state) != "replacement-backup\n\n"+stubOtherID {
				t.Fatalf("replacement container changed: state=%q err=%v", state, err)
			}
			if len(run.entries(t, "volumes")) != 0 {
				t.Fatal("name reuse blocked cleanup of the original container's volume")
			}
		})
	})
	t.Run("29_container_name_collision", func(t *testing.T) {
		for _, mode := range []string{"volume", "tmpfs"} {
			for _, label := range []string{"matching", "other"} {
				t.Run(mode+"/"+label, func(t *testing.T) {
					run := newRun(t, mode, "container_collision_"+label, large, fit, free)
					if slices.ContainsFunc(run.docker, func(call []string) bool {
						return call[0] == "stop" || call[0] == "rm" ||
							(len(call) > 1 && call[0] == "run" && call[1] == "--detach")
					}) {
						t.Fatal("pre-existing restore container was started, stopped, or removed")
					}
					id := run.requireStatus(t, "pending")
					container, _ := producerNames(id)
					run.requireFailure(t, "could not prove restore container "+container+" is absent before creation")
					wantLabel := "pre-existing-backup"
					if label == "matching" {
						wantLabel = id
					}
					state, err := os.ReadFile(filepath.Join(run.root, "containers", container))
					if err != nil || string(state) != wantLabel+"\n\n"+stubOtherID {
						t.Fatalf("pre-existing container changed: state=%q err=%v", state, err)
					}
					if mode == "volume" && (!run.volumeCreated() || len(run.entries(t, "volumes")) != 0) {
						t.Fatal("fresh restore volume was not created and removed")
					}
				})
			}
		}
	})
	t.Run("30_mount_identity", func(t *testing.T) {
		for _, test := range []struct{ scenario, mode, message string }{
			{"wrong_mounted_volume", "volume", "unexpected restore container mounts in volume mode"},
			{"nested_extra_mount", "volume", "unexpected restore container mounts in volume mode"},
			{"tmpfs_extra_mount", "tmpfs", "unexpected restore container mounts in tmpfs mode"},
			{"mount_label_changed", "volume", "has an unexpected backup-id label at mount verification"},
		} {
			t.Run(test.scenario, func(t *testing.T) {
				run := newRun(t, test.mode, test.scenario, large, fit, free)
				if slices.ContainsFunc(run.docker, func(call []string) bool {
					return len(call) > 3 && slices.Equal(call[:2], []string{"exec", "-i"}) && call[3] == "pg_restore"
				}) {
					t.Fatal("pg_restore ran before mount identity was verified")
				}
				run.requireFailure(t, test.message)
				_, volume := producerNames(run.requireStatus(t, "pending"))
				if test.scenario == "mount_label_changed" {
					run.requireNoVolumeRemoval(t)
					if run.volumeLabel(t, volume) != "another-backup" || len(run.entries(t, "containers")) != 0 {
						t.Fatal("mount-time relabel did not preserve only the relabeled volume")
					}
				} else {
					run.requireRemoved(t)
				}
			})
		}
	})
	t.Run("31_df_row_shape", func(t *testing.T) {
		for _, scenario := range []string{"five_df_fields", "spaces_in_df_filesystem", "wrong_df_mount", "invalid_df_blocks", "invalid_df_used", "two_df_rows_without_header"} {
			t.Run(scenario, func(t *testing.T) {
				run := newRun(t, "volume", scenario, large, fit, free)
				run.requireEarlyRefusal(t, "could not read Docker volume free space")
				run.requireRemoved(t)
			})
		}
	})
	t.Run("32_empty_restore_stream", func(t *testing.T) {
		// The stub models the assumption that real pg_restore rejects an empty
		// archive. The script keeps the manifest pending when the pipeline fails.
		run := newRun(t, "volume", "empty_stream", large, fit, free)
		run.requireFailure(t, "restore verification failed; encrypted artifact remains marked pending")
		run.requireStatus(t, "pending")
		if _, err := os.Stat(filepath.Join(run.root, "restored")); !os.IsNotExist(err) {
			t.Fatalf("empty stream was recorded as restored: %v", err)
		}
		run.requireRemoved(t)
	})
	t.Run("33_prove_name_absent_without_tempfile", func(t *testing.T) {
		testProducerAbsenceProof(t, bash, dirs, string(scriptBytes))
	})
	t.Run("34_positive_removal", func(t *testing.T) {
		t.Run("tmpfs_reversible_daemon", func(t *testing.T) {
			run := newRun(t, "tmpfs", "tmpfs_reversible_daemon", large, fit, free)
			run.requireFailure(t, "could not confirm removal of the disposable restore target")
			run.requireStatus(t, "pending")
			if len(run.entries(t, "containers")) != 1 {
				t.Fatal("the restore container on daemon B did not survive")
			}
		})
		t.Run("volume_missing_at_cleanup", func(t *testing.T) {
			run := newRun(t, "volume", "volume_missing_at_cleanup", large, fit, free)
			run.requireFailure(t, "could not confirm removal of the disposable restore target")
			run.requireStatus(t, "pending")
			if len(run.entries(t, "containers")) != 0 {
				t.Fatal("the restore container was not removed before the unavailable volume")
			}
			run.requireNoVolumeRemoval(t)
		})
	})
	t.Run("35_docker_endpoint", func(t *testing.T) {
		const refusal = "--restore-storage volume requires a local Docker endpoint (unix socket); got a remote or unreadable endpoint"
		inspectContext := []string{"context", "inspect", "--format", stubEndpointFormat, stubDockerContext}
		t.Run("remote_host_volume", func(t *testing.T) {
			run := newRun(t, "volume", "remote_host", large, fit, free)
			run.requireEarlyRefusal(t, refusal)
			if len(run.docker) != 0 {
				t.Fatalf("remote DOCKER_HOST refusal invoked Docker: %q", run.docker)
			}
		})
		t.Run("remote_host_tmpfs", func(t *testing.T) {
			run := newRun(t, "tmpfs", "remote_host", large, fit, free)
			run.requireVerified(t, "container tmpfs", digest)
			if !strings.HasPrefix(run.output, "Docker context: "+stubRemoteHost+"\nDocker daemon: daemon-a\n") {
				t.Fatalf("producer did not announce its Docker host and daemon:\n%s", run.output)
			}
			run.requireRemoved(t)
		})
		t.Run("remote_context_volume", func(t *testing.T) {
			run := newRun(t, "volume", "remote_context", large, fit, free)
			run.requireEarlyRefusal(t, refusal)
			if len(run.docker) != 2 || !slices.Equal(run.docker[0], []string{"context", "show"}) ||
				!slices.Equal(run.docker[1], inspectContext) {
				t.Fatalf("remote context refusal invoked Docker beyond endpoint lookup: %q", run.docker)
			}
		})
		t.Run("empty_host_discovers_context", func(t *testing.T) {
			run := newRun(t, "volume", "empty_host", large, fit, free)
			run.requireVerified(t, "container volume", digest)
			if len(run.docker) < 2 || !slices.Equal(run.docker[0], []string{"context", "show"}) ||
				!slices.Equal(run.docker[1], inspectContext) {
				t.Fatalf("empty DOCKER_HOST did not discover and inspect its context: %q", run.docker)
			}
			run.requireRemoved(t)
		})
		t.Run("empty_host_remote_preset_context", func(t *testing.T) {
			run := newRun(t, "volume", "empty_host_remote_context", large, fit, free)
			run.requireEarlyRefusal(t, refusal)
			if len(run.docker) != 1 || !slices.Equal(run.docker[0], inspectContext) {
				t.Fatalf("remote preset context was not the only Docker endpoint checked: %q", run.docker)
			}
		})
		t.Run("local_host_overrides_preset_context", func(t *testing.T) {
			run := newRun(t, "volume", "local_host_conflicting_context", large, fit, free)
			run.requireVerified(t, "container volume", digest)
			if len(run.docker) == 0 || !slices.Equal(run.docker[0], []string{"info"}) {
				t.Fatalf("explicit local Docker host did not bypass context lookup: %q", run.docker)
			}
			run.requireRemoved(t)
		})
		t.Run("context_inspect_nonzero_with_unix_endpoint", func(t *testing.T) {
			run := newRun(t, "volume", "context_inspect_fails", large, fit, free)
			run.requireEarlyRefusal(t, refusal)
			if len(run.docker) != 2 || !slices.Equal(run.docker[0], []string{"context", "show"}) ||
				!slices.Equal(run.docker[1], inspectContext) {
				t.Fatalf("failing context inspect reached Docker beyond endpoint lookup: %q", run.docker)
			}
		})
	})
}

func containerCleanupWarning(name string) string {
	return "restore container " + name + " may still hold a plaintext restore; verify its backup-id label, then remove it with: docker rm --force --volumes " + name
}

func producerTools(t *testing.T) (string, string, []string) {
	t.Helper()
	var dirs []string
	find := func(name string) string {
		t.Helper()
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatalf("producer test requires %s: %v", name, err)
		}
		dir := filepath.Dir(path)
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
		return path
	}
	bash := find("bash")
	if runtime.GOOS == "darwin" {
		bash = "/bin/bash"
		if _, err := os.Stat(bash); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"jq", "openssl", "awk", "basename", "chmod", "date", "dirname", "grep", "mkdir", "mv", "rm", "rmdir", "stat", "tr", "wc"} {
		find(name)
	}
	if _, err := exec.LookPath("sha256sum"); err == nil {
		find("sha256sum")
	} else {
		find("shasum")
	}
	perl := find("perl")
	return bash, perl, dirs
}

type producerRun struct {
	root, output      string
	exit              int
	docker, kube, age [][]string
}

func runProducer(t *testing.T, bash, perl string, toolDirs []string, script, mode, scenario, size, memory, available string) producerRun {
	t.Helper()
	// The producer resolves its output directory with pwd -P.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"bin", "home", "tmp", "output", "containers", "volumes"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(root, "bin")
	const wrapper = "#!/bin/sh\nexec \"$STUB_BINARY\" -test.run=^TestProducerScriptCommandStub$ -- \"${0##*/}\" \"$@\"\n"
	for _, name := range []string{"docker", "kubectl", "age"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(wrapper), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"kubeconfig", "recipients", "identity"} {
		// Deliberately synthetic placeholder material consumed only by the stubs.
		writePrivate(t, filepath.Join(root, name), []byte("hermetic-test-placeholder\n"))
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const driver = `
for tool in age docker kubectl; do
  if [ "$(command -v "$tool")" != "$STUB_DIR/$tool" ]; then
    printf 'wrong executable for %s\n' "$tool" >&2
    exit 97
  fi
done
export STUB_SCRIPT_PID=$$
exec "$@"
`
	args := []string{"-c", driver, "producer-test"}
	switch scenario {
	case "HUP", "INT", "QUIT", "TERM", "second_term", "second_int", "second_hup", "dead_stdout", "dead_stdout_and_stderr":
		args = append(args, perl, "-e", `$SIG{$_}="DEFAULT" for qw(HUP INT QUIT TERM PIPE); exec @ARGV or die`)
	}
	args = append(args, bash, script,
		"--cell", producerCell, "--kubeconfig", filepath.Join(root, "kubeconfig"), "--context", producerContext,
		"--release", producerRelease, "--output-dir", filepath.Join(root, "output"),
		"--age-recipient-file", filepath.Join(root, "recipients"), "--age-identity-file", filepath.Join(root, "identity"),
		"--restore-image", producerImage,
	)
	if mode != "" {
		args = append(args, "--restore-storage", mode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := producerCommand(ctx, bash, args...)
	tmp := filepath.Join(root, "tmp")
	if scenario == "missing_tmpdir" {
		tmp = filepath.Join(root, "missing-tmp")
	}
	cmd.Env = []string{
		"PATH=" + strings.Join(append([]string{bin}, toolDirs...), string(os.PathListSeparator)),
		"HOME=" + filepath.Join(root, "home"), "TMPDIR=" + tmp,
		"STUB_DIR=" + bin, "STUB_ROOT=" + root, "STUB_BINARY=" + binary, "STUB_SCENARIO=" + scenario,
		"STUB_SIZE=" + size, "STUB_MEMORY=" + memory, "STUB_AVAILABLE=" + available,
		"GORACE=atexit_sleep_ms=0",
	}
	if testing.CoverMode() != "" {
		coverDir := filepath.Join(root, "cover")
		if err := os.Mkdir(coverDir, 0700); err != nil {
			t.Fatal(err)
		}
		cmd.Env = append(cmd.Env, "GOCOVERDIR="+coverDir)
	}
	switch scenario {
	case "remote_host":
		cmd.Env = append(cmd.Env, "DOCKER_HOST="+stubRemoteHost)
	case "empty_host":
		cmd.Env = append(cmd.Env, "DOCKER_HOST=")
	case "empty_host_remote_context":
		cmd.Env = append(cmd.Env, "DOCKER_HOST=", "DOCKER_CONTEXT="+stubDockerContext)
	case "local_host_conflicting_context":
		cmd.Env = append(cmd.Env, "DOCKER_HOST="+stubLocalHost, "DOCKER_CONTEXT=conflicting-context")
	}
	var output []byte
	if scenario == "dead_stdout" || scenario == "dead_stdout_and_stderr" {
		output, err = runProducerClosingOutput(ctx, t, cancel, cmd, root, scenario == "dead_stdout_and_stderr")
	} else {
		output, err = cmd.CombinedOutput()
	}
	run := producerRun{root: root, output: string(output)}
	if err != nil {
		var exit *exec.ExitError
		if ctx.Err() != nil || !errors.As(err, &exit) {
			t.Fatalf("run producer: %v (context: %v)\n%s", err, ctx.Err(), output)
		}
		run.exit = exit.ExitCode()
	}
	if data, err := os.ReadFile(filepath.Join(root, "stub-errors")); err == nil {
		t.Fatalf("unexpected command or stub failure:\n%s%s", data, output)
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if run.exit == 97 {
		t.Fatalf("producer stub resolution failed:\n%s", output)
	}
	run.docker = run.readCalls(t, "docker")
	run.kube = run.readCalls(t, "kubectl")
	run.age = run.readCalls(t, "age")
	return run
}

func producerCommand(ctx context.Context, executable string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

func testProducerAbsenceProof(t *testing.T, bash string, toolDirs []string, script string) {
	t.Helper()
	const opening = "\nprove_name_absent() {\n"
	_, body, found := strings.Cut(script, opening)
	body, _, closed := strings.Cut(body, "\n}\n")
	if !found || !closed || body == "" {
		t.Fatal("could not extract prove_name_absent from the producer script")
	}
	// A long listing forces a tempfile even on Bash versions that use pipes
	// for short here-strings. Listing via command substitution still works.
	const driver = `
trap '' XFSZ || exit 97
ulimit -f 0 || exit 97
printf -v padding '%*s' 131072 ''
listing() {
  local status="$1"
  shift
  printf '%s\n' "$@" "$padding"
  return "$status"
}
prove_name_absent target listing "$@"
`
	for _, test := range []struct {
		name, listingStatus string
		lines               []string
		want                int
	}{
		{"listed", "0", []string{"another", "target", "unrelated"}, 1},
		{"absent", "0", []string{"another"}, 0},
		{"listing_fails", "2", []string{"another"}, 1},
		{"near_matches", "0", []string{"target-suffix", "prefix-target"}, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			args := []string{"-c", opening + body + "\n}\n" + driver, "prove-name-absent-test", test.listingStatus}
			cmd := producerCommand(ctx, bash, append(args, test.lines...)...)
			root := t.TempDir()
			cmd.Env = []string{"PATH=" + strings.Join(toolDirs, string(os.PathListSeparator)), "HOME=" + root, "TMPDIR=" + root}
			output, err := cmd.CombinedOutput()
			got := 0
			if err != nil {
				var exit *exec.ExitError
				if ctx.Err() != nil || !errors.As(err, &exit) {
					t.Fatalf("isolated prove_name_absent: %v (context: %v)\n%s", err, ctx.Err(), output)
				}
				got = exit.ExitCode()
			}
			if got != test.want {
				t.Fatalf("prove_name_absent with ulimit -f 0 returned %d, want %d:\n%s", got, test.want, output)
			}
		})
	}
}

func runProducerClosingOutput(ctx context.Context, t *testing.T, cancel context.CancelFunc, cmd *exec.Cmd, root string, closeStderr bool) ([]byte, error) {
	t.Helper()
	fifo := filepath.Join(root, "resume-detach")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatalf("create detach FIFO: %v", err)
	}
	// Open both ends without waiting for the child. The FIFO carries one byte.
	resume, err := syscall.Open(fifo, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(resume) }()

	newPipe := func() (*os.File, *os.File) {
		t.Helper()
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = reader.Close()
			_ = writer.Close()
		})
		return reader, writer
	}
	ready, notify := newPipe()
	stdout, stdoutWriter := newPipe()
	cmd.ExtraFiles = []*os.File{notify}
	cmd.Stdout = stdoutWriter
	var stderrOutput bytes.Buffer
	var stderr, stderrWriter *os.File
	cmd.Stderr = &stderrOutput
	if closeStderr {
		stderr, stderrWriter = newPipe()
		cmd.Stderr = stderrWriter
	}
	deadline, _ := ctx.Deadline()
	if err := ready.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	_ = notify.Close()
	_ = stdoutWriter.Close()
	if closeStderr {
		_ = stderrWriter.Close()
	}
	var token [1]byte
	_, readyErr := io.ReadFull(ready, token[:])
	_ = stdout.Close()
	if closeStderr {
		_ = stderr.Close()
	}
	_, releaseErr := syscall.Write(resume, []byte{1})
	if readyErr != nil || token[0] != 1 || releaseErr != nil {
		cancel()
		err := cmd.Wait()
		t.Fatalf("detach did not rendezvous with the output reader: ready=%v token=%d release=%v wait=%v\n%s",
			readyErr, token[0], releaseErr, err, &stderrOutput)
	}
	err = cmd.Wait()
	return stderrOutput.Bytes(), err
}

func (run producerRun) readCalls(t *testing.T, name string) [][]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(run.root, name+".jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var call []string
		if err := json.Unmarshal(line, &call); err != nil {
			t.Fatalf("decode %s call: %v", name, err)
		}
		calls = append(calls, call)
	}
	return calls
}

func (run producerRun) requireFailure(t *testing.T, message string) {
	t.Helper()
	if run.exit == 0 || !strings.Contains(run.output, message) {
		t.Fatalf("expected refusal containing %q, exit=%d:\n%s", message, run.exit, run.output)
	}
}

func (run producerRun) requireEarlyRefusal(t *testing.T, message string) {
	t.Helper()
	for _, call := range run.kube {
		if slices.ContainsFunc(call, func(arg string) bool { return strings.Contains(arg, "exec pg_dump") }) {
			t.Fatal("pg_dump ran before the restore-space refusal")
		}
	}
	run.requireFailure(t, message)
	if entries := run.entries(t, "output"); len(entries) != 0 {
		t.Fatalf("early refusal left backup directory %s", entries[0].Name())
	}
}

func (run producerRun) entries(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(run.root, dir))
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func (run producerRun) requireRemoved(t *testing.T) {
	t.Helper()
	if entries := run.entries(t, "containers"); len(entries) != 0 {
		t.Fatalf("restore container was not removed: %s", entries[0].Name())
	}
	if entries := run.entries(t, "volumes"); len(entries) != 0 {
		t.Fatalf("restore volume was not removed: %s", entries[0].Name())
	}
}

func (run producerRun) requireNoVolumeRemoval(t *testing.T) {
	t.Helper()
	if slices.ContainsFunc(run.docker, func(call []string) bool {
		return len(call) >= 2 && call[0] == "volume" && call[1] == "rm"
	}) {
		t.Fatalf("attempted to remove a volume belonging to another backup: %q", run.docker)
	}
}

func (run producerRun) volumeLabel(t *testing.T, volume string) string {
	t.Helper()
	label, err := os.ReadFile(filepath.Join(run.root, "volumes", volume))
	if err != nil {
		t.Fatalf("read preserved volume label: %v", err)
	}
	return string(label)
}

func (run producerRun) volumeCreated() bool {
	return slices.ContainsFunc(run.docker, func(call []string) bool {
		return len(call) > 1 && call[0] == "volume" && call[1] == "create"
	})
}

func (run producerRun) requireMount(t *testing.T, option, value string) {
	t.Helper()
	for _, call := range run.docker {
		if len(call) < 2 || call[0] != "run" || call[1] != "--detach" {
			continue
		}
		if i := slices.Index(call, option); i >= 0 && i+1 < len(call) && call[i+1] == value {
			return
		}
		t.Fatalf("restore mount: want %s %s, got %q", option, value, call)
	}
	t.Fatal("no docker run --detach call")
}

type producerManifest struct {
	BackupID string `json:"backup_id"`
	Restore  struct {
		Status  string `json:"status"`
		Storage string `json:"plaintext_storage"`
	} `json:"restore_verification"`
	Procedure struct {
		Digest string `json:"script_sha256"`
	} `json:"procedure"`
}

func (run producerRun) readManifest(t *testing.T) (string, producerManifest) {
	t.Helper()
	entries := run.entries(t, "output")
	if len(entries) != 1 || !entries[0].IsDir() {
		t.Fatalf("expected one backup directory, got %d entries:\n%s", len(entries), run.output)
	}
	id := entries[0].Name()
	dir := filepath.Join(run.root, "output", id)
	data, err := os.ReadFile(filepath.Join(dir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest producerManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.BackupID != id {
		t.Fatalf("manifest backup_id = %q, want %q", manifest.BackupID, id)
	}
	return dir, manifest
}

func (run producerRun) requireStatus(t *testing.T, status string) string {
	t.Helper()
	_, manifest := run.readManifest(t)
	if manifest.Restore.Status != status {
		t.Fatalf("manifest status = %q, want %q", manifest.Restore.Status, status)
	}
	return manifest.BackupID
}

func (run producerRun) requireVerified(t *testing.T, storage, digest string) string {
	t.Helper()
	if run.exit != 0 {
		t.Fatalf("producer exited %d:\n%s", run.exit, run.output)
	}
	dir, manifest := run.readManifest(t)
	if manifest.Restore.Status != "verified" {
		t.Fatalf("manifest status = %q, want verified", manifest.Restore.Status)
	}
	if manifest.Restore.Storage != storage {
		t.Fatalf("manifest plaintext_storage = %q, want %q", manifest.Restore.Storage, storage)
	}
	if manifest.Procedure.Digest != digest {
		t.Fatalf("procedure.script_sha256 = %q, want %q", manifest.Procedure.Digest, digest)
	}
	if !slices.ContainsFunc(run.age, func(call []string) bool {
		return slices.Equal(call, []string{"--decrypt", "-i", filepath.Join(run.root, "identity"), filepath.Join(dir, manifest.BackupID+".dump.age")})
	}) {
		t.Fatal("verified run never decrypted its retained artifact")
	}
	report, findings := Verify([]string{dir}, Options{
		Release: producerRelease, RequiredCells: []string{producerCell}, MaxAge: time.Hour,
	})
	if report.Result != "pass" || len(findings) != 0 {
		t.Fatalf("verifier refused producer evidence: report=%+v findings=%v", report, findings)
	}
	return manifest.BackupID
}

func producerNames(id string) (container, volume string) {
	digest := sha256.Sum256([]byte(id))
	suffix := fmt.Sprintf("%x", digest[:6])
	return containerPrefix + suffix, volumePrefix + suffix
}

// TestProducerScriptCommandStub is re-executed by the three private tool
// wrappers. Exit directly so the testing harness never writes to a pipeline.
func TestProducerScriptCommandStub(_ *testing.T) {
	root := os.Getenv("STUB_ROOT")
	args := os.Args
	if root == "" || len(args) < 4 || args[2] != "--" {
		return
	}
	stub := producerStub{root: root, scenario: os.Getenv("STUB_SCENARIO")}
	tool, call := args[3], args[4:]
	record, err := json.Marshal(call)
	stub.must(err)
	stub.append(tool+".jsonl", append(record, '\n'))

	status := 97
	switch tool {
	case "docker":
		status = stub.docker(call)
	case "kubectl":
		status = stub.kubectl(call)
	case "age":
		status = stub.age(call)
	}
	if status == 97 {
		stub.append("stub-errors", []byte(tool+" "+string(record)+"\n"))
	}
	os.Exit(status)
}

type producerStub struct {
	root, scenario string
}

func (s producerStub) must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		s.append("stub-errors", []byte(err.Error()+"\n"))
		os.Exit(97)
	}
}

func (s producerStub) append(name string, data []byte) {
	f, err := os.OpenFile(filepath.Join(s.root, name), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err == nil {
		_, err = f.Write(data)
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(97)
	}
}

func (s producerStub) write(path, value string) {
	s.must(os.WriteFile(filepath.Join(s.root, path), []byte(value), 0600))
}

func (s producerStub) read(path string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(s.root, path))
	if os.IsNotExist(err) {
		return "", false
	}
	s.must(err)
	return string(data), true
}

func stubPrint(value string) int {
	fmt.Println(value)
	return 0
}

func (s producerStub) docker(args []string) int {
	const labelFormat = `{{index .Config.Labels "com.witwave.witself.backup-id"}}`
	const namesFormat = "{{.Names}}"
	imageID := "sha256:" + strings.Repeat("ab", 32)

	showContext := slices.Equal(args, []string{"context", "show"})
	switch s.scenario {
	case "empty_host":
		if !showContext && os.Getenv("DOCKER_CONTEXT") != stubDockerContext {
			s.append("stub-errors", []byte("Docker call after context discovery did not use the pinned context\n"))
			return 97
		}
	case "local_host_conflicting_context":
		if _, set := os.LookupEnv("DOCKER_CONTEXT"); set {
			s.append("stub-errors", []byte("Docker call for the explicit local host still had DOCKER_CONTEXT set\n"))
			return 97
		}
	}
	if slices.Equal(args, []string{"info"}) {
		return 0
	}
	if showContext {
		return stubPrint(stubDockerContext)
	}
	if host := os.Getenv("DOCKER_HOST"); host != stubRemoteHost && host != stubLocalHost && os.Getenv("DOCKER_CONTEXT") != stubDockerContext {
		s.append("stub-errors", []byte("Docker call did not use the pinned context\n"))
		return 97
	}
	switch {
	case slices.Equal(args, []string{"context", "inspect", "--format", stubEndpointFormat, stubDockerContext}):
		switch s.scenario {
		case "remote_context", "empty_host_remote_context":
			return stubPrint("tcp://example.invalid:2376")
		case "context_inspect_fails":
			_, err := fmt.Println(stubLocalHost)
			s.must(err)
			return 1
		}
		return stubPrint(stubLocalHost)
	case slices.Equal(args, []string{"info", "--format", "{{.ID}}"}):
		if s.afterCatalog() {
			switch s.scenario {
			case "daemon_changed":
				return stubPrint("daemon-b")
			case "daemon_unreadable":
				return 1
			}
		}
		return stubPrint("daemon-a")
	case slices.Equal(args, []string{"info", "--format", "{{.MemTotal}}"}):
		fmt.Println(os.Getenv("STUB_MEMORY"))
		if s.scenario == "memory_capture_fails" {
			return 1
		}
		return 0
	case slices.Equal(args, []string{"image", "inspect", "--format", "{{.Id}}", producerImage}):
		return stubPrint(imageID)
	case slices.Equal(args, []string{"ps", "--all", "--format", namesFormat}):
		s.seedContainerCollision()
		return s.list("containers", false)
	case slices.Equal(args, []string{"ps", "--all", "--no-trunc", "--format", "{{.ID}}"}):
		return s.list("containers", true)
	case slices.Equal(args, []string{"volume", "ls", "--quiet"}):
		return s.list("volumes", false)
	case len(args) == 3 && slices.Equal(args[:2], []string{"container", "inspect"}):
		return s.inspectContainer(args[2], "")
	case len(args) == 5 && slices.Equal(args[:4], []string{"container", "inspect", "--format", labelFormat}):
		return s.inspectContainer(args[4], "label")
	case len(args) == 5 && slices.Equal(args[:4], []string{"container", "inspect", "--format", stubIDLabelFormat}):
		return s.inspectContainer(args[4], "id_and_label")
	case len(args) == 5 && slices.Equal(args[:4], []string{"container", "inspect", "--format", stubMountsFormat}):
		return s.inspectContainer(args[4], "mounts")
	case len(args) == 5 && slices.Equal(args[:4], []string{"volume", "inspect", "--format", stubVolLabelFormat}):
		if !validStubName(args[4], volumePrefix) {
			return 97
		}
		label, found := s.read(filepath.Join("volumes", args[4]))
		_, restored := s.read("restored")
		missingAtCleanup := s.scenario == "volume_missing_at_cleanup" && s.afterCatalog()
		if !found || s.proofDaemonUnavailable() || missingAtCleanup || (restored && s.scenario == "volume_inspect_fails") {
			return 1
		}
		_, err := fmt.Println(label)
		s.must(err)
		if s.scenario == "dead_stdout" || s.scenario == "dead_stdout_and_stderr" {
			// The creation read-back precedes the container, and cleanup removes
			// the container before inspecting the volume again.
			container, _ := producerNames(label)
			if _, running := s.read(filepath.Join("containers", container)); running {
				s.write("mount-volume-label-inspect-completed", label)
			}
		}
		return 0
	case len(args) == 5 && slices.Equal(args[:3], []string{"volume", "create", "--label"}):
		return s.createVolume(args[3], args[4])
	case len(args) == 3 && slices.Equal(args[:2], []string{"volume", "rm"}):
		return s.removeVolume(args[2])
	case len(args) == 4 && slices.Equal(args[:3], []string{"stop", "--time", "10"}):
		_, status := s.resolveContainer(args[3])
		if status != 0 {
			return status
		}
		var secondSignal os.Signal
		switch s.scenario {
		case "second_term":
			secondSignal = syscall.SIGTERM
		case "second_int":
			secondSignal = os.Interrupt
		case "second_hup":
			secondSignal = syscall.SIGHUP
		}
		if secondSignal != nil {
			s.signalScript(secondSignal)
			s.write("second-signal-sent", s.scenario)
		}
		return 0
	case len(args) >= 2 && args[0] == "rm":
		name, status := s.resolveContainer(args[len(args)-1])
		if status != 0 {
			return status
		}
		switch {
		case slices.Equal(args[1:len(args)-1], []string{"--volumes"}):
			if s.scenario == "force_rm" {
				return 1
			}
			return s.remove("containers", name)
		case slices.Equal(args[1:len(args)-1], []string{"--volumes", "--force"}):
			return s.remove("containers", name)
		}
	case len(args) >= 2 && args[0] == "run":
		return s.run(args[1:], imageID)
	case len(args) >= 4 && args[0] == "exec":
		return s.execDocker(args[1:])
	}
	return 97
}

func validStubName(name, prefix string) bool {
	suffix, ok := strings.CutPrefix(name, prefix)
	return ok && len(suffix) == 12 && strings.Trim(suffix, "0123456789abcdef") == ""
}

func (s producerStub) afterCatalog() bool {
	_, checked := s.read("catalog-checked")
	return checked
}

func (s producerStub) proofDaemonUnavailable() bool {
	return s.afterCatalog() && (s.scenario == "daemon_changed" || s.scenario == "daemon_unreadable")
}

func (s producerStub) entries(kind string) []os.DirEntry {
	entries, err := os.ReadDir(filepath.Join(s.root, kind))
	s.must(err)
	return entries
}

func (s producerStub) containerState(name string) (label, volume, id string) {
	value, _ := s.read(filepath.Join("containers", name))
	fields := strings.Split(value, "\n")
	if len(fields) != 3 {
		s.must(fmt.Errorf("invalid state for stub container %s", name))
	}
	return fields[0], fields[1], fields[2]
}

func (s producerStub) resolveContainer(ref string) (string, int) {
	_, issued := s.read("container-id-issued")
	switch {
	case len(ref) == 64 && strings.Trim(ref, "0123456789abcdef") == "":
	case validStubName(ref, containerPrefix) && !issued:
	default:
		return "", 97
	}
	// The restore commands reach daemon B through the catalog query. Daemon A
	// answers the initial and cleanup queries and never had this container.
	if s.proofDaemonUnavailable() || (s.scenario == "tmpfs_reversible_daemon" && s.afterCatalog()) {
		return "", 1
	}
	for _, entry := range s.entries("containers") {
		name := entry.Name()
		_, _, id := s.containerState(name)
		if ref == id || ref == name {
			return name, 0
		}
	}
	return "", 1
}

func (s producerStub) inspectContainer(ref, format string) int {
	name, status := s.resolveContainer(ref)
	if status != 0 {
		return status
	}
	if _, restored := s.read("restored"); restored {
		switch s.scenario {
		case "container_inspect_fails", "missing_tmpdir", "container_renamed":
			return 1
		}
	}
	label, volume, id := s.containerState(name)
	switch format {
	case "id_and_label":
		if !validStubName(ref, containerPrefix) {
			return 97
		}
		s.write("container-id-issued", "")
		return stubPrint(id + " " + label)
	case "label":
		if s.scenario == "container_replaced" && s.afterCatalog() {
			if _, replaced := s.read("container-name-reused"); !replaced {
				s.renameContainer(name)
				s.write(filepath.Join("containers", name), "replacement-backup\n\n"+stubOtherID)
				s.write("container-name-reused", "")
			}
		}
		return stubPrint(label)
	case "mounts":
		mount := func(name, path string) string {
			return fmt.Sprintf(`{"Type":"volume","Name":%q,"Destination":%q}`, name, path)
		}
		switch s.scenario {
		case "wrong_mounted_volume", "tmpfs_extra_mount":
			return stubPrint("[" + mount("some-other-volume", producerMount) + "]")
		case "nested_extra_mount":
			return stubPrint("[" + mount(volume, producerMount) + "," + mount("nested-volume", producerMount+"/18") + "]")
		case "mount_label_changed":
			s.write(filepath.Join("volumes", volume), "another-backup")
		}
		if volume == "" {
			return stubPrint("[]")
		}
		return stubPrint("[" + mount(volume, producerMount) + "]")
	}
	return 0
}

func (s producerStub) renameContainer(name string) {
	path := filepath.Join(s.root, "containers", name)
	s.must(os.Rename(path, path+"-renamed"))
}

func (s producerStub) seedContainerCollision() {
	label := "pre-existing-backup"
	switch s.scenario {
	case "container_collision_matching", "container_collision_other":
	default:
		return
	}
	if _, seeded := s.read("container-collision-seeded"); seeded {
		return
	}
	backups := s.entries("output")
	if len(backups) != 1 {
		s.must(fmt.Errorf("expected backup directory before seeding container collision"))
	}
	id := backups[0].Name()
	name, _ := producerNames(id)
	if s.scenario == "container_collision_matching" {
		label = id
	}
	s.write(filepath.Join("containers", name), label+"\n\n"+stubOtherID)
	s.write("container-collision-seeded", "")
}

func (s producerStub) list(kind string, ids bool) int {
	if s.proofDaemonUnavailable() {
		s.write("untrusted-daemon-listing", "")
		return 0
	}
	if (kind == "containers" && s.scenario == "tmpfs_reversible_daemon") ||
		(kind == "volumes" && s.scenario == "volume_missing_at_cleanup" && s.afterCatalog()) {
		return 0
	}
	if _, done := s.read("restored"); done && s.scenario == "listings_fail" {
		return 1
	}
	if kind == "volumes" && s.scenario == "volume_collision" {
		backups, err := os.ReadDir(filepath.Join(s.root, "output"))
		s.must(err)
		if len(backups) != 1 {
			return 97
		}
		_, name := producerNames(backups[0].Name())
		if _, exists := s.read(filepath.Join(kind, name)); !exists {
			s.write(filepath.Join(kind, name), "pre-existing-backup")
		}
	}
	for _, entry := range s.entries(kind) {
		value := entry.Name()
		if ids {
			_, _, value = s.containerState(value)
		}
		fmt.Println(value)
	}
	return 0
}

func (s producerStub) remove(kind, name string) int {
	err := os.Remove(filepath.Join(s.root, kind, name))
	if os.IsNotExist(err) {
		return 1
	}
	s.must(err)
	return 0
}

func (s producerStub) createVolume(labelArg, name string) int {
	label, ok := strings.CutPrefix(labelArg, producerLabel)
	_, expected := producerNames(label)
	if !ok || label == "" || name != expected {
		return 97
	}
	if _, exists := s.read(filepath.Join("volumes", name)); !exists {
		if s.scenario == "create_wrong_label" {
			label = "another-backup"
		}
		s.write(filepath.Join("volumes", name), label)
	}
	if s.scenario == "create_then_fail" {
		return 1
	}
	return stubPrint(name)
}

func (s producerStub) removeVolume(name string) int {
	if !validStubName(name, volumePrefix) {
		return 97
	}
	if s.scenario == "volume_rm_fails" {
		return 1
	}
	for _, entry := range s.entries("containers") {
		_, mounted, _ := s.containerState(entry.Name())
		if mounted == name {
			return 1
		}
	}
	return s.remove("volumes", name)
}

func (s producerStub) run(args []string, imageID string) int {
	var isolated = []string{"--rm", "--pull=never", "--network", "none"}
	if len(args) == 9 && slices.Equal(args[:4], isolated) &&
		slices.Equal(args[4:8], []string{imageID, "sh", "-eu", "-c"}) &&
		strings.Contains(args[8], "postgres --version") && strings.Contains(args[8], "/extension/vector.control") {
		return stubPrint("postgres (PostgreSQL) 18.4")
	}
	if len(args) == 12 && slices.Equal(args[:4], isolated) &&
		slices.Equal(args[4:], []string{"--mount", "type=volume,target=" + producerMount, "--env", "LC_ALL=C", imageID, "df", "-Pk", producerMount}) {
		const header = "Filesystem 1024-blocks Used Available Capacity Mounted on"
		if s.scenario == "two_df_rows_without_header" {
			fmt.Printf("/dev/other 9000000 1 %s 1%% %s\n", os.Getenv("STUB_AVAILABLE"), producerMount)
		} else {
			fmt.Println(header)
		}
		if s.scenario != "one_df_line" {
			available := os.Getenv("STUB_AVAILABLE")
			if s.scenario == "invalid_df_number" {
				available = "invalid"
			}
			row := []string{"/dev/test", "9000000", "1", available, "1%", producerMount}
			switch s.scenario {
			case "five_df_fields":
				row = row[:5]
			case "spaces_in_df_filesystem":
				// Both the old parser's $4 and the actual available field look large enough.
				row[0], row[2] = "/dev/test disk", available
			case "wrong_df_mount":
				row[5] = producerMount + "-other"
			case "invalid_df_blocks":
				row[1] = "invalid"
			case "invalid_df_used":
				row[2] = "invalid"
			}
			fmt.Println(strings.Join(row, " "))
		}
		if s.scenario == "three_df_lines" {
			fmt.Println("unexpected third line")
		}
		if s.scenario == "df_capture_fails" {
			return 1
		}
		return 0
	}
	if len(args) != 15 || !slices.Equal(args[:3], []string{"--detach", "--pull=never", "--name"}) ||
		args[4] != "--label" || !slices.Equal(args[6:8], []string{"--network", "none"}) ||
		!slices.Equal(args[10:], []string{"--env", "POSTGRES_HOST_AUTH_METHOD=trust", "--env", "POSTGRES_DB=witself_restore_verify", imageID}) {
		return 97
	}
	label, ok := strings.CutPrefix(args[5], producerLabel)
	container, volume := producerNames(label)
	if !ok || label == "" || args[3] != container {
		return 97
	}
	mountedVolume := ""
	switch args[8] {
	case "--tmpfs":
		prefix := producerMount + ":rw,nosuid,nodev,noexec,size="
		if size, ok := strings.CutPrefix(args[9], prefix); !ok || size == "" {
			return 97
		}
	case "--mount":
		if args[9] != "type=volume,source="+volume+",target="+producerMount {
			return 97
		}
		if owner, exists := s.read(filepath.Join("volumes", volume)); !exists || owner != label {
			return 1
		}
		mountedVolume = volume
	default:
		return 97
	}
	if s.scenario == "10_detach_failure" {
		return 125
	}
	s.seedContainerCollision()
	if _, exists := s.read(filepath.Join("containers", container)); exists {
		return 125
	}
	s.write(filepath.Join("containers", container), label+"\n"+mountedVolume+"\n"+stubContainerID)
	if s.scenario == "10b_partial_detach" {
		return 125
	}
	if s.scenario == "dead_stdout" || s.scenario == "dead_stdout_and_stderr" {
		resume, err := os.Open(filepath.Join(s.root, "resume-detach"))
		s.must(err)
		notify := os.NewFile(3, "detach-ready")
		_, err = notify.Write([]byte{1})
		s.must(err)
		s.must(notify.Close())
		var token [1]byte
		_, err = io.ReadFull(resume, token[:])
		s.must(err)
		s.must(resume.Close())
		if token[0] != 1 {
			return 97
		}
	}
	s.write("container-id-issued", "")
	return stubPrint(stubContainerID)
}

func (s producerStub) signalScript(signal os.Signal) {
	pid, err := strconv.Atoi(os.Getenv("STUB_SCRIPT_PID"))
	s.must(err)
	if pid <= 1 {
		s.must(fmt.Errorf("invalid producer script PID %d", pid))
	}
	process, err := os.FindProcess(pid)
	s.must(err)
	s.must(process.Signal(signal))
}

func (s producerStub) execDocker(args []string) int {
	const db = "--dbname=witself_restore_verify"
	if len(args) == 9 && args[0] == "-i" &&
		slices.Equal(args[2:], []string{"pg_restore", "--username=postgres", db, "--exit-on-error",
			"--single-transaction", "--no-owner", "--no-privileges"}) {
		data, err := io.ReadAll(os.Stdin)
		s.must(err)
		name, status := s.resolveContainer(args[1])
		if status != 0 {
			return status
		}
		dump, exists := s.read("dump-bytes")
		if !exists || len(data) == 0 || !bytes.Equal(data, []byte(dump)) || s.scenario == "restore_failure" {
			return 1
		}
		_, volume, id := s.containerState(name)
		s.write("restored", "")
		switch s.scenario {
		case "volume_label_changed":
			s.write(filepath.Join("volumes", volume), "another-backup")
		case "container_label_changed":
			s.write(filepath.Join("containers", name), "another-backup\n"+volume+"\n"+id)
		case "TERM", "second_term", "second_int", "second_hup":
			s.signalScript(syscall.SIGTERM)
		case "INT":
			s.signalScript(os.Interrupt)
		case "HUP":
			s.signalScript(syscall.SIGHUP)
		case "QUIT":
			s.signalScript(syscall.SIGQUIT)
		}
		return 0
	}

	if args[1] != "psql" {
		return 97
	}
	name, status := s.resolveContainer(args[0])
	if status != 0 {
		return status
	}
	options := args[2:]
	if slices.Equal(options, []string{"--host=127.0.0.1", "--username=postgres", db,
		"--tuples-only", "--no-align", "--command=SELECT 1;"}) {
		return stubPrint("1")
	}
	common := []string{"--username=postgres", db, "--tuples-only", "--no-align"}
	if len(options) < len(common) || !slices.Equal(options[:len(common)], common) {
		return 97
	}
	switch {
	case slices.Equal(options[4:], []string{"--set=ON_ERROR_STOP=1", "--command=SHOW server_version_num;"}):
		return stubPrint("180004")
	case slices.Equal(options[4:], []string{"--set=ON_ERROR_STOP=1", "--command=SHOW data_directory;"}):
		switch s.scenario {
		case "unrelated_path":
			return stubPrint("/elsewhere")
		case "sibling_path":
			return stubPrint(producerMount + "-other/x")
		}
		return stubPrint(producerMount + "/18/docker")
	case slices.Equal(options[4:], []string{"--set=ON_ERROR_STOP=1", "--command=SELECT count(*) FROM pg_available_extensions WHERE name = 'vector';"}):
		if s.scenario == "pgvector_capture_fails" {
			fmt.Println("1")
			return 1
		}
		return stubPrint("1")
	case len(options) == 7 && slices.Equal(options[4:6], []string{"--field-separator=|", "--set=ON_ERROR_STOP=1"}) &&
		strings.HasPrefix(options[6], "--command=\n") && strings.Contains(options[6], "FROM public.accounts"):
		if _, restored := s.read("restored"); !restored {
			return 1
		}
		s.write("catalog-checked", "")
		if s.scenario == "container_renamed" {
			s.renameContainer(name)
		}
		return stubPrint("91|120|3|0|0|1")
	}
	return 97
}

func (s producerStub) kubectl(args []string) int {
	prefix := []string{"--kubeconfig", filepath.Join(s.root, "kubeconfig"), "--context", producerContext}
	if len(args) < len(prefix) || !slices.Equal(args[:len(prefix)], prefix) {
		return 97
	}
	args = args[len(prefix):]
	if slices.Equal(args, []string{"-n", "argocd", "get", "applications.argoproj.io", "witself-postgresql",
		"-o", `jsonpath={.metadata.labels.witself\.io/cell}`}) {
		return stubPrint(producerCell)
	}
	if slices.Equal(args, []string{"-n", "witself", "get", "pods", "-l",
		"app.kubernetes.io/instance=witself-postgresql,app.kubernetes.io/component=primary", "-o", "json"}) {
		return stubPrint(`{"items":[{"metadata":{"name":"postgres-0"},"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True"}]},"spec":{"containers":[{"name":"postgresql"}]}}]}`)
	}
	execPrefix := []string{"-n", "witself", "exec", "postgres-0", "-c", "postgresql", "--", "env",
		"PGOPTIONS=-c default_transaction_read_only=on -c statement_timeout=0", "sh", "-eu", "-c"}
	n := len(execPrefix)
	if len(args) < n+1 || !slices.Equal(args[:n], execPrefix) {
		return 97
	}
	body := args[n]
	if len(args) == n+1 && strings.Contains(body, "exec pg_dump") && strings.Contains(body, "--format=custom") {
		data := "synthetic archive\x00bytes for offline verification\n"
		if s.scenario == "empty_stream" {
			data = ""
		}
		s.write("dump-bytes", data)
		_, err := io.WriteString(os.Stdout, data)
		s.must(err)
		return 0
	}
	if len(args) != n+3 || args[n+1] != "sh" || !strings.Contains(body, "exec psql") {
		return 97
	}
	switch args[len(args)-1] {
	case "SHOW server_version_num;":
		return stubPrint("180004")
	case "SELECT COALESCE(MAX(version_id) FILTER (WHERE is_applied), 0) FROM public.goose_db_version;":
		return stubPrint("91")
	case "SELECT count(*) FROM pg_catalog.pg_extension WHERE extname = 'vector';":
		return stubPrint("1")
	case "SELECT pg_database_size(current_database());":
		fmt.Println(os.Getenv("STUB_SIZE"))
		if s.scenario == "size_capture_fails" {
			return 1
		}
		return 0
	}
	return 97
}

func (s producerStub) age(args []string) int {
	const emptyCiphertext = "synthetic age framing for an empty stream"
	recipients := []string{"-R", filepath.Join(s.root, "recipients")}
	identity := []string{"--decrypt", "-i", filepath.Join(s.root, "identity")}
	switch {
	case slices.Equal(args, recipients), slices.Equal(args, identity):
		_, err := io.Copy(os.Stdout, os.Stdin)
		s.must(err)
		return 0
	case len(args) == 4 && slices.Equal(args[:2], recipients) && args[2] == "-o" &&
		strings.HasPrefix(args[3], filepath.Join(s.root, "output")+string(os.PathSeparator)) &&
		strings.HasSuffix(args[3], ".dump.age.part"):
		// The stub copies synthetic dump bytes; production age is never used.
		data, err := io.ReadAll(os.Stdin)
		s.must(err)
		if len(data) == 0 {
			// Keep a non-empty artifact, as real age does for empty plaintext.
			data = []byte(emptyCiphertext)
		}
		s.must(os.WriteFile(args[3], data, 0600))
		return 0
	case len(args) == 4 && slices.Equal(args[:3], identity) &&
		strings.HasPrefix(args[3], filepath.Join(s.root, "output")+string(os.PathSeparator)) &&
		strings.HasSuffix(args[3], ".dump.age"):
		data, err := os.ReadFile(args[3])
		s.must(err)
		if string(data) == emptyCiphertext {
			return 0
		}
		_, err = os.Stdout.Write(data)
		s.must(err)
		return 0
	}
	return 97
}
