package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCapturePacingPrivateFileModeForPlatform(t *testing.T) {
	for _, mode := range []os.FileMode{0o666, 0o444} {
		if !privateFileModeForPlatform("windows", mode) {
			t.Errorf("Windows rejected projected mode %#o", mode)
		}
	}
	for _, platform := range []string{"darwin", "linux"} {
		for _, mode := range []os.FileMode{0o640, 0o604} {
			if privateFileModeForPlatform(platform, mode) {
				t.Errorf("%s accepted non-private mode %#o", platform, mode)
			}
		}
		if !privateFileModeForPlatform(platform, 0o400) || !privateFileModeForPlatform(platform, 0o600) {
			t.Errorf("%s rejected owner-only mode", platform)
		}
	}
}

func TestCapturePacingRecoversPrivateStagingFile(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	p := loadCapturePacing("codex")
	if p.problem != "" {
		t.Fatal(p.problem)
	}
	if err := os.MkdirAll(filepath.Dir(p.path), 0o700); err != nil {
		t.Fatal(err)
	}
	staging := p.path + ".pending"
	if err := os.WriteFile(staging, []byte("interrupted"), 0o600); err != nil {
		t.Fatal(err)
	}
	key := capturePacingKey("parked")
	p.put(key, captureGroupPacing{Parked: true})
	p.publish()
	if p.hasProblems() || p.changed {
		t.Fatalf("publish failed: %q, overflow=%t", p.problem, p.overflow)
	}
	if _, err := os.Lstat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staging file still present: %v", err)
	}
	if record, problem := readCapturePacing(p.path); problem != "" || record == nil || !record.Groups[key].Parked {
		t.Fatalf("parked group did not round-trip: %q", problem)
	}

	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	p.put(key, captureGroupPacing{})
	p.publish()
	if p.problem != "pacing-unavailable" {
		t.Fatalf("publish over staging directory = %q", p.problem)
	}
	if _, problem := readCapturePacing(staging); problem != "pacing-invalid" {
		t.Fatalf("read staging directory = %q", problem)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(p.path, 0o640); err != nil {
			t.Fatal(err)
		}
		if _, problem := readCapturePacing(p.path); problem != "pacing-invalid" {
			t.Fatalf("read group-readable file = %q", problem)
		}
	}
}
