package port

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestPortFiles(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") && !strings.HasSuffix(entry.Name(), "_test.go") {
			files = append(files, entry.Name())
		}
	}
	if !reflect.DeepEqual(files, []string{"local.go", "recovery.go"}) {
		t.Fatal("port has a product source file outside its two declared boundary files")
	}
}

func TestPortLocalDeclarations(t *testing.T) {
	assertPortDeclarations(t, "local.go", []string{`"context"`, `"github.com/witwave-ai/witself/internal/localcell/update"`}, map[string][]string{
		"Installation": {"interface", "RevalidateInstallation func(context.Context, string) error"},
		"HostSession":  {"interface", "RevalidateHostSession func(context.Context, string) error"},
		"Volume":       {"struct", "BlockSize uint64", "AvailableBlocks uint64", "FreeInodes uint64"},
		"Source":       {"struct", "Generation string", "Receipt string", "Commitment string", "PostgreSQL string", "Core uint64"},
		"Layouts":      {"struct", "Cell int", "Principals int"},
		"Target":       {"struct", "Control string", "PostgreSQL string", "Server string", "Worker string"},
		"Subject":      {"struct", "ID string", "Generation int"},
		"Opening": {"struct", "Subject Subject", "Mark update.NextProof", "Prefix update.NextProof", "Suffix update.NextProof",
			"Operation update.NextOperation", "Fence update.NextFence", "Events update.NextCount", "Closed bool", "Changed bool"},
		"Shortage":   {"struct", "Bytes uint64", "Inodes uint64"},
		"Physical":   {"struct", "Facts update.NextFacts", "Cause error", "Short bool"},
		"Settlement": {"struct", "Step update.NextStep", "Reason update.NextReason", "Cause error", "Changed bool", "Closed bool"},
		"Forwarded": {"struct", "Step update.NextStep", "Reason update.NextReason", "Cause error", "Changed bool",
			"Shortage Shortage", "Held bool"},
		"Switch": {"struct", "Subject Subject", "Before string", "Source string", "Target string", "Document string", "Installed string",
			"Member update.HostMember", "Limit uint64", "Count uint64", "Later bool", "Binding update.Binding"},
		"Final": {"struct", "Opening Opening", "Direction update.NextOperation", "Switch Switch", "Stopped error"},
		"Preparation": {"struct", "Journal string", "Source update.Set", "Target update.Set", "SchemaFrom update.Schemas", "SchemaTo update.Schemas",
			"Migration string", "PostgreSQL string", "Channel string", "ChannelAction string", "SourceGeneration string", "SourceEntry string", "SourceReceipt string",
			"TargetGeneration string", "TargetDocument string", "TargetInstalled string", "Host update.HostMember", "OtherRows string", "TargetStaged bool",
			"WorkingBytes uint64", "SettlementBytes uint64", "BlockSize uint64"},
		"StageRoom": {"struct", "Revision uint64", "Rows uint64", "TrustBytes uint64", "Folders uint64", "FolderBytes uint64", "TargetBytes uint64",
			"BindingBasis uint64", "BindingMovements uint64", "Images [4]uint64", "TreeBlocks uint64", "TreeNames uint64",
			"Staged bool", "Fits bool", "Object string"},
		"Room": {"struct", "WorkingBytes uint64", "SettlementBytes uint64", "BlockSize uint64",
			"DueBlocks uint64", "DueNames uint64", "CopyNames uint64"},
		"Prepared":  {"struct", "UpdateID string", "Generation uint64"},
		"Program":   {"struct", "Path string", "Digest string"},
		"Programs":  {"struct", "PostgreSQL Program", "Server Program", "Worker Program"},
		"Published": {"struct", "Replaced bool", "NotReplaced bool"},
		"Direction": {"struct", "Commit bool", "Forward bool", "GiveUp bool", "Hold bool"},
		"Round": {"struct", "Binding string", "CheckSource func(context.Context) error", "Proof func(update.SwitchMoment) update.SwitchProof",
			"Resolve func(update.SwitchMoment, Published) Direction", "Abandon func() Direction",
			"AppendCommit func(context.Context, func(Switch) (update.HandoffSelection, error)) (Shortage, error)", "Release func(context.Context) error"},
		"Local": {"struct", "Recovery",
			"ReadSwitch func(context.Context, Subject) (Switch, error)", "ReadFinal func(context.Context) (Final, error)",
			"DecideAbort func(context.Context, Subject, func(Switch) (update.HandoffSelection, error)) error",
			"BackOut func(context.Context, Subject, func(Switch) (update.HandoffSelection, error)) error",
			"DisposeAbortReserve func(context.Context, Subject, func(Switch) (update.HandoffSelection, error)) error",
			"ReadClaims func(context.Context) (map[string]update.StageMember, error)",
			"ReadVolume func(context.Context) (Volume, error)", "ReadSource func(context.Context, Source) (Layouts, error)",
			"WriteStageClaim func(context.Context, update.StageClaim) error",
			"IssueStageTicket func(context.Context, []update.StageClaim, update.StageObservation) error",
			"SettleStageTicket func(context.Context, string) (update.StageMember, error)",
			"SweepStageRecord func(context.Context, string, update.StageObservation) error",
			"ConsumeStageClaim func(context.Context, update.StageClaim, update.StageObservation) error",
			"AdvanceStageTicket func(context.Context, string, update.StageObservation) error",
			"AdmitCold func(context.Context, func(context.Context) (string, string, error)) error",
			"Room func(context.Context, Preparation, func(context.Context, uint64, map[string]update.StageMember) (StageRoom, error)) (Room, error)",
			"Reap func(context.Context) error",
			"Prepare func(context.Context, Preparation) (Prepared, error)",
			"Open func(context.Context) error",
			"Begin func(context.Context) error",
			"Quiesce func(context.Context) error",
			"StartCopy func(context.Context) error",
			"CheckCopyRoom func(context.Context, func(context.Context, uint64, bool) (uint64, uint64, error)) error",
			"CopyCold func(context.Context) error",
			"CheckStageRoom func(context.Context, func(context.Context, uint64, bool) (uint64, uint64, error)) error",
			"CheckSweptRoom func(context.Context, func(context.Context, uint64) (uint64, uint64, error)) error",
			"FinishCopy func(context.Context, string) error",
			"CheckMigrationRoom func(context.Context) error",
			"CheckColdSource func(context.Context) error",
			"MeasureTarget func(context.Context, Programs) (Versions, error)",
			"StartCandidate func(context.Context, Program) error",
			"MigrateCandidate func(context.Context, update.Pair, Program) error",
			"ProveCandidate func(context.Context, Programs, func(Round) error) error"},
	})
}

