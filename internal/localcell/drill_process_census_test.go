package localcell

import (
	"go/ast"
	"slices"
)

const (
	drillProcessAdmissionFile = "drill_process_admission.go"
	drillProcessRecordFile    = "drill_process_record.go"
	drillProcessLinuxFile     = "drill_process_paths_linux.go"
	drillProcessWindowsFile   = "drill_process_paths_windows.go"
	drillProcessOtherFile     = "drill_process_paths_other.go"
)

var _ func(*Cell, *drillStartupHandoff, *operationLock, drillStartEvidence) (*drillProcessPlan, error) = (*Cell).admitDrillProcess
var _ func(*drillProcessPlan) error = (*drillProcessPlan).close

func drillProcessPins(name string, file *ast.File, failures map[string]bool) map[ast.Node]bool {
	pins := map[ast.Node]bool{}
	want, seen := drillProcessCensus[name], map[string]bool{}
	if name == drillProcessRecordFile {
		want = drillProcessRecordCensus[name]
	}
	for _, decl := range file.Decls {
		key := drillPublishText(decl)
		if fn, ok := decl.(*ast.FuncDecl); ok {
			header := *fn
			header.Body = nil
			key = drillPublishText(&header)
			var calls []string
			if fn.Body != nil {
				for node := range ast.Preorder(fn.Body) {
					if branch, ok := node.(*ast.IfStmt); ok {
						calls = append(calls, "if "+drillPublishText(branch.Cond))
					}
					switch drillPublishText(node) {
					case "write := drillCopyRecordWrite", "drillCopyRenameFault != nil", "s.recordFile, s.record = published, next", `drillCopyError{reason: "record_publish"}`, `drillCopyError{reason: "record_state"}`, "drillMaxBytes", "drillReservePending", "step.kind", "drillProcessArm", "drillProcessLaunch", "drillProcessStop":
						if name == drillProcessRecordFile {
							calls = append(calls, drillPublishText(node))
							for member := range ast.Preorder(node) {
								pins[member] = true
							}
						}
					case "!drillCopySupported", "[]string{drillReserveAllowance, drillReserveClone, drillRootRecordName, drillLaunchConfig, drillLaunchHBA, drillLaunchIdent}", `filepath.Join(profileDir, drillReserveClone, "pg")`:
						for member := range ast.Preorder(node) {
							pins[member] = true
						}
					}
					if call, ok := node.(*ast.CallExpr); ok {
						callText := drillPublishText(call)
						index := len(calls)
						if list := want[key]; index < len(list) && list[index] == callText {
							pins[call.Fun], pins[referencesIdentifier(call.Fun)] = true, true
						}
						calls = append(calls, callText)
					}
				}
			}
			failures["drill_process_calls:"+name+":"+fn.Name.Name] = !slices.Equal(want[key], calls)
		}
		if _, ok := want[key]; !ok || seen[key] {
			failures["drill_process_declarations:"+name] = true
			continue
		}
		seen[key] = true
		for node := range ast.Preorder(decl) {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil && node.Pos() >= fn.Body.Pos() {
				continue
			}
			if id, ok := node.(*ast.Ident); ok {
				pins[id] = true
			}
		}
	}
	failures["drill_process_declarations:"+name] = failures["drill_process_declarations:"+name] || len(want) != len(seen)
	return pins
}

