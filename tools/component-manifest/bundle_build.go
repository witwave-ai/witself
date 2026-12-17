package main

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/componentbundle"
)

type bundleArchiveInput struct {
	role string
	path string
}

func fixtureRebuild(args []string, out io.Writer) error {
	f := flags("fixture-rebuild")
	var recipes, targets, archives repeated
	f.Var(&recipes, "recipe", "reviewed unsigned component set")
	f.Var(&targets, "target", "os/arch")
	f.Var(&archives, "archive", "role=path")
	if f.Parse(args) != nil || f.NArg() != 0 || len(recipes) != 1 || recipes[0] == "" ||
		len(targets) != 1 || targets[0] == "" {
		return errors.New("invalid_arguments")
	}
	inputs := make([]bundleArchiveInput, 0, len(archives))
	for _, archive := range archives {
		role, path, ok := strings.Cut(archive, "=")
		if !ok || role == "" || path == "" {
			return errors.New("invalid_arguments")
		}
		inputs = append(inputs, bundleArchiveInput{role, path})
	}
	if !bundleRegularFile(recipes[0]) {
		return errors.New("input_unavailable")
	}
	raw, err := readBounded(recipes[0], trust.MaxComponentSetBytes)
	if err != nil {
		return err
	}
	return rebuildBundle(context.Background(), raw, targets[0], inputs, out)
}

func rebuildBundle(ctx context.Context, raw []byte, target string, inputs []bundleArchiveInput, out io.Writer) error {
	archives := make([]componentbundle.ArchiveInput, len(inputs))
	for i, input := range inputs {
		archives[i] = componentbundle.ArchiveInput{Role: input.role, Path: input.path}
	}
	return componentbundle.Rebuild(ctx, raw, target, archives, out)
}

func bundleRegularFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}
