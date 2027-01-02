package localcell

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type fileIdentityCount struct {
	calls, pins int
}

var fileIdentityExpected = map[string]fileIdentityCount{
	"checkpoint_journal_binding_windows.go": {1, 0}, // reader and flush descriptor are both statted by handle

	"checkpoint_journal_binding_unix.go": {3, 0}, // repair and barrier name bindings, plus the reader-to-barrier file identity.
	"checkpoint_root.go":                 {2, 0},
	"drill_copy_linux.go":                {1, 0},
	drillSequenceFile:                    {0, 0},
	"drill_reserve.go":                   {1, 0}, // drillReserveSame: the open handle's stat against the caller's (drillReserveRoot: Root.Stat, by handle; the boundary bind: recovery/ read at the comparison itself, as drill_root.go's)
	"drill_root.go":                      {2, 0},
	"files.go":                           {1, 0}, // the torn-tail truncate: both sides are handle stats
	"files_other.go":                     {1, 0}, // Portable endpoint-record fixture compares a retained descriptor stat with the current Unix inode.
	"installer_principal_credentials.go": {3, 1},
	"lockfile/lock_unix.go":              {3, 0}, // Unix only, so no lazy Windows pathname resolution. The owner check classified all three comparisons.
	"process_linux.go":                   {1, 0}, // Linux only, so no lazy Windows resolution: the folder a process works in against this cell's pg.
	"removal_retention.go":               {1, 0}, // the retained-cleanup sync: both sides are handle stats
	"service_launchd.go":                 {4, 0},
	"service_systemd_adapter.go":         {1, 0},
	"service_windows_task.go":            {5, 1},
	"trust/activation.go":                {1, 0},
	"trust/activation_unix.go":           {1, 0},
	"trust/channel_windows.go":           {4, 0},
	"trust/extract.go":                   {2, 0},  // The inventory file open, shared by every system: each name is observed in the confined root before and after the handle.
	"trust/installation_hold_linux.go":   {1, 0},  // Confirms the marker opened for flock is the named private inode.
	"trust/installation_unix.go":         {2, 0},  // Linux and Darwin compare the held root and its held parent with their current names.
	"trust/managed_publication_unix.go":  {14, 0}, // Unix-only. The switches bind the old inode after the final sample and the readbacks bind the replacement inode.
	"trust/path_windows.go":              {2, 0},
	"trust/private_record_unix.go":       {5, 0},
	"trust/removal_unix.go":              {1, 0}, // Linux and Darwin compare the removal Root handle with the held installation directory.
	"trust/set_directory.go":             {3, 1}, // Pin the initial pathname before opening the document.
	"trust/update_session_linux.go":      {2, 0}, // Linux binds the settled name to the synced file and the publication root to the held installation root.
	"trust/writer_session_unix.go":       {1, 0}, // Linux and Darwin compare the open marker with its current name.
	"update_cold_linux.go":               {1, 0}, // Linux compares run directory identities before and after reading launch records.
	"update_hold_linux.go":               {4, 0}, // Linux compares the pinned directories during partial acquisition and revalidation, and each lock against its before-open and current name.
	"update_land_linux.go":               {1, 0}, // Linux compares two open directory handles for parent and moved-tree continuity.
	"update_log.go":                      {6, 0}, // Linux journal file and directory checks for admission, settlement and closure.
	"update_manifest_linux.go":           {2, 0}, // Linux binds both published database names to the landing proof.
	"update_postgres_linux.go":           {1, 0}, // Linux compares held directories with the descriptors reopened without following links.
	"update_reap.go":                     {6, 0}, // Linux pins the paged listing and rechecks the updates parent, tickets and operation directories before removals.
	"update_record.go":                   {2, 1},
	"update_writer.go":                   {2, 0}, // Compare the first read's descriptor with the flush descriptor, then the flush descriptor with the journal name.
}

type fileIdentitySite struct {
	file, receiver, function, variable string
}

var fileIdentitySites = []fileIdentitySite{
	{"installer_principal_credentials.go", "*Cell", "credentialPassword", "before"},
	{"update_record.go", "*Cell", "appendUpdateJournalEntry", "info"},
	{"service_windows_task.go", "", "readWindowsTaskRecord", "before"},
	{"trust/set_directory.go", "", "readTrustInput", "info"},
}

type fileIdentityProblem struct {
	file, check, detail string
}

const fileIdentityInventoryGuidance = "A pathname FileInfo is resolved lazily on Windows; a comparison whose pathname side can be replaced before it is first used must be pinned by a checked self-comparison before the open; update the table only after the new call has been classified."

// Both checks below operate only on supplied bytes. Parsing every selected file
// deliberately ignores build constraints, including foreign-platform sources.
func fileIdentityInventory(sources map[string][]byte, expected map[string]fileIdentityCount) (map[string]fileIdentityCount, []fileIdentityProblem) {
	var parses sourceParses
	defer parses.close()
	measured := make(map[string]fileIdentityCount)
	var problems []fileIdentityProblem
	for _, name := range fileIdentitySourceNames(sources) {
		file, imports, problem := parses.fileIdentityParse(name, sources[name])
		if problem != nil {
			problems = append(problems, *problem)
			continue
		}
		var count fileIdentityCount
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || !fileIdentityPackageCall(call, imports["os"], "SameFile") {
				return true
			}
			count.calls++
			if len(call.Args) == 2 {
				left, leftOK := call.Args[0].(*ast.Ident)
				right, rightOK := call.Args[1].(*ast.Ident)
				if leftOK && rightOK && left.Name == right.Name {
					count.pins++
				}
			}
			return true
		})
		if count.calls != 0 || name == drillSequenceFile {
			measured[name] = count
		}
	}
	names := make(map[string]bool)
	for name := range measured {
		names[name] = true
	}
	for name := range expected {
		names[name] = true
	}
	var ordered []string
	for name := range names {
		ordered = append(ordered, name)
	}
	sort.Strings(ordered)
	for _, name := range ordered {
		got, gotOK := measured[name]
		want, wantOK := expected[name]
		if !gotOK || !wantOK || got != want {
			problems = append(problems, fileIdentityProblem{name, "inventory",
				fmt.Sprintf("got calls/self-pins %d/%d, expected %d/%d; %s", got.calls, got.pins, want.calls, want.pins, fileIdentityInventoryGuidance)})
		}
	}
	return measured, problems
}

