package privatezip

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestArchiveRoundTrip(t *testing.T) {
	golden := map[string]string{
		"service_host": "e9e24176d53a694fa2bb1994efbf7551" + "c3161900c35c6c50bf3afbf567544743",
		"server":       "657111bdd3d811f352e7301032b62778" + "9ba6fb3ffbee85adf8f8bad94bf8808b",
		"worker":       "ac4130d20f3bbf544332d334794117a5" + "c365dd5e211cc6a49788e399fecfc0a7",
		"postgresql":   "f3949d0d261fd457c322273dde12a9be" + "8a7db59ccf800d19f6e91f9fdd609710",
	}

	for _, role := range []string{"service_host", "server", "worker", "postgresql"} {
		t.Run(role, func(t *testing.T) {
			want := []Member{
				{Name: role + "/a-/other", Mode: 0644, Data: []byte("copy")},
				{Name: role + "/a/run", Mode: 0755, Data: []byte("alpha")},
				{Name: role + "/a/text", Mode: 0644, Data: []byte("copy")},
				{Name: role + "/empty", Mode: 0644},
				{Name: role + "/z/run", Mode: 0755, Data: []byte("omega")},
				{Name: role + "/é.txt", Mode: 0644, Data: []byte("accent")},
			}
			members := []Member{want[4], want[2], want[0], want[5], want[1], want[3]}
			reversed := slices.Clone(members)
			slices.Reverse(reversed)
			snapshot := cloneArchiveMembers(members)
			reversedSnapshot := cloneArchiveMembers(reversed)

			raw, err := Archive(role, members)
			if err != nil {
				t.Fatal("archive refused valid members")
			}
			if fmt.Sprintf("%x", sha256.Sum256(raw)) != golden[role] {
				t.Fatal("archive golden digest differs")
			}
			checkArchiveRecords(t, raw, want)
			checkArchiveInventory(t, raw, want)

			for _, input := range [][]Member{reversed, members, reversed} {
				again, err := Archive(role, input)
				if err != nil || !bytes.Equal(again, raw) {
					t.Fatal("archive changed with repeated or reordered input")
				}
			}
			if !reflect.DeepEqual(members, snapshot) || !reflect.DeepEqual(reversed, reversedSnapshot) {
				t.Fatal("archive changed the caller's members")
			}

			frozen := bytes.Clone(raw)
			first := members[0]
			members[0].Data[0] ^= 1
			members[0].Name = role + "/changed"
			if !bytes.Equal(raw, frozen) {
				t.Fatal("changing caller members changed the archive")
			}
			first.Data[0] ^= 1
			members[0] = first
			offset := bytes.Index(raw, members[0].Data)
			if offset < 0 {
				t.Fatal("archive payload was absent before the result edit")
			}
			raw[offset] ^= 1
			if !reflect.DeepEqual(members, snapshot) {
				t.Fatal("changing the archive changed caller members")
			}
		})
	}
}

func cloneArchiveMembers(members []Member) []Member {
	clone := slices.Clone(members)
	for i := range clone {
		clone[i].Data = bytes.Clone(clone[i].Data)
	}
	return clone
}

func takeZIPBytes(t *testing.T, raw []byte, offset *int, size int) []byte {
	t.Helper()
	if size > len(raw)-*offset {
		t.Fatal("archive ended inside a record")
	}
	record := raw[*offset : *offset+size]
	*offset += size
	return record
}

