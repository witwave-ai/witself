package pgstage

import (
	"errors"
	"slices"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	pgRole        = "postgresql"
	distribution  = "postgresql-source"
	archiveName   = "postgresql-" + sourceVersion + "-linux-amd64.zip"
	schemaTarget  = 101
	layoutVersion = 1
)

func schemaFor(target uint64) (trust.Schema, error) {
	if target != schemaTarget {
		return trust.Schema{}, errors.New("release schema target mismatch")
	}
	return trust.Schema{Target: target, AcceptedMin: target, AcceptedMax: target}, nil
}

func declaredComponent(inv runtimeInventory, archive trust.Archive, target uint64) (trust.Component, error) {
	schema, err := schemaFor(target)
	if err != nil {
		return trust.Component{}, err
	}
	if !digestPattern.MatchString(archive.SHA256) {
		return trust.Component{}, errors.New("archive digest width or format")
	}
	c := trust.Component{
		Role:      pgRole,
		Version:   sourceVersion,
		Archive:   archive,
		Inventory: make([]trust.InventoryEntry, 0, len(inv.Members)),
		DependsOn: []string{},
		PostgreSQL: &trust.PostgreSQL{
			Major:             16,
			Version:           sourceVersion,
			Distribution:      distribution,
			Build:             archive.SHA256[:12],
			RuntimeLibraries:  []string{},
			DataLayoutVersion: layoutVersion,
		},
		RequiredExtensions: []trust.Extension{},
		Schema:             schema,
		Ownership: trust.Ownership{
			PackageOwnedPaths:   []string{},
			PrivatePayloadPaths: make([]string, 0, len(inv.Members)),
		},
	}
	for _, member := range inv.ordered() {
		c.Inventory = append(c.Inventory, member.Entry)
		c.Ownership.PrivatePayloadPaths = append(c.Ownership.PrivatePayloadPaths, member.Entry.Path)
		if member.Role == libraryRole {
			c.PostgreSQL.RuntimeLibraries = append(c.PostgreSQL.RuntimeLibraries, member.Entry.Path)
		}
	}
	return c, validateDeclaration(c, inv, schema)
}

func validateDeclaration(c trust.Component, inv runtimeInventory, schema trust.Schema) error {
	if c.Role != pgRole {
		return errors.New("component role mismatch")
	}
	pg := c.PostgreSQL
	if c.Version != sourceVersion || pg == nil || pg.Version != sourceVersion || pg.Major != 16 ||
		pg.Distribution != distribution || pg.DataLayoutVersion != layoutVersion {
		return errors.New("PostgreSQL release mismatch")
	}
	a := c.Archive
	if a.Name != archiveName || a.Format != "zip" || !digestPattern.MatchString(a.SHA256) ||
		pg.Build != a.SHA256[:12] {
		return errors.New("component archive fields mismatch")
	}
	if c.Schema != schema {
		return errors.New("component schema mismatch")
	}
	if len(c.DependsOn) != 0 || len(c.RequiredExtensions) != 0 || len(c.Ownership.PackageOwnedPaths) != 0 {
		return errors.New("unexpected dependency, extension, or package path")
	}
	expected := inv.ordered()
	if len(c.Inventory) != len(expected) {
		return errors.New("component inventory disagreement")
	}
	if len(c.Ownership.PrivatePayloadPaths) != len(expected) {
		return errors.New("ownership coverage mismatch")
	}
	libraries := make([]string, 0, len(pg.RuntimeLibraries))
	for i, member := range expected {
		if c.Inventory[i] != member.Entry {
			return errors.New("component inventory disagreement")
		}
		if c.Ownership.PrivatePayloadPaths[i] != member.Entry.Path {
			return errors.New("ownership coverage mismatch")
		}
		if member.Role == libraryRole {
			libraries = append(libraries, member.Entry.Path)
		}
	}
	if !slices.Equal(libraries, pg.RuntimeLibraries) {
		return errors.New("runtime library equality mismatch")
	}
	if c.Inventory == nil || c.DependsOn == nil || c.RequiredExtensions == nil || pg.RuntimeLibraries == nil ||
		c.Ownership.PackageOwnedPaths == nil || c.Ownership.PrivatePayloadPaths == nil {
		return errors.New("nil field would encode as null")
	}
	if err := trust.ValidateComponent(c); err != nil {
		return errors.New("trust component rejected")
	}
	return nil
}

func validatePlatformDraft(platforms []trust.Platform, inv runtimeInventory, target uint64) error {
	if len(platforms) != 1 {
		return errors.New("component platform count mismatch")
	}
	p := platforms[0]
	if p.OS != "linux" || p.Arch != "amd64" || strings.TrimSpace(p.MinOS) == "" ||
		p.GlibcFloor != "2.35" || len(p.Components) != 1 {
		return errors.New("component platform mismatch")
	}
	schema, err := schemaFor(target)
	if err != nil {
		return err
	}
	return validateDeclaration(p.Components[0], inv, schema)
}

func validateWriterIndependentCaps(inv runtimeInventory, bytes uint64) error {
	if bytes == 0 || bytes > trust.MaxArchiveBytes {
		return errors.New("declared archive byte cap")
	}
	total, err := memberBytes(inv.Members)
	if err != nil {
		return err
	}
	if inv.Bytes != total || total > bytes {
		return errors.New("declared byte disagreement")
	}
	return nil
}