func assertPortDeclarations(t *testing.T, name string, imports []string, declarations map[string][]string) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	if file.Name.Name != "port" {
		t.Fatal("boundary source has a different package")
	}
	var actualImports []string
	for _, spec := range file.Imports {
		if spec.Name != nil {
			t.Fatal("boundary source has an import alias")
		}
		actualImports = append(actualImports, spec.Path.Value)
	}
	if !reflect.DeepEqual(actualImports, imports) {
		t.Fatal("boundary source imports differ from the allowed paths")
	}
	actual := make(map[string][]string)
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.TYPE && group.Tok != token.IMPORT {
			t.Fatal("boundary source declares executable code or state")
		}
		if group.Tok == token.IMPORT {
			continue
		}
		for _, spec := range group.Specs {
			typ := spec.(*ast.TypeSpec)
			if typ.Assign.IsValid() || typ.TypeParams != nil {
				t.Fatal("boundary source declares a type alias or generic type")
			}
			switch rhs := typ.Type.(type) {
			case *ast.StructType:
				actual[typ.Name.Name] = portDeclarationFields(t, "struct", rhs.Fields)
			case *ast.InterfaceType:
				actual[typ.Name.Name] = portDeclarationFields(t, "interface", rhs.Methods)
			default:
				t.Fatal("boundary source declares a type other than a struct or interface")
			}
		}
	}
	if len(actual) != len(declarations) {
		t.Error("boundary source declares an unexpected number of types")
	}
	for declaration, want := range declarations {
		if !reflect.DeepEqual(actual[declaration], want) {
			t.Errorf("boundary declaration %s differs from its specified fields", declaration)
		}
	}
}

func portDeclarationFields(t *testing.T, kind string, list *ast.FieldList) []string {
	t.Helper()
	fields := []string{kind}
	for _, field := range list.List {
		if field.Tag != nil {
			t.Fatal("boundary source declares a tagged field")
		}
		signature := types.ExprString(field.Type)
		if len(field.Names) == 0 {
			fields = append(fields, signature)
		}
		for _, name := range field.Names {
			fields = append(fields, name.Name+" "+signature)
		}
	}
	return fields
}