func checkArchiveRecords(t *testing.T, raw []byte, want []Member) {
	t.Helper()
	le := binary.LittleEndian
	offset := 0
	localOffsets := make([]int, len(want))
	flags := make([]uint16, len(want))
	for i, member := range want {
		localOffsets[i] = offset
		flags[i] = 8 // A data descriptor follows each stored body.
		if utf8.RuneCountInString(member.Name) != len(member.Name) {
			flags[i] |= 1 << 11
		}

		local := takeZIPBytes(t, raw, &offset, 30)
		if le.Uint32(local) != 0x04034b50 {
			t.Fatalf("local signature differs for member %d", i)
		}
		name := takeZIPBytes(t, raw, &offset, int(le.Uint16(local[26:])))
		if string(name) != member.Name {
			t.Fatalf("local path order differs for member %d", i)
		}
		if le.Uint16(local[4:]) != 20 || le.Uint16(local[6:]) != flags[i] ||
			le.Uint32(local[8:]) != 0 || le.Uint16(local[12:]) != 0 ||
			le.Uint32(local[14:]) != 0 || le.Uint32(local[18:]) != 0 || le.Uint32(local[22:]) != 0 ||
			le.Uint16(local[28:]) != 0 {
			t.Fatalf("local header fields differ for member %d", i)
		}
		if body := takeZIPBytes(t, raw, &offset, len(member.Data)); !bytes.Equal(body, member.Data) {
			t.Fatalf("stored payload differs for member %d", i)
		}
		descriptor := takeZIPBytes(t, raw, &offset, 16)
		if le.Uint32(descriptor) != 0x08074b50 || le.Uint32(descriptor[4:]) != crc32.ChecksumIEEE(member.Data) ||
			le.Uint32(descriptor[8:]) != uint32(len(member.Data)) || le.Uint32(descriptor[12:]) != uint32(len(member.Data)) {
			t.Fatalf("data descriptor differs for member %d", i)
		}
	}

	directoryOffset := offset
	for i, member := range want {
		central := takeZIPBytes(t, raw, &offset, 46)
		if le.Uint32(central) != 0x02014b50 {
			t.Fatalf("central signature differs for member %d", i)
		}
		name := takeZIPBytes(t, raw, &offset, int(le.Uint16(central[28:])))
		if string(name) != member.Name || le.Uint32(central[42:]) != uint32(localOffsets[i]) {
			t.Fatalf("central path order or offset differs for member %d", i)
		}
		if le.Uint16(central[4:]) != 0x0314 || le.Uint32(central[38:]) != (0100000|uint32(member.Mode))<<16 {
			t.Fatalf("central Unix mode differs for member %d", i)
		}
		if le.Uint16(central[6:]) != 20 || le.Uint16(central[8:]) != flags[i] ||
			le.Uint32(central[10:]) != 0 || le.Uint16(central[14:]) != 0 ||
			le.Uint32(central[16:]) != crc32.ChecksumIEEE(member.Data) ||
			le.Uint32(central[20:]) != uint32(len(member.Data)) || le.Uint32(central[24:]) != uint32(len(member.Data)) ||
			le.Uint32(central[30:]) != 0 || le.Uint32(central[34:]) != 0 {
			t.Fatalf("central header fields differ for member %d", i)
		}
	}
	directorySize := offset - directoryOffset
	end := takeZIPBytes(t, raw, &offset, 22)
	if le.Uint32(end) != 0x06054b50 || le.Uint32(end[4:]) != 0 ||
		le.Uint16(end[8:]) != uint16(len(want)) || le.Uint16(end[10:]) != uint16(len(want)) ||
		le.Uint32(end[12:]) != uint32(directorySize) || le.Uint32(end[16:]) != uint32(directoryOffset) ||
		le.Uint16(end[20:]) != 0 || offset != len(raw) {
		t.Fatal("archive end record or total length differs")
	}
}

func checkArchiveInventory(t *testing.T, raw []byte, want []Member) {
	t.Helper()
	const name = "fixture.zip"
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal("could not write fixture ZIP")
	}
	archive, inventory, err := trust.InspectArchive(t.Context(), path, "zip")
	if err != nil {
		t.Fatal("trust inspection refused the archive with an empty member")
	}
	wantArchive := trust.Archive{
		Name: name, Size: uint64(len(raw)), SHA256: fmt.Sprintf("%x", sha256.Sum256(raw)), Format: "zip",
	}
	if archive != wantArchive || len(inventory) != len(want) {
		t.Fatal("trust inspection archive metadata or inventory count differs")
	}
	for i, member := range want {
		wantEntry := trust.InventoryEntry{
			Path: member.Name, Size: uint64(len(member.Data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(member.Data)),
			Mode: fmt.Sprintf("%04o", member.Mode), Executable: member.Mode == 0755,
		}
		if inventory[i] != wantEntry {
			t.Fatalf("trust inventory metadata differs for member %d", i)
		}
	}
}