func fileIdentityPinnedSites(sources map[string][]byte, sites []fileIdentitySite) []fileIdentityProblem {
	var parses sourceParses
	defer parses.close()
	var problems []fileIdentityProblem
	for _, site := range sites {
		problem := func(rule, detail string) {
			problems = append(problems, fileIdentityProblem{site.file, rule, site.function + ": " + detail})
		}
		source, ok := sources[site.file]
		if !ok {
			problem("site", "registered source is absent")
			continue
		}
		file, imports, parseProblem := parses.fileIdentityParse(site.file, source)
		if parseProblem != nil {
			problems = append(problems, *parseProblem)
			continue
		}
		var functions []*ast.FuncDecl
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if ok && function.Name.Name == site.function && fileIdentityReceiver(function) == site.receiver {
				functions = append(functions, function)
			}
		}
		if len(functions) != 1 || functions[0].Body == nil {
			problem("site", "expected exactly one registered function body")
			continue
		}
		body := functions[0].Body
		var inspections []*ast.AssignStmt
		var calls, pins []*ast.CallExpr
		var conditions []*ast.IfStmt
		ast.Inspect(body, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.AssignStmt:
				for index, left := range node.Lhs {
					if !fileIdentityIdentifier(left, site.variable) {
						continue
					}
					// A single multi-result Lstat call assigns FileInfo to the
					// first identifier; the other result is its error.
					if index < len(node.Rhs) {
						call, ok := node.Rhs[index].(*ast.CallExpr)
						if ok && fileIdentityPackageCall(call, imports["os"], "Lstat") {
							inspections = append(inspections, node)
						}
					}
				}
			case *ast.CallExpr:
				calls = append(calls, node)
				if fileIdentityPackageCall(node, imports["os"], "SameFile") && fileIdentitySelfPin(node, site.variable) {
					pins = append(pins, node)
				}
			case *ast.IfStmt:
				conditions = append(conditions, node)
			}
			return true
		})
		if len(inspections) != 1 {
			problem("R1", "expected exactly one Lstat assignment to the registered variable")
		}
		if len(pins) != 1 || len(inspections) == 1 && pins[0].Pos() <= inspections[0].End() {
			problem("R2", "expected exactly one self-pin after the Lstat assignment")
		}
		if len(pins) != 1 {
			continue
		}
		pin := pins[0]
		guarded := false
		for _, condition := range conditions {
			statements := condition.Body.List
			if len(statements) == 0 {
				continue
			}
			_, returns := statements[len(statements)-1].(*ast.ReturnStmt)
			if returns && fileIdentityReturningPin(condition.Cond, pin) {
				guarded = true
			}
		}
		if !guarded {
			problem("R3", "self-pin must be negated as a whole condition or top-level OR operand in an if ending in return")
		}
		intervening, beforePin, afterPin := false, false, false
		for _, call := range calls {
			if len(inspections) == 1 && call.Pos() >= inspections[0].End() && call.Pos() < pin.Pos() &&
				!fileIdentityPackageCall(call, imports["errors"], "Is") {
				intervening = true
			}
			if call == pin || !fileIdentityPackageCall(call, imports["os"], "SameFile") || !fileIdentityMentions(call.Args, site.variable) {
				continue
			}
			if call.Pos() < pin.Pos() {
				beforePin = true
			}
			if call.Pos() > pin.Pos() && len(call.Args) == 2 && !fileIdentitySelfPin(call, site.variable) {
				afterPin = true
			}
		}
		if intervening {
			problem("R4", "only errors.Is may be called between the Lstat assignment and the self-pin")
		}
		if beforePin || !afterPin {
			problem("R5", "identity comparisons must follow the self-pin and include a different operand")
		}
	}
	return problems
}

func (parses *sourceParses) fileIdentityParse(name string, source []byte) (*ast.File, map[string]string, *fileIdentityProblem) {
	file, err := parses.parse(name, string(source), 0)
	if err != nil {
		return nil, nil, &fileIdentityProblem{name, "parse", "cannot parse source"}
	}
	imports := make(map[string]string)
	for _, imported := range file.Imports {
		path, err := strconv.Unquote(imported.Path.Value)
		if err != nil {
			return nil, nil, &fileIdentityProblem{name, "parse", "cannot parse import path"}
		}
		if path != "os" && path != "errors" {
			continue
		}
		local := path
		if imported.Name != nil {
			local = imported.Name.Name
		}
		if path == "os" && local == "." {
			return nil, nil, &fileIdentityProblem{name, "inventory", "dot import of os is forbidden"}
		}
		if local != "." && local != "_" {
			imports[path] = local
		}
	}
	return file, imports, nil
}

func fileIdentityPackageCall(call *ast.CallExpr, imported, name string) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	return ok && imported != "" && selector.Sel.Name == name && fileIdentityIdentifier(selector.X, imported)
}

func fileIdentityIdentifier(expression ast.Expr, name string) bool {
	identifier, ok := expression.(*ast.Ident)
	return ok && identifier.Name == name
}

func fileIdentitySelfPin(call *ast.CallExpr, variable string) bool {
	return len(call.Args) == 2 && fileIdentityIdentifier(call.Args[0], variable) && fileIdentityIdentifier(call.Args[1], variable)
}

func fileIdentityMentions(expressions []ast.Expr, variable string) bool {
	found := false
	for _, expression := range expressions {
		ast.Inspect(expression, func(node ast.Node) bool {
			if identifier, ok := node.(*ast.Ident); ok && identifier.Name == variable {
				found = true
			}
			return true
		})
	}
	return found
}

func fileIdentityReceiver(function *ast.FuncDecl) string {
	if function.Recv == nil || len(function.Recv.List) != 1 {
		return ""
	}
	expression := function.Recv.List[0].Type
	prefix := ""
	if pointer, ok := expression.(*ast.StarExpr); ok {
		prefix = "*"
		expression = pointer.X
	}
	if identifier, ok := expression.(*ast.Ident); ok {
		return prefix + identifier.Name
	}
	return "?"
}

