package main

import (
	"context"
	"os/exec"

	"github.com/witwave-ai/witself/internal/processtree"
)

// providerCommandContext prepares the start of a client's program that ends
// with ctx.
func providerCommandContext(ctx context.Context, runtimeCLI string, args ...string) *exec.Cmd {
	return processtree.CommandContext(ctx, runtimeCLI, args...)
}