func TestArchiveRefuses(t *testing.T) {
	good := Member{Name: "server/bin/run", Mode: 0755, Data: []byte("good")}
	t.Run("role", func(t *testing.T) {
		for _, row := range []struct{ role, label string }{
			{"", "empty role"}, {"other", "unknown role"}, {"Server", "mixed-case role"},
			{"app", "app role"}, {"extension", "extension role"},
		} {
			member := Member{Name: row.role + "/bin/run", Mode: 0755, Data: []byte("fixture")}
			checkArchiveRefused(t, row.label, row.role, []Member{member})
		}
	})
	t.Run("worker_bare_role", func(t *testing.T) {
		checkArchiveRefused(t, "bare worker", "worker", []Member{{Name: "worker", Mode: 0755}})
	})
	t.Run("worker_longer_name", func(t *testing.T) {
		checkArchiveRefused(t, "longer worker prefix", "worker", []Member{{Name: "workerx/run", Mode: 0755}})
	})
	t.Run("path", func(t *testing.T) {
		for _, row := range []struct{ path, label string }{
			{"", "empty name"}, {"worker/bin/run", "foreign role path"}, {"serverx/bin/run", "literal prefix only"},
			{"Server/bin/run", "mixed-case prefix"}, {"server", "bare role path"}, {"server/", "empty suffix"},
			{"server/bin/", "directory path"}, {"server//run", "empty path component"}, {"/server/run", "absolute path"},
			{"server/../run", "parent traversal"}, {"server/./run", "dot component"}, {"server/bin\\run", "backslash"},
			{"server/bin:run", "colon"}, {"server/bin\x00run", "NUL"}, {"server/\xff", "invalid UTF-8"},
			{"server/e\u0301.txt", "non-NFC path"}, {"server/" + strings.Repeat("a", 1018), "overlength path"},
		} {
			bad := Member{Name: row.path, Mode: 0644, Data: []byte("bad")}
			checkArchiveRefused(t, row.label, "server", []Member{good, bad})
		}
	})
	t.Run("mode", func(t *testing.T) {
		for _, row := range []struct {
			mode  fs.FileMode
			label string
		}{
			{0, "zero mode"}, {0600, "private mode"}, {0777, "world-writable mode"},
			{fs.ModeDir | 0755, "directory mode"}, {fs.ModeSymlink | 0755, "symlink mode"},
			{fs.ModeNamedPipe | 0644, "pipe mode"}, {fs.ModeSocket | 0644, "socket mode"},
			{fs.ModeDevice | 0644, "device mode"}, {fs.ModeCharDevice | fs.ModeDevice | 0644, "character device mode"},
			{fs.ModeIrregular | 0644, "irregular mode"}, {fs.ModeSetuid | 0755, "setuid bit"},
			{fs.ModeSetgid | 0755, "setgid bit"}, {fs.ModeSticky | 0644, "sticky bit"},
			{fs.ModeAppend | 0644, "append-only bit"}, {fs.ModeExclusive | 0644, "exclusive-use bit"},
			{fs.ModeTemporary | 0644, "temporary bit"}, {fs.FileMode(1<<12) | 0644, "unassigned bit"},
		} {
			bad := Member{Name: "server/bin/other", Mode: row.mode, Data: []byte("other")}
			checkArchiveRefused(t, row.label, "server", []Member{bad, good})
		}
	})
	t.Run("duplicates", func(t *testing.T) {
		other := Member{Name: good.Name, Mode: 0644, Data: []byte("other")}
		checkArchiveRefused(t, "duplicate path in forward order", "server", []Member{good, other})
		checkArchiveRefused(t, "duplicate path in reverse order", "server", []Member{other, good})
	})
	t.Run("ancestors", func(t *testing.T) {
		ancestor := Member{Name: "server/bin", Mode: 0644}
		neighbor := Member{Name: "server/bin-extra", Mode: 0644}
		deep := Member{Name: "server/bin/nested/run", Mode: 0755}
		checkArchiveRefused(t, "ancestor before descendant", "server", []Member{ancestor, good})
		checkArchiveRefused(t, "descendant before ancestor", "server", []Member{good, ancestor})
		checkArchiveRefused(t, "nonadjacent ancestor before deep descendant", "server", []Member{ancestor, neighbor, deep})
		checkArchiveRefused(t, "nonadjacent deep descendant before ancestor", "server", []Member{deep, neighbor, ancestor})

		sibling := Member{Name: "server/bin/run-more", Mode: 0644}
		unrelated := Member{Name: "server/bin/runner/config", Mode: 0644}
		if raw, err := Archive("server", []Member{unrelated, sibling, good, neighbor}); err != nil || len(raw) == 0 {
			t.Fatal("archive refused siblings or unrelated literal prefixes")
		}
	})
	t.Run("count", func(t *testing.T) {
		checkArchiveRefused(t, "zero members", "server", nil)
		checkArchiveRefused(t, "4097 members", "server", archiveMembers(4097))
	})
}

