package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"runtime/debug"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/store"
	"github.com/witwave-ai/witself/tools/internal/componentbundle"
	"github.com/witwave-ai/witself/tools/internal/pgstage"
)

type setCommand struct {
	tool            *debug.BuildInfo
	readInputs      func(setOptions) (setInputs, bool)
	readProgram     func(string, trust.Archive, trust.InventoryEntry) ([]byte, bool)
	generationLimit uint64
}

func newSetCommand() setCommand {
	info, _ := debug.ReadBuildInfo()
	return setCommand{
		tool: info, readInputs: setOptions.readInputs, readProgram: readProgram,
		generationLimit: 1 << 30,
	}
}

func (cmd setCommand) run(args []string, stderr io.Writer, pub publisher) int {
	if where := cmd.assemble(context.Background(), args, pub); where != "" {
		_, _ = fmt.Fprintln(stderr, "component-release: set refused: "+where)
		return 1
	}
	return 0
}

type archiveInfo struct {
	Role          string `json:"role"`
	Name          string `json:"name"`
	Size          uint64 `json:"size"`
	SHA256        string `json:"sha256"`
	Files         int    `json:"files"`
	UnpackedBytes uint64 `json:"unpacked_bytes"`
}

type setInfo struct {
	Size                        int           `json:"size"`
	SHA256                      string        `json:"sha256"`
	RemainingBytes              int           `json:"remaining_bytes"`
	Archives                    []archiveInfo `json:"archives"`
	UnpackedBytes               uint64        `json:"unpacked_bytes"`
	TwoGenerationRemainingBytes uint64        `json:"two_generation_remaining_bytes"`
	ChecksumsSize               int           `json:"checksums_size"`
	ChecksumsSHA256             string        `json:"checksums_sha256"`
	DelegationSHA256            string        `json:"delegation_sha256"`
	ReleaseTag                  string        `json:"release_tag"`
	Commit                      string        `json:"commit"`
	SchemaTarget                uint64        `json:"schema_target"`
	GoVersion                   string        `json:"go_version"`
	VCSRevision                 string        `json:"vcs_revision"`
}

func (cmd setCommand) assemble(ctx context.Context, args []string, pub publisher) string {
	o, ok := parseSetArgs(args)
	if !ok || !toolMatches(cmd.tool, o.commit) {
		return "arguments"
	}
	in, ok := cmd.readInputs(o)
	if !ok {
		return "input"
	}
	authority, err := trust.ParseDelegation(in.delegation)
	if err != nil || o.issued < authority.IssuedAt || o.expires > authority.ExpiresAt {
		return "authority"
	}
	target := uint64(store.SchemaVersion())
	schema := trust.Schema{Target: target, AcceptedMin: target, AcceptedMax: target}
	info := setInfo{
		ChecksumsSize: len(in.checksums), ChecksumsSHA256: digest(in.checksums), DelegationSHA256: digest(in.delegation),
		ReleaseTag: o.tag, Commit: o.commit, SchemaTarget: target,
	}
	if cmd.tool != nil {
		info.GoVersion = cmd.tool.GoVersion
		info.VCSRevision = buildRecord(cmd.tool).VCSRevision
	}
	platform := trust.Platform{OS: "linux", Arch: "amd64", MinOS: "linux", GlibcFloor: "2.35"}
	var inputs []componentbundle.ArchiveInput
	sums := map[string]string{filepath.Base(o.sbom): digest(in.sbom), filepath.Base(o.license): digest(in.license)}
	for i, path := range o.archives {
		c, where := o.inspectComponent(ctx, i, schema)
		if where != "" {
			return where
		}
		platform.Components = append(platform.Components, c)
		inputs = append(inputs, componentbundle.ArchiveInput{Role: c.Role, Path: path})
		sums[c.Archive.Name] = c.Archive.SHA256
		info.addArchive(c)
	}
	if !cmd.fitsTwoGenerations(info.UnpackedBytes) {
		return "document"
	}
	if !checkSums(o.checksums, in.checksums, sums) {
		return "checksums"
	}
	for i, p := range setPrograms {
		c := platform.Components[i]
		data, ok := cmd.readProgram(o.archives[i], c.Archive, c.Inventory[0])
		if !ok {
			return "archive"
		}
		if !p.programMatches(data, c.Inventory[0], o) {
			return "program"
		}
	}

	doc := trust.ComponentSet{
		FormatVersion: 1, Critical: []string{}, Kind: "component_set", Channel: "stable",
		RootSequence: authority.RootSequence, DelegationSequence: authority.DelegationSequence,
		ReleaseSequence: o.sequence, ReleaseTag: o.tag, IssuedAt: o.issued, ExpiresAt: o.expires,
		Source:     trust.Source{Repository: "https://github.com/witwave-ai/witself", Commit: o.commit},
		Provenance: trust.Provenance{ChecksumsSHA256: info.ChecksumsSHA256, SigstoreBundle: checksumsName + ".sigstore.json"},
		License:    filepath.Base(o.license), SBOM: filepath.Base(o.sbom),
		Rollback: trust.Rollback{AllowedTargets: []uint64{}}, Platforms: []trust.Platform{platform},
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return "document"
	}
	if where := checkDocument(ctx, raw, inputs); where != "" {
		return where
	}
	info.Size, info.SHA256 = len(raw), digest(raw)
	info.RemainingBytes = trust.MaxComponentSetBytes - len(raw)
	info.TwoGenerationRemainingBytes = 2 * (cmd.generationLimit - info.UnpackedBytes)
	record, err := json.MarshalIndent(info, "", "  ")
	if err != nil || !pub.publishPair(o.out, raw, append(record, '\n'), func(path string) bool {
		return scratchMatches(path, raw)
	}) {
		return "output"
	}
	return ""
}