func fileIdentityReturningPin(expression ast.Expr, pin *ast.CallExpr) bool {
	switch expression := expression.(type) {
	case *ast.ParenExpr:
		return fileIdentityReturningPin(expression.X, pin)
	case *ast.BinaryExpr:
		return expression.Op == token.LOR &&
			(fileIdentityReturningPin(expression.X, pin) || fileIdentityReturningPin(expression.Y, pin))
	case *ast.UnaryExpr:
		operand := expression.X
		for {
			parenthesized, ok := operand.(*ast.ParenExpr)
			if !ok {
				break
			}
			operand = parenthesized.X
		}
		return expression.Op == token.NOT && operand == pin
	default:
		return false
	}
}

func fileIdentitySourcePath(name string) bool {
	if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
		return false
	}
	parts := strings.Split(name, "/")
	for _, directory := range parts[:len(parts)-1] {
		if directory == "testdata" || strings.HasPrefix(directory, ".") {
			return false
		}
	}
	return true
}

func fileIdentitySourceNames(sources map[string][]byte) []string {
	var names []string
	for name := range sources {
		if fileIdentitySourcePath(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func fileIdentityReadSources(t *testing.T) map[string][]byte {
	t.Helper()
	sources := make(map[string][]byte)
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("cannot walk source path %s", filepath.ToSlash(path))
		}
		if entry.IsDir() {
			if path != "." && (entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		name := filepath.ToSlash(path)
		if !fileIdentitySourcePath(name) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("cannot read source path %s", name)
		}
		sources[name] = data
		retainSource(name, string(data))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return sources
}

// Both observations belong to held descriptors, with the rejected file
// closed in the refusal branch and the anchor live through the comparison.
const drillCopyAnchorIdentity = `anchor := os.NewFile(uintptr(fd), "drill copy anchor")
		defer func() { _ = anchor.Close() }()
		a, err := anchor.Stat()`
const drillCopyOpenedIdentity = `f := os.NewFile(uintptr(next), "drill copy file")
		b, err := f.Stat()
		if err != nil || !os.SameFile(a, b) || b.Mode().Perm()&0o077 != 0 {
			_ = f.Close()
			return unix.EINVAL
		}
		opened = f`

func drillCopyIdentityPinned(source []byte) bool {
	lf := strings.ReplaceAll(string(source), "\r\n", "\n")
	return strings.Count(lf, drillCopyAnchorIdentity) == 1 && strings.Count(lf, drillCopyOpenedIdentity) == 1 &&
		strings.Count(lf, "anchor.Close()") == 1 && strings.Count(lf, "f.Close()") == 1 &&
		strings.Index(lf, drillCopyAnchorIdentity) < strings.Index(lf, drillCopyOpenedIdentity)
}

const drillCopyLiveRecord = "matched = drillReserveSame(staged, info, err)\n\t}\n\twriterClose := staged.Close()"

func drillCopyRecordLive(source []byte) bool {
	lf := strings.ReplaceAll(string(source), "\r\n", "\n")
	return strings.Count(lf, drillCopyLiveRecord) == 1 && strings.Count(lf, "staged.Close()") == 2
}

const updateHostReadFile = "trust/update_host_linux.go"
const updateHostViewRelease = "defer func() { _ = view.release() }()"

// The view owns the root and marker descriptors through the first read and
// both scoped steps. Its release is deferred before the first read.
func updateHostViewLive(source []byte) bool {
	lf := strings.ReplaceAll(string(source), "\r\n", "\n")
	last := -1
	for _, boundary := range []string{
		"view, err := openInstallationView(root, os.Lstat)",
		updateHostViewRelease,
		"readUpdateTrust(ctx, view, check)",
		"return work(observation, revalidate, settle)",
	} {
		at := strings.Index(lf, boundary)
		if strings.Count(lf, boundary) != 1 || at <= last {
			return false
		}
		last = at
	}
	return strings.Count(lf, "view.release()") == 1
}

var drillProfileLiveOrder = []struct{ proof, cleanup, early string }{
	{"drillCopySameName(ctx, s.drill, name, writer)", "defer func() {\n\t\tif staged == nil {\n\t\t\t_ = drillConfigClose(writer)", "writer.Close()"},
	{"drillReserveSame(staged, info, err)", "defer func() {\n\t\tfor _, f := range [...]*os.File{published, staged, ident, hba} {", "staged.Close()"},
}

func drillProfileLive(source string, row int) bool {
	lf := strings.ReplaceAll(source, "\r\n", "\n")
	pin := drillProfileLiveOrder[row]
	return strings.Count(lf, pin.proof) == 1 && strings.Count(lf, pin.cleanup) == 1 &&
		!strings.Contains(lf, pin.early) && strings.Index(lf, pin.cleanup) < strings.Index(lf, pin.proof)
}

func TestFileIdentitySourceContractDrillProfile(t *testing.T) {
	lf := strings.ReplaceAll(admissionReadSources(t)[drillPublishFile], "\r\n", "\n")
	for i, pin := range drillProfileLiveOrder {
		from := "if !" + pin.proof
		drillAssert(t, strings.Count(lf, from) == 1, "profile live-order mutation site changed")
		mutant := strings.Replace(lf, from, "_ = "+pin.early+"\n\t"+from, 1)
		for _, ending := range []string{"\n", "\r\n"} {
			drillAssert(t, drillProfileLive(strings.ReplaceAll(lf, "\n", ending), i), "profile lost the proof before the deferred close")
			drillAssert(t, !drillProfileLive(strings.ReplaceAll(mutant, "\n", ending), i), "profile accepted an early identity close")
		}
	}
}

func TestFileIdentitySourceContract(t *testing.T) {
	sources := fileIdentityReadSources(t)
	if !updateHostViewLive(sources[updateHostReadFile]) {
		t.Error("update host must retain the root and marker handles through the callback")
	}
	if !drillCopyRecordLive(sources[drillCopyRecordFile]) {
		t.Error("drill publication must compare identity while the staged writer is live")
	}
	if !drillCopyIdentityPinned(sources["drill_copy_linux.go"]) {
		t.Error("drill copy identity must compare two live descriptor observations")
	}
	const live = `info, err := root.Stat(".")
	matched := drillReserveSame(named, info, err)
	return named.Close() == nil && matched && ctx.Err() == nil`
	if strings.Count(strings.ReplaceAll(string(sources[drillAdmissionFile]), "\r\n", "\n"), live) != 1 {
		t.Error("drill admission must compare two live roots before closing the named handle")
	}
	t.Run("update_process_image", func(t *testing.T) {
		const match = `identity == p.Identity && unix.Stat(exe, &image) == nil &&
			uint64(image.Dev) == child.Dev && image.Ino == child.Ino`
		source := strings.ReplaceAll(string(sources["update_process_linux.go"]), "\r\n", "\n")
		if strings.Count(source, match) != 1 {
			t.Fatal("update process observation must compare the creation identity and both executable identity fields")
		}
	})
	t.Run("update_process_exec", func(t *testing.T) {
		const image = `"/proc/self/fd/"+strconv.FormatUint(uint64(image.Fd()), 10)`
		const vector = "grant.Args"
		const handoff = "syscall.Exec(" + image + ", " + vector + ", grant.Env)"
		check := func(source string) bool {
			source = strings.ReplaceAll(source, "\r\n", "\n")
			_, body, _ := strings.Cut(source, "func execUpdateProcess(")
			body, _, _ = strings.Cut(body, "\n}\n")
			return strings.Count(body, handoff) == 1
		}
		source := strings.ReplaceAll(string(sources["update_process_linux.go"]), "\r\n", "\n")
		for _, ending := range []string{"\n", "\r\n"} {
			if !check(strings.ReplaceAll(source, "\n", ending)) {
				t.Fatalf("update exec with %q must use the held image and the whole granted argument vector", ending)
			}
			for _, row := range []struct{ name, replacement string }{
				{"reopen_by_vector_path", "syscall.Exec(grant.Args[0], grant.Args, grant.Env)"},
				{"drop_vector_zero", "syscall.Exec(" + image + ", grant.Args[1:], grant.Env)"},
			} {
				t.Run(row.name, func(t *testing.T) {
					mutant := strings.Replace(source, handoff, row.replacement, 1)
					if mutant == source || check(strings.ReplaceAll(mutant, "\n", ending)) {
						t.Fatalf("update exec with %q accepted changed image or vector forwarding", ending)
					}
				})
			}
		}
	})
	t.Run("update_exit_pidfd_order", func(t *testing.T) {
		const handle = "fd, err := unix.PidfdOpen(pid, 0)"
		const identity = "seen, alive, err := inspect(pid)"
		source := strings.ReplaceAll(string(sources["update_exit_linux.go"]), "\r\n", "\n")
		if strings.Count(source, handle) != 1 || strings.Count(source, identity) != 1 ||
			strings.Index(source, handle) >= strings.Index(source, identity) {
			t.Fatal("update departure must open a fresh pidfd before rereading its creation identity")
		}
	})
	t.Run("update_proof_peer_order", func(t *testing.T) {
		source := strings.ReplaceAll(string(sources["update_process_linux.go"]), "\r\n", "\n")
		_, body, _ := strings.Cut(source, "func (p updateLaunchedProcess) verifyUpdateProofPeer(")
		body, _, _ = strings.Cut(body, "\n}\n")
		previous := -1
		for _, check := range []string{
			"p.proofBinding == (probe.Binding{}) || binding != p.proofBinding",
			"p.Handle.SyscallConn()", "control.Control(func(fd uintptr)",
			`os.ReadFile("/proc/self/fdinfo/" + strconv.FormatUint(uint64(fd), 10))`,
			`strings.Contains(string(info), "\nPid:\t"+pid+"\n")`,
			"processIdentity(p.PID)", "identity != p.Identity", `unix.Stat("/proc/"+pid+"/fd/3", &endpoint)`,
			"endpoint.Mode&unix.S_IFMT != unix.S_IFSOCK", "uint64(endpoint.Dev) != dev", "endpoint.Ino != ino",
			"pollUpdateNow([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}})",
		} {
			position := strings.Index(body, check)
			if strings.Count(body, check) != 1 || position <= previous {
				t.Fatalf("proof peer identity check is absent or out of order: %s", check)
			}
			previous = position
		}
	})
	for _, sender := range []struct{ name, method, forwarding string }{
		{"update_grant_forwarding", "sendUpdateProofGrant", "return line.SendGrant(ctx, grant, " + updateGrantPeerVerifier},
		{"update_migration_grant_forwarding", "sendUpdateMigrationGrant", updateMigrationGrantForwarding},
	} {
		t.Run(sender.name, func(t *testing.T) {
			source := sources["update_process_linux.go"]
			if !updateGrantForwarded(string(source), sender.method, sender.forwarding) {
				t.Fatal("update grant sender must forward the actual grant and verify its binding and endpoint")
			}
		})
	}
	t.Run("update_endpoint_forwarding", func(t *testing.T) {
		const forwarding = `return line.VerifyEndpoint(ctx, func(dev, ino uint64) bool {
		return p.verifyUpdateProofPeer(binding, dev, ino)
	})`
		check := func(source string) bool {
			source = strings.ReplaceAll(source, "\r\n", "\n")
			_, body, _ := strings.Cut(source, "func (p updateLaunchedProcess) checkUpdateProofEndpoint(")
			body, _, _ = strings.Cut(body, "\n}\n")
			return strings.Count(body, forwarding) == 1
		}
		source := strings.ReplaceAll(string(sources["update_process_linux.go"]), "\r\n", "\n")
		mutant := strings.Replace(source, forwarding, strings.Replace(forwarding, "(binding,", "(p.proofBinding,", 1), 1)
		for _, ending := range []string{"\n", "\r\n"} {
			if !check(strings.ReplaceAll(source, "\n", ending)) {
				t.Fatalf("update endpoint with %q must pass its own binding argument to the peer verifier", ending)
			}
			if check(strings.ReplaceAll(mutant, "\n", ending)) {
				t.Fatalf("update endpoint with %q accepted forwarding the saved launch binding", ending)
			}
		}
	})
	_, inventory := fileIdentityInventory(sources, fileIdentityExpected)
	problems := append(inventory, fileIdentityPinnedSites(sources, fileIdentitySites)...)
	for _, problem := range problems {
		t.Errorf("%s %s: %s", problem.file, problem.check, problem.detail)
	}
}

const updateGrantPeerVerifier = `func(dev, ino uint64) bool {
		return p.verifyUpdateProofPeer(grant.Binding, dev, ino)
	})`

const updateMigrationGrantForwarding = "return line.SendMigrationGrant(ctx, grant, order, " + updateGrantPeerVerifier

func updateGrantForwarded(source, method, forwarding string) bool {
	source = strings.ReplaceAll(source, "\r\n", "\n")
	declaration := "func (p updateLaunchedProcess) " + method + "("
	if strings.Count(source, declaration) != 1 {
		return false
	}
	_, tail, _ := strings.Cut(source, declaration)
	_, tail, found := strings.Cut(tail, " error {\n")
	body, _, closed := strings.Cut(tail, "\n}\n")
	return found && closed && strings.TrimSpace(body) == forwarding
}

func TestFileIdentitySourceContractMigrationGrantMutations(t *testing.T) {
	const method = "sendUpdateMigrationGrant"
	const forwarding = updateMigrationGrantForwarding
	source := strings.ReplaceAll(string(fileIdentityReadSources(t)["update_process_linux.go"]), "\r\n", "\n")
	if strings.Count(source, forwarding) != 1 {
		t.Fatal("migration grant mutation anchor did not match exactly once")
	}
	for _, ending := range []string{"\n", "\r\n"} {
		if !updateGrantForwarded(strings.ReplaceAll(source, "\n", ending), method, forwarding) {
			t.Fatalf("migration grant with %q must forward directly to the verified link", ending)
		}
		for _, row := range []struct{ name, from, to string }{
			{"link_receiver", "line.SendMigrationGrant", "other.SendMigrationGrant"},
			{"grant_argument", "ctx, grant, order", "ctx, otherGrant, order"},
			{"order_argument", "ctx, grant, order", "ctx, grant, otherOrder"},
			{"work_context", "ctx, grant, order", "context.Background(), grant, order"},
			{"verify_receiver", "p.verifyUpdateProofPeer", "otherLaunch.verifyUpdateProofPeer"},
			{"verify_binding", "grant.Binding", "p.proofBinding"},
			{"verify_endpoint", "grant.Binding, dev, ino", "grant.Binding, ino, dev"},
			{"save_sender", "return line.SendMigrationGrant(", "send := line.SendMigrationGrant\n\treturn send("},
			{"preempt_sender", "return line.SendMigrationGrant(", "if reject { return nil }\n\treturn line.SendMigrationGrant("},
		} {
			t.Run(row.name, func(t *testing.T) {
				changed := strings.Replace(forwarding, row.from, row.to, 1)
				mutant := strings.Replace(source, forwarding, changed, 1)
				if mutant == source || updateGrantForwarded(strings.ReplaceAll(mutant, "\n", ending), method, forwarding) {
					t.Fatalf("migration grant with %q accepted changed forwarding", ending)
				}
			})
		}
	}
}

func TestFileIdentitySourceContractUpdateHostMutation(t *testing.T) {
	sources := fileIdentityReadSources(t)
	lf := strings.ReplaceAll(string(sources[updateHostReadFile]), "\r\n", "\n")
	if strings.Count(lf, updateHostViewRelease) != 1 {
		t.Fatal("host view mutation did not match one site")
	}
	mutant := strings.Replace(lf, updateHostViewRelease, "_ = view.release()", 1)
	for _, ending := range []string{"\n", "\r\n"} {
		if !updateHostViewLive([]byte(strings.ReplaceAll(lf, "\n", ending))) {
			t.Fatal("host view lost the live descriptor proof")
		}
		if updateHostViewLive([]byte(strings.ReplaceAll(mutant, "\n", ending))) {
			t.Fatal("host view accepted a descriptor release before the read")
		}
	}
}

func TestFileIdentitySourceContractUpdateCapacity(t *testing.T) {
	source := strings.ReplaceAll(string(fileIdentityReadSources(t)["update_capacity.go"]), "\r\n", "\n")
	t.Run("pinned_entry", func(t *testing.T) {
		const closeEntry = "defer func() { _ = entry.Close() }()"
		const before = "unix.Fstat(int(entry.Fd()), &stat)"
		const after = "unix.Fstat(int(entry.Fd()), &after)"
		if strings.Count(source, "entry.Close()") != 1 || strings.Count(source, closeEntry) != 1 ||
			strings.Count(source, before) != 1 || strings.Count(source, after) != 1 ||
			strings.Index(source, closeEntry) >= strings.Index(source, before) || strings.Index(source, before) >= strings.Index(source, after) {
			t.Fatal("capacity entry identity must be checked twice while its descriptor is live")
		}
	})
	t.Run("confined_entry", func(t *testing.T) {
		const confinement = "Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,"
		if strings.Count(source, confinement) != 1 {
			t.Fatal("capacity opens must stay beneath the descriptor and exclude links and mounts")
		}
	})
}

func TestFileIdentitySourceContractUpdateCopy(t *testing.T) {
	const lastRead = `if n, err := in.Read(buffer[:1]); n != 0 || err != io.EOF ||
		unix.Fstat(int(in.Fd()), &st) != nil || !sameUpdateCopySource(st, expected) {`
	const namedAgain = "if named, err := updateCopyStat(root, e.path); err != nil || !sameUpdateCopySource(named, expected) {"
	source := strings.ReplaceAll(string(fileIdentityReadSources(t)["update_copy_linux.go"]), "\r\n", "\n")
	checks := []struct{ name, required, withoutProof string }{
		{"held_source_after_last_byte", lastRead, "if n, err := in.Read(buffer[:1]); n != 0 || err != io.EOF {"},
		{"named_source_after_last_byte", namedAgain, "if _, err := updateCopyStat(root, e.path); err != nil {"},
	}
	inspect := func(source, required string) bool {
		lf := strings.ReplaceAll(source, "\r\n", "\n")
		return strings.Count(lf, required) == 1 && strings.Index(lf, lastRead) < strings.Index(lf, namedAgain)
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			mutant := strings.Replace(source, check.required, check.withoutProof, 1)
			for _, ending := range []string{"\n", "\r\n"} {
				if !inspect(strings.ReplaceAll(source, "\n", ending), check.required) {
					t.Fatal("copy lost its source identity proof after the last byte")
				}
				if inspect(strings.ReplaceAll(mutant, "\n", ending), check.required) {
					t.Fatal("copy accepted a missing source identity proof")
				}
			}
		})
	}
}

func TestFileIdentitySourceContractUpdateDisposal(t *testing.T) {
	source := strings.ReplaceAll(string(fileIdentityReadSources(t)["update_dispose_linux.go"]), "\r\n", "\n")
	for _, row := range []struct{ name, proof, weakened string }{
		{"stat_uses_opened_member", "err = unix.Fstat(fd, &st)", "err = unix.Fstat(int(parent.Fd()), &st)"},
		{"opened_is_named", "updateDisposalID(opened) != updateDisposalID(st)", "false"},
		{"rechecked_at_unlink", "\t\t\t\tif !named() {\n\t\t\t\t\treturn errUpdateDisposalBoundary\n\t\t\t\t}\n\t\t\t\treturn unix.Unlinkat", "\t\t\t\treturn unix.Unlinkat"},
	} {
		t.Run(row.name, func(t *testing.T) {
			check := func(s string) bool {
				return strings.Contains(strings.ReplaceAll(s, "\r\n", "\n"), row.proof)
			}
			weakened := strings.ReplaceAll(source, row.proof, row.weakened)
			for _, ending := range []string{"\n", "\r\n"} {
				if !check(strings.ReplaceAll(source, "\n", ending)) {
					t.Fatal("disposal lost its held and named identity check")
				}
				if check(strings.ReplaceAll(weakened, "\n", ending)) {
					t.Fatal("disposal accepted a missing identity check")
				}
			}
		})
	}
}

func TestFileIdentitySourceContractUpdateWitness(t *testing.T) {
	const held = "unix.Fstat(int(f.Fd()), &st) != nil"
	const match = " || !sameUpdateCopySource(st, before)"
	const read = "read(io.LimitReader(checkpointContextReader{c.ctx, f}, before.Size+1)) != nil ||\n\t\t"
	const named = "named, err := updateCopyStat(dir, name)\n\tif err != nil"
	rows := []struct{ name, check, reversed string }{
		{"held_before_read", held + match + " ||\n\t\tread(", held + " ||\n\t\tread("},
		{"held_after_read", read + held + match + " {", read + held + " {"},
		{"named_after_read", named + " || !sameUpdateCopySource(named, before) {",
			"_, err = updateCopyStat(dir, name)\n\tif err != nil {"},
	}
	source := strings.ReplaceAll(string(fileIdentityReadSources(t)["update_witness_linux.go"]), "\r\n", "\n")
	_, source, _ = strings.Cut(source, "func (c *updateCopySession) withCopyMember(")
	source, _, _ = strings.Cut(source, "\nfunc ")
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if strings.Count(source, row.check) != 1 {
				t.Fatal("witness member identity check must match once")
			}
			mutant := strings.Replace(source, row.check, row.reversed, 1)
			for _, ending := range []string{"\n", "\r\n"} {
				replay := strings.ReplaceAll(mutant, "\n", ending)
				lf := strings.ReplaceAll(replay, "\r\n", "\n")
				for _, check := range rows {
					if present := strings.Count(lf, check.check) == 1; present != (check.name != row.name) {
						t.Fatalf("reversal of %s unexpectedly changed the result for %s", row.name, check.name)
					}
				}
			}
		})
	}
}