var drillProcessCensus = map[string]map[string][]string{
	"drill_process_admission.go": {
		"import ( \"context\" \"os\" \"path/filepath\" \"runtime\" \"slices\" \"strings\" )": nil,
		"type drillStartEvidence struct{ approved, measured *drillStartMeasurement }":        nil,
		"type drillStartMeasurement struct { image, dependencies, abi [32]byte major, minor string inventoryDigest string control pgControlData controlDigest string operation string marker drillMarker profileVersion int platform string startupAllowed, catalogAllowed bool }": nil,
		"const drillProcessProfileVersion = 1": nil,
		"type drillProcessPlan struct { owner *drillProcessPlan ctx context.Context lock *operationLock state *drillCopyState guardLive func() bool releaseGuard func() error profile drillProfile measurement drillStartMeasurement args []string files [4]*os.File }": nil,
		"func (p *drillProcessPlan) close() error":      {"if p == nil || p.owner != p", "p.closeFiles()", "if p.guardLive()", "p.guardLive()", "if result == nil", "p.releaseGuard()", "if err != nil && result == nil", "p.state.close()"},
		"func (p *drillProcessPlan) closeFiles() error": {"if f != nil && f.Close() != nil", "f.Close()"},
		"func (c *Cell) admitDrillProcess(h *drillStartupHandoff, lock *operationLock, evidence drillStartEvidence) (plan *drillProcessPlan, _ error)": {"if !drillCopySupported", "if h == nil || h.ctx == nil || h.state == nil", "if h.guard == nil || h.guard.listener == nil || copyState.budget == nil", "if err != nil", "drillCopyContextResult(ctx)", "if lock == nil || lock != h.lock || !c.drillSourceLockHeld(lock)", "c.drillSourceLockHeld(lock)", "drillRootNames(s.drill)", "slices.Sort(names)", "if err != nil || len(names) != len(want) || !slices.Equal(names[:min(len(names), len(want))], want)", "len(names)", "len(want)", "slices.Equal(names[:min(len(names), len(want))], want)", "min(len(names), len(want))", "len(names)", "len(want)", "drillStartupRefusal(ctx, \"profile_rebound\")", "if err != nil", "drillCopyContextResult(ctx)", "if err != nil", "c.checkDrillCopyBindings(ctx, s)", "drillStartupRefusal(ctx, \"profile_rebound\")", "if err != nil", "c.drillSourceIntent(ctx)", "if err != nil", "c.drillSourceCold(ctx)", "func() { if plan == nil { _ = p.closeFiles() } }()", "if plan == nil", "p.closeFiles()", "if len(expected) > drillConfigMax", "len(expected)", "drillStartupRefusal(ctx, \"profile_rebound\")", "if err != nil", "drillCopyContextResult(ctx)", "retryCheckpointStep(ctx, s.budget, s.ops, func() error { f, openErr := drillCopyOpen(ctx, s.drill, name, false) p.files[i] = f return openErr })", "drillCopyOpen(ctx, s.drill, name, false)", "if err != nil", "drillStartupRefusal(ctx, \"profile_rebound\")", "if err != nil", "drillCopyContextResult(ctx)", "if !drillCopySingleLink(f) || !drillProfileBytesMatch(ctx, f, expected) || !drillCopySameName(ctx, s.drill, name, f)", "drillCopySingleLink(f)", "drillProfileBytesMatch(ctx, f, expected)", "drillCopySameName(ctx, s.drill, name, f)", "drillStartupRefusal(ctx, \"profile_rebound\")", "if err != nil", "drillCopyContextResult(ctx)", "if err != nil", "c.checkDrillProfileRecord(ctx, s)", "drillStartupRefusal(ctx, \"record_binding\")", "if err != nil", "c.verifyClone(ctx, s)", "if err != nil", "drillCopyContextResult(ctx)", "filepath.Join(c.recoveryDir(), s.record.DrillID)", "c.recoveryDir()", "filepath.Join(profileDir, drillReserveClone, \"pg\")", "drillPlatformProcessPath(ctx, c.cfg.Root, pgDir, s.clone)", "if err != nil", "drillStartupRefusal(ctx, \"profile_rebound\")", "if err != nil", "drillCopyContextResult(ctx)", "drillLaunchArgs(profileDir, pgDir)", "if !slices.Equal(h.args, args)", "slices.Equal(h.args, args)", "drillStartupRefusal(ctx, \"profile_rebound\")", "drillProcessMarker(h.profile, h.guard.endpoint.Port())", "h.guard.endpoint.Port()", "if !ok", "drillStartupRefusal(ctx, \"profile_rebound\")", "if !evidence.binds(s, marker)", "evidence.binds(s, marker)", "drillStartupRefusal(ctx, \"start_evidence\")", "append(args, \"-c\", \"cluster_name=\"+string(marker))", "string(marker)", "if err != nil", "drillCopyContextResult(ctx)"},
		"func drillProcessMarker(profile drillProfile, port uint16) (drillMarker, bool)":                                                               {"strings.Cut(string(profile.main), \"\\ncluster_name='\")", "string(profile.main)", "strings.Cut(rest, \"'\\n\")", "parseDrillMarker(value)", "renderDrillProfile(port, marker)", "slices.Equal(profile.main, canonical.main)", "slices.Equal(profile.hba, canonical.hba)", "slices.Equal(profile.ident, canonical.ident)"},
		"func (e drillStartEvidence) binds(s *drillCopyState, marker drillMarker) bool":                                                                {"if a == nil || m == nil || a == m", "if m.image == ([32]byte{}) || m.image != a.image || m.dependencies == ([32]byte{}) || m.dependencies != a.dependencies || m.abi == ([32]byte{}) || m.abi != a.abi || m.minor == \"\" || m.minor != a.minor", "if m.major == \"\" || m.major != a.major || m.major != s.record.Binding.PostgresMajor || m.inventoryDigest == \"\" || m.inventoryDigest != a.inventoryDigest || m.inventoryDigest != s.record.Binding.InventorySHA256 || m.control != a.control || m.control != s.witness.Control || m.operation == \"\" || m.operation != a.operation || m.operation != s.op || m.operation != s.record.OperationID || m.marker != a.marker || m.marker != marker || m.profileVersion != a.profileVersion || m.profileVersion != drillProcessProfileVersion || m.platform != a.platform || m.platform != runtime.GOOS || !m.startupAllowed || !a.startupAllowed || !m.catalogAllowed || !a.catalogAllowed || m.controlDigest == \"\" || m.controlDigest != a.controlDigest", "if entry.Path == \"pg/global/pg_control\""},
	},
	"drill_process_paths_linux.go": {
		"import ( \"context\" \"os\" \"path/filepath\" \"strings\" \"golang.org/x/sys/unix\" )":                    nil,
		"func drillPlatformProcessPath(ctx context.Context, root, pgDir string, clone *os.Root) (*os.File, error)": {"if !filepath.IsAbs(root) || filepath.Clean(root) != root || !filepath.IsAbs(pgDir) || filepath.Clean(pgDir) != pgDir", "filepath.IsAbs(root)", "filepath.Clean(root)", "filepath.IsAbs(pgDir)", "filepath.Clean(pgDir)", "if ctx.Err() != nil", "ctx.Err()", "drillPlatformOpen(clone, \"pg\", true)", "if err != nil", "if ctx.Err() != nil", "ctx.Err()", "held.Close()", "unix.Open(\"/\", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)", "if err == nil", "strings.SplitSeq(strings.TrimPrefix(pgDir, \"/\"), \"/\")", "strings.TrimPrefix(pgDir, \"/\")", "if err != nil", "ctx.Err()", "unix.Close(fd)", "unix.Openat(fd, part, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)", "unix.Close(fd)", "if err != nil", "if err == nil", "os.NewFile(uintptr(fd), \"drill pgdata path\")", "uintptr(fd)", "named.Stat()", "drillReserveSame(held, info, statErr)", "if named.Close() == nil && match && ctx.Err() == nil", "named.Close()", "ctx.Err()", "held.Close()"},
	},
	"drill_process_paths_windows.go": {
		"import ( \"context\" \"os\" \"path/filepath\" \"strings\" \"github.com/witwave-ai/witself/internal/runtimeconfig\" \"golang.org/x/sys/windows\" )": nil,
		"func drillPlatformProcessPath(ctx context.Context, root, pgDir string, clone *os.Root) (*os.File, error)":                                          {"if !drillProcessWindowsPath(root) || !drillProcessWindowsPath(pgDir) || !checkpointPathFits(pgDir, true)", "drillProcessWindowsPath(root)", "drillProcessWindowsPath(pgDir)", "checkpointPathFits(pgDir, true)", "filepath.Dir(filepath.Dir(pgDir))", "filepath.Dir(pgDir)", "if !checkpointPathFits(filepath.Join(profileDir, leaf), false)", "checkpointPathFits(filepath.Join(profileDir, leaf), false)", "filepath.Join(profileDir, leaf)", "if ctx.Err() != nil", "ctx.Err()", "runtimeconfig.WindowsPrivateHoldPath(pgDir)", "if err != nil", "func() { _ = named.Close() }()", "named.Close()", "windows.GetFinalPathNameByHandle(windows.Handle(named.Fd()), &final[0], uint32(len(final)), 0)", "windows.Handle(named.Fd())", "named.Fd()", "uint32(len(final))", "len(final)", "if err != nil || n >= uint32(len(final)) || windows.UTF16ToString(final[:n]) != `\\\\?\\`+pgDir", "uint32(len(final))", "len(final)", "windows.UTF16ToString(final[:n])", "if ctx.Err() != nil", "ctx.Err()", "drillPlatformOpen(clone, \"pg\", true)", "if err != nil", "named.Stat()", "if drillReserveSame(held, info, err) && ctx.Err() == nil", "drillReserveSame(held, info, err)", "ctx.Err()", "held.Close()"},
		"func drillProcessWindowsPath(path string) bool": {"if !filepath.IsAbs(path) || len(path) < 3 || path[1:3] != `:\\` || (path[0] < 'A' || path[0] > 'Z') && (path[0] < 'a' || path[0] > 'z') || filepath.Clean(path) != path || strings.ContainsAny(path[3:], \"/:\\x00\")", "filepath.IsAbs(path)", "len(path)", "filepath.Clean(path)", "strings.ContainsAny(path[3:], \"/:\\x00\")", "strings.SplitSeq(path[3:], `\\`)", "if strings.HasSuffix(part, \".\") || strings.HasSuffix(part, \" \")", "strings.HasSuffix(part, \".\")", "strings.HasSuffix(part, \" \")"},
	},
	"drill_process_paths_other.go": {
		"import ( \"context\" \"os\" )": nil,
		"func drillPlatformProcessPath(_ context.Context, _, _ string, _ *os.Root) (*os.File, error)": {},
	},
}