func checkArchiveRefused(t *testing.T, label, role string, members []Member) {
	t.Helper()
	raw, err := Archive(role, members)
	if raw != nil || err == nil {
		t.Fatalf("archive accepted %s or returned partial bytes", label)
	}
	if err.Error() != "invalid private ZIP members" {
		t.Fatalf("archive did not give the fixed refusal for %s", label)
	}
}

func archiveMembers(count int) []Member {
	members := make([]Member, count)
	for i := range members {
		members[i] = Member{Name: fmt.Sprintf("server/bin/file-%04d", i), Mode: 0644, Data: []byte("x")}
	}
	return members
}

func TestArchiveBounds(t *testing.T) {
	t.Run("count", func(t *testing.T) {
		raw, err := Archive("server", archiveMembers(4096))
		if err != nil || len(raw) < 22 {
			t.Fatal("archive refused 4096 members")
		}
		end := raw[len(raw)-22:]
		if binary.LittleEndian.Uint16(end[8:]) != 4096 || binary.LittleEndian.Uint16(end[10:]) != 4096 {
			t.Fatal("archive did not encode 4096 members")
		}
		checkArchiveRefused(t, "one member beyond the limit", "server", archiveMembers(4097))
	})
	t.Run("names", func(t *testing.T) {
		member := Member{Name: "server/" + strings.Repeat("a", 1015) + "é", Mode: 0644, Data: []byte("x")}
		raw, err := Archive("server", []Member{member})
		if err != nil {
			t.Fatal("archive refused a 1024-byte name")
		}
		checkArchiveRecords(t, raw, []Member{member})
		member.Name += "a"
		checkArchiveRefused(t, "one byte beyond the name limit", "server", []Member{member})

		size := zipSize{archive: 22}
		checkZIPSizeRefused(t, "zero-length name", size, 0, 1)
		checkZIPSizeRefused(t, "oversized synthetic name", size, 1025, 1)
	})
	t.Run("bytes", func(t *testing.T) {
		multi := zipSize{archive: 22}
		if !multi.add(10, 0) || !multi.add(19, 3000) || !multi.add(40, 23) {
			t.Fatal("valid multi-member sizes refused")
		}
		if multi.archive != 3459 || multi.directory != 207 {
			t.Fatal("multi-member ZIP byte accounting differs")
		}

		const name = 10
		const limit = 2147483648
		const payload = limit - (22 + 30 + 16 + 46 + 2*name)
		size := zipSize{archive: 22}
		if !size.add(name, payload) || size.archive != limit {
			t.Fatal("exact archive byte ceiling refused or miscounted")
		}
		checkZIPSizeRefused(t, "one byte beyond the archive limit", zipSize{archive: 22}, name, payload+1)

		directory := zipSize{archive: 8<<20 - 1, directory: 8<<20 - 47}
		if !directory.add(1, 0) || directory.directory != 8<<20 {
			t.Fatal("exact central directory ceiling refused or miscounted")
		}
		checkZIPSizeRefused(t, "one byte beyond the directory limit", zipSize{archive: 8<<20 - 1, directory: 8<<20 - 47}, 2, 0)
	})
	t.Run("overflow", func(t *testing.T) {
		size := zipSize{archive: 22}
		checkZIPSizeRefused(t, "platform maximum payload", size, 10, math.MaxInt)
		checkZIPSizeRefused(t, "unsigned maximum payload", size, 10, math.MaxUint64)
		checkZIPSizeRefused(t, "payload plus overhead wrapping unsigned maximum", size, 10, math.MaxUint64-111)
		checkZIPSizeRefused(t, "unsigned maximum name", size, math.MaxUint64, 10)
	})
}

func checkZIPSizeRefused(t *testing.T, label string, size zipSize, name, payload uint64) {
	t.Helper()
	before := size
	if size.add(name, payload) {
		t.Fatalf("ZIP sizing accepted %s", label)
	}
	if size != before {
		t.Fatalf("ZIP sizing changed partial accounting for %s", label)
	}
}