func TestFileIdentitySourceContractUpdateLandTree(t *testing.T) {
	sources := fileIdentityReadSources(t)
	for _, row := range []struct{ name, file, check string }{
		{"member_descriptor", "update_land_linux.go", "openUpdateCapacityEntry(parent, leaf, unix.O_PATH)"},
		{"owner", "update_land_linux.go", "before.Uid != uint32(os.Geteuid())"},
		{"pinned_open", "update_land_linux.go", `unix.Openat2(unix.AT_FDCWD, fmt.Sprintf("/proc/self/fd/%d", held.Fd()), &unix.OpenHow{`},
		{"stable_read", "update_land_linux.go", "unix.Fstat(fd, &after) != nil || !sameUpdateCopySource(before, after)"},
		{"no_links_or_mounts", "update_capacity.go", "unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV"},
	} {
		t.Run(row.name, func(t *testing.T) {
			source := strings.ReplaceAll(string(sources[row.file]), "\r\n", "\n")
			if strings.Count(source, row.check) != 1 {
				t.Fatal("tree identity check must match once")
			}
		})
	}
}

func TestFileIdentitySourceContractUpdateInput(t *testing.T) {
	source := strings.ReplaceAll(string(fileIdentityReadSources(t)["trust/update_input_linux.go"]), "\r\n", "\n")
	rows := []struct{ name, proof string }{
		{"folder_after_reads", "unix.Lstat(directory, &named) != nil || !sameUpdateInput(dir.stat, named)"},
		{"opened_member_matches_name", "unix.Fstat(fd, &opened) != nil || !sameUpdateInput(before, opened)"},
		{"member_after_read", "unix.Fstatat(parent, name, &after, unix.AT_SYMLINK_NOFOLLOW) != nil || !sameUpdateInput(opened, after)"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if strings.Count(source, row.proof) != 1 {
				t.Fatal("set input identity comparison must match once")
			}
		})
	}
}

