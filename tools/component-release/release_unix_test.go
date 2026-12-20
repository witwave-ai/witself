//go:build unix

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestReleaseFIFO(t *testing.T) {
	for _, c := range cases {
		t.Run(c.command, func(t *testing.T) {
			program := buildProgram(t, mainPrefix+c.program, "linux", "amd64")
			for index, kind := range map[int]string{2: "program", 6: "channel"} {
				if index == 6 && c.command != "set-app" {
					continue
				}
				t.Run(kind, func(t *testing.T) {
					args := c.setup(t, program)
					commandFileCheck(t, os.Remove(args[index]))
					commandFileCheck(t, syscall.Mkfifo(args[index], 0600))
					assertRefusal(t, args)
				})
			}
		})
	}
}

func TestReleaseUmask(t *testing.T) {
	c := cases[0]
	program := buildProgram(t, mainPrefix+c.program, "linux", "amd64")
	args := c.setup(t, program)
	old := syscall.Umask(0077)
	defer syscall.Umask(old)
	var stderr bytes.Buffer
	if run(args, &stderr) != 0 || stderr.Len() != 0 {
		t.Fatal("release under restrictive umask refused")
	}
	for _, path := range []string{args[2], args[4], args[4] + ".info.json"} {
		info, err := os.Stat(path)
		if err != nil || info.Mode() != 0644 {
			t.Fatal("permissions differ under restrictive umask")
		}
	}
	c.checkOutput(t, filepath.Dir(args[2]), program)
}
