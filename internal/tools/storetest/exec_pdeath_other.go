//go:build !linux && !windows

package main

import "os/exec"

func protectWorker(_ *exec.Cmd) {}