func TestFileIdentitySourceContractDrillCopyMutations(t *testing.T) {
	sources := fileIdentityReadSources(t)
	record := strings.ReplaceAll(string(sources[drillCopyRecordFile]), "\r\n", "\n")
	t.Run("published_after_close", func(t *testing.T) {
		drillAssert(t, strings.Count(record, drillCopyLiveRecord) == 1, "publication identity mutation did not match one site")
		mutated := strings.Replace(record, drillCopyLiveRecord, "_ = staged.Close()\n\t\t"+drillCopyLiveRecord, 1)
		for _, ending := range []string{"\n", "\r\n"} {
			drillAssert(t, !drillCopyRecordLive([]byte(strings.ReplaceAll(mutated, "\n", ending))), "publication kept the live identity proof after close")
		}
	})
	source := strings.ReplaceAll(string(sources["drill_copy_linux.go"]), "\r\n", "\n")
	for _, row := range []struct{ name, before, after string }{
		{"operand", "os.SameFile(a, b)", "os.SameFile(a, a)"},
		{"after_close", drillCopyOpenedIdentity, strings.Replace(drillCopyOpenedIdentity, "b, err := f.Stat()\n", "b, err := f.Stat()\n\t\t_ = f.Close()\n", 1)},
		{"alias", drillCopyOpenedIdentity, strings.Replace(strings.Replace(drillCopyOpenedIdentity, "b, err := f.Stat()", "same := os.SameFile\n\t\tb, err := f.Stat()", 1), "os.SameFile(a, b)", "same(a, b)", 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			if strings.Count(source, row.before) != 1 {
				t.Fatal("identity mutation did not match one site")
			}
			for _, ending := range []string{"\n", "\r\n"} {
				mutated := strings.ReplaceAll(strings.Replace(source, row.before, row.after, 1), "\n", ending)
				if drillCopyIdentityPinned([]byte(mutated)) {
					t.Fatal("identity source mutation retained the live-descriptor proof")
				}
			}
		})
	}
}

