package pgstage

import "github.com/witwave-ai/witself/internal/localcell/trust"

// ArchiveName is the filename required by PackagePostgresql.
const ArchiveName = archiveName

// ReleaseComponent derives the PostgreSQL declaration from an inspected ZIP.
// The release supplies its core schema independently of stage measurements.
func ReleaseComponent(archive trust.Archive, entries []trust.InventoryEntry, schema trust.Schema) (trust.Component, error) {
	if !digestPattern.MatchString(archive.SHA256) {
		return trust.Component{}, errStageDigest
	}
	inv := runtimeInventory{Members: make([]mappedMember, 0, len(entries))}
	members := make(map[string]mappedMember, len(entries))
	var notices []string
	for _, entry := range entries {
		member, err := deriveStageMember(stageMember{
			Path: entry.Path, Source: "members/" + entry.Path,
			Mode: entry.Mode, Size: entry.Size, SHA256: entry.SHA256,
		})
		if err != nil || member.Entry != entry {
			return trust.Component{}, errStageMember
		}
		members[entry.Path] = member
		inv.Members = append(inv.Members, member)
		inv.Bytes += entry.Size
		if member.Role == noticeRole {
			notices = append(notices, entry.Path)
		}
	}
	if err := checkStageNotices(notices, members); err != nil {
		return trust.Component{}, err
	}
	// The ZIP contains the materialized files without an alias record.
	if err := validateInventory(inv, []materializedAlias{}); err != nil {
		return trust.Component{}, err
	}

	c := trust.Component{
		Role: pgRole, Version: sourceVersion, Archive: archive, Inventory: entries,
		DependsOn: []string{}, RequiredExtensions: []trust.Extension{}, Schema: schema,
		Ownership: trust.Ownership{PackageOwnedPaths: []string{}, PrivatePayloadPaths: []string{}},
		PostgreSQL: &trust.PostgreSQL{
			Major: 16, Version: sourceVersion, Distribution: distribution, Build: archive.SHA256[:12],
			RuntimeLibraries: []string{}, DataLayoutVersion: layoutVersion,
		},
	}
	for _, member := range inv.Members {
		c.Ownership.PrivatePayloadPaths = append(c.Ownership.PrivatePayloadPaths, member.Entry.Path)
		if member.Role == libraryRole {
			c.PostgreSQL.RuntimeLibraries = append(c.PostgreSQL.RuntimeLibraries, member.Entry.Path)
		}
	}
	return c, validateDeclaration(c, inv, schema)
}