var setPrograms = [...]product{products["set-app"], products["service-host"], products["server"], products["worker"]}

func (o setOptions) inspectComponent(ctx context.Context, i int, schema trust.Schema) (trust.Component, string) {
	name, format := pgstage.ArchiveName, "zip"
	if i < len(setPrograms) {
		p := setPrograms[i]
		name, format = p.prefix+o.tag[1:]+"_linux_amd64."+p.format, p.format
	}
	archive, entries, err := trust.InspectArchive(ctx, o.archives[i], format)
	if err != nil || archive.Name != name {
		return trust.Component{}, "archive"
	}
	if i == len(setPrograms) {
		c, err := pgstage.ReleaseComponent(archive, entries, schema)
		if err != nil {
			return trust.Component{}, "postgresql"
		}
		return c, ""
	}
	p := setPrograms[i]
	role, member := p.role, p.role+"/"+p.program
	ownership := trust.Ownership{PackageOwnedPaths: []string{}, PrivatePayloadPaths: []string{member}}
	if p.role == "" {
		role, member = "app", p.program
		ownership = trust.Ownership{PackageOwnedPaths: []string{member}, PrivatePayloadPaths: []string{}}
	}
	if len(entries) != 1 || entries[0].Path != member || entries[0].Mode != "0755" {
		return trust.Component{}, "archive"
	}
	return trust.Component{
		Role: role, Version: o.tag[1:], Archive: archive, Inventory: entries, Schema: schema,
		DependsOn: []string{}, RequiredExtensions: []trust.Extension{}, Ownership: ownership,
	}, ""
}

func (info *setInfo) addArchive(c trust.Component) {
	a := c.Archive
	row := archiveInfo{Role: c.Role, Name: a.Name, Size: a.Size, SHA256: a.SHA256, Files: len(c.Inventory)}
	for _, entry := range c.Inventory {
		row.UnpackedBytes += entry.Size
	}
	info.UnpackedBytes += row.UnpackedBytes
	info.Archives = append(info.Archives, row)
}

func (cmd setCommand) fitsTwoGenerations(total uint64) bool {
	return total <= cmd.generationLimit
}

func checkDocument(ctx context.Context, raw []byte, inputs []componentbundle.ArchiveInput) string {
	if _, err := trust.ParseComponentSet(raw); err != nil {
		return "document"
	}
	var rebuilt bytes.Buffer
	if err := componentbundle.Rebuild(ctx, raw, "linux/amd64", inputs, &rebuilt); err != nil {
		return "archive"
	}
	return compareDocument(raw, rebuilt.Bytes())
}

func compareDocument(raw, rebuilt []byte) string {
	if !bytes.Equal(raw, rebuilt) {
		return "document"
	}
	return ""
}