func TestFileIdentitySourceContractRejectsMutations(t *testing.T) {
	sources := fileIdentityReadSources(t)
	const credential = "installer_principal_credentials.go"
	const windows = "service_windows_task.go"
	const journal = "update_record.go"
	const moveAnchor = `if err != nil || !os.SameFile(before, before) || !privatePrincipalCredential(path, before) {
		// Windows FileInfo resolves its file ID lazily from the pathname. The
		// self-comparison pins it before the open, so a replacement that takes
		// the pathname afterwards fails the identity check below.
		return "", ErrLocalPrincipalCredentialsRefused
	}
	f, err := openPrincipalCredentialFile(ctx, path, os.O_RDONLY, 0)
	if cut := (*leaseWaitCut)(nil); errors.As(err, &cut) {
		return "", cut
	} else if err != nil {
		return "", ErrLocalPrincipalCredentialsRefused
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(before, opened) || !privatePrincipalCredential(path, opened) {`
	moveReplacement := strings.Replace(moveAnchor, " || !os.SameFile(before, before)", "", 1)
	moveReplacement = strings.Replace(moveReplacement, "!os.SameFile(before, opened)", "!os.SameFile(before, before) || !os.SameFile(before, opened)", 1)
	for _, mutant := range []struct {
		name, file, anchor, replacement string
		rules                           []string
		inventory, inventoryClean       bool
		add, remove                     bool
	}{
		{"credential_pin_removed", credential, " || !os.SameFile(before, before)", "", []string{"R2"}, true, false, false, false},
		{"credential_pin_moved", credential, moveAnchor, moveReplacement, []string{"R4"}, false, true, false, false},
		{"credential_wrong_identifier", credential, "os.SameFile(before, before)", "os.SameFile(opened, opened)", []string{"R2"}, false, false, false, false},
		{"credential_pin_discarded", credential,
			"if err != nil || !os.SameFile(before, before) || !privatePrincipalCredential(path, before) {",
			"os.SameFile(before, before)\n\tif err != nil || !privatePrincipalCredential(path, before) {",
			[]string{"R3"}, false, false, false, false},
		{"windows_pin_no_return", windows,
			"if !os.SameFile(before, before) {\n\t\treturn nil, nil, errors.New(\"task record identity\")\n\t}",
			"if !os.SameFile(before, before) {\n\t\t_ = before\n\t}", []string{"R3"}, false, false, false, false},
		{"windows_intervening_stat", windows, "if !os.SameFile(before, before) {",
			"os.Stat(path)\n\tif !os.SameFile(before, before) {", []string{"R4"}, false, false, false, false},
		{"journal_comparison_removed", journal, " || info != nil && !os.SameFile(info, opened)", "", []string{"R5"}, false, false, false, false},
		{"credential_second_lstat", credential, "f, err := openPrincipalCredentialFile(ctx, path, os.O_RDONLY, 0)",
			"before, err = os.Lstat(path)\n\tf, err := openPrincipalCredentialFile(ctx, path, os.O_RDONLY, 0)", []string{"R1"}, false, false, false, false},
		{"inventory_unlisted_file", "identity_unlisted.go", "", "package localcell\nimport \"os\"\nfunc f(a, b os.FileInfo) bool { return os.SameFile(a, b) }",
			nil, true, false, true, false},
		{"inventory_stale_entry", "service_systemd_adapter.go", "", "", nil, true, false, false, true},
		{"inventory_call_removed", "service_launchd.go", "!os.SameFile(info, opened)", "false", nil, true, false, false, false},
		{"inventory_update_author_reopen_removed", "trust/managed_publication_unix.go", "err == nil && (named == nil || !os.SameFile(identity, named))", "err == nil && named == nil",
			nil, true, false, false, false},
		{"inventory_update_author_failure_reopen_removed", "trust/managed_publication_unix.go", "stages.Check == UpdatePublicationNew && !os.SameFile(identity, named)", "stages.Check == UpdatePublicationNew",
			nil, true, false, false, false},
		{"inventory_update_switch_prior_reopen_removed", "trust/managed_publication_unix.go", " || !os.SameFile(prior, named)", "",
			nil, true, false, false, false},
		{"inventory_update_closure_directory_removed", "update_log.go", "!os.SameFile(current.directory, after.directory) || ", "",
			nil, true, false, false, false},
		{"inventory_update_open_directory_removed", "update_log.go", "if !matchesIdle(current) || !os.SameFile(seen.directory, current.directory) {", "if !matchesIdle(current) {",
			nil, true, false, false, false},
		{"inventory_ordinary_update_closure_file_removed", "update_writer.go", " || !os.SameFile(seen, opened)", "",
			nil, true, false, false, false},
		{"inventory_ordinary_update_closure_name_removed", "update_writer.go", " || !os.SameFile(opened, named)", "",
			nil, true, false, false, false},
		{"inventory_update_settlement_reopen_removed", "trust/update_session_linux.go", " || !os.SameFile(identity, reopened)", "",
			nil, true, false, false, false},
		{"inventory_update_publication_root_removed", "trust/update_session_linux.go", " || !os.SameFile(pinned, opened)", "",
			nil, true, false, false, false},
		{"inventory_update_reap_folder_check_removed", "update_reap.go", "!os.SameFile(want.dir, got.dir)", "false",
			nil, true, false, false, false},
		{"inventory_update_reap_tickets_check_removed", "update_reap.go", " && os.SameFile(view.tickets, now.tickets)", "",
			nil, true, false, false, false},
		{"inventory_update_history_directory_check_removed", "update_reap.go", "if opened, err := f.Stat(); err != nil || !os.SameFile(want, opened) {", "if _, err := f.Stat(); err != nil {",
			nil, true, false, false, false},
		{"inventory_update_postgres_directory_check_removed", "update_postgres_linux.go", "os.SameFile(old, current)", "true",
			nil, true, false, false, false},
	} {
		t.Run(mutant.name, func(t *testing.T) {
			changed := make(map[string][]byte, len(sources))
			for name, data := range sources {
				changed[name] = data
			}
			switch {
			case mutant.add:
				if _, exists := changed[mutant.file]; exists {
					t.Fatal("new-file mutation path already exists")
				}
				changed[mutant.file] = []byte(mutant.replacement)
			case mutant.remove:
				if _, exists := changed[mutant.file]; !exists {
					t.Fatal("removed-file mutation path is absent")
				}
				delete(changed, mutant.file)
			default:
				// Normalize once before all multi-line anchor matching; Windows
				// checkouts carry CRLF while these literals use LF.
				original := bytes.ReplaceAll(changed[mutant.file], []byte("\r\n"), []byte("\n"))
				if bytes.Count(original, []byte(mutant.anchor)) != 1 {
					t.Fatal("mutation anchor must occur exactly once")
				}
				changed[mutant.file] = bytes.Replace(original, []byte(mutant.anchor), []byte(mutant.replacement), 1)
			}
			_, inventory := fileIdentityInventory(changed, fileIdentityExpected)
			pins := fileIdentityPinnedSites(changed, fileIdentitySites)
			for _, problem := range append(inventory, pins...) {
				if problem.check == "parse" {
					t.Fatal("mutation must parse; a syntax error is not a contract kill")
				}
			}
			if mutant.inventory && !fileIdentityHasProblem(inventory, mutant.file, "inventory") {
				t.Fatal("inventory did not reject mutated file")
			}
			if mutant.inventoryClean && len(inventory) != 0 {
				t.Fatal("count-preserving mutation changed the inventory verdict")
			}
			for _, rule := range mutant.rules {
				if !fileIdentityHasProblem(pins, mutant.file, rule) {
					t.Errorf("pinned-site check did not reject mutated file under %s", rule)
				}
			}
		})
	}
}

func fileIdentityHasProblem(problems []fileIdentityProblem, file, check string) bool {
	for _, problem := range problems {
		if problem.file == file && problem.check == check {
			return true
		}
	}
	return false
}

func TestFileIdentitySourceContractParsing(t *testing.T) {
	for _, sample := range []struct {
		name, source string
		want         fileIdentityCount
		problem      string
	}{
		{"os_alias", "package p\nimport filesystem \"os\"\nfunc f(a, b filesystem.FileInfo) { filesystem.SameFile(a, b); filesystem.SameFile(a, a) }", fileIdentityCount{2, 1}, ""},
		{"os_dot_import", "package p\nimport . \"os\"\nfunc f(a, b FileInfo) { SameFile(a, b) }", fileIdentityCount{}, "inventory"},
		{"comments_and_strings", "package p\nimport \"os\"\n// os.SameFile(a, b)\nvar s = \"os.SameFile(a, b)\"\nvar r = `os.SameFile(a, b)`", fileIdentityCount{}, ""},
		{"other_package_selector", "package p\nimport other \"example.com/other\"\nfunc f() { other.SameFile(a, b) }", fileIdentityCount{}, ""},
		{"parse_error", "package p\nfunc broken(", fileIdentityCount{}, "parse"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			expected := make(map[string]fileIdentityCount)
			if sample.want.calls != 0 {
				expected["sample.go"] = sample.want
			}
			measured, problems := fileIdentityInventory(map[string][]byte{"sample.go": []byte(sample.source)}, expected)
			if measured["sample.go"] != sample.want {
				t.Fatal("synthetic inventory row differs from expected counts")
			}
			if sample.problem == "" && len(problems) != 0 || sample.problem != "" && !fileIdentityHasProblem(problems, "sample.go", sample.problem) {
				t.Fatal("synthetic source produced an unexpected contract verdict")
			}
		})
	}
	t.Run("crlf", func(t *testing.T) {
		sources := fileIdentityReadSources(t)
		const name = "installer_principal_credentials.go"
		lf := bytes.ReplaceAll(sources[name], []byte("\r\n"), []byte("\n"))
		lfSources := map[string][]byte{name: lf}
		crlfSources := map[string][]byte{name: bytes.ReplaceAll(lf, []byte("\n"), []byte("\r\n"))}
		expected := map[string]fileIdentityCount{name: fileIdentityExpected[name]}
		lfCounts, lfProblems := fileIdentityInventory(lfSources, expected)
		crlfCounts, crlfProblems := fileIdentityInventory(crlfSources, expected)
		if !reflect.DeepEqual(lfCounts, crlfCounts) || !reflect.DeepEqual(lfProblems, crlfProblems) || len(lfProblems) != 0 {
			t.Fatal("CRLF changed the registered inventory row or verdict")
		}
		lfPins := fileIdentityPinnedSites(lfSources, fileIdentitySites[:1])
		crlfPins := fileIdentityPinnedSites(crlfSources, fileIdentitySites[:1])
		if !reflect.DeepEqual(lfPins, crlfPins) || len(lfPins) != 0 {
			t.Fatal("CRLF changed the registered pinned-site verdict")
		}
	})
	t.Run("path_filter", func(t *testing.T) {
		sources := map[string][]byte{
			"ordinary_test.go":          []byte("invalid excluded source"),
			"testdata/example.go":       []byte("invalid excluded source"),
			"trust/testdata/example.go": []byte("invalid excluded source"),
			".hidden/example.go":        []byte("invalid excluded source"),
			"trust/.hidden/example.go":  []byte("invalid excluded source"),
			"trust/path_windows.go":     []byte("//go:build windows\n\npackage trust\nimport \"os\"\nfunc f(a, b os.FileInfo) { os.SameFile(a, b) }"),
		}
		expected := map[string]fileIdentityCount{"trust/path_windows.go": {1, 0}}
		measured, problems := fileIdentityInventory(sources, expected)
		if len(problems) != 0 || !reflect.DeepEqual(measured, expected) {
			t.Fatal("source path filter did not exclude fixtures and tests or include Windows source")
		}
	})
}
