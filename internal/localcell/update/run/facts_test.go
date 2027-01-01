package run

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func TestReadPhysical(t *testing.T) {
	var carried update.NextFacts
	reading := port.Physical{Cause: errors.New("one physical fact could not be read"), Short: true}
	setFacts := func(facts *update.NextFacts, start int) {
		t.Helper()
		value := reflect.ValueOf(facts).Elem()
		for i := range value.NumField() {
			field := value.Field(i)
			switch field.Kind() {
			case reflect.Uint8:
				field.SetUint(uint64(start + i))
			case reflect.String:
				field.SetString(strconv.Itoa(start + i))
			default:
				t.Fatalf("no test value for %s", value.Type().Field(i).Name)
			}
		}
	}
	setFacts(&reading.Facts, 1)
	setFacts(&carried, 100)
	subject := port.Subject{ID: "operation", Generation: 3}
	shortage := port.Shortage{Bytes: 2, Inodes: 1}
	ctx := t.Context()
	calls := 0
	read := func(gotCtx context.Context, gotSubject port.Subject, selection update.NextSelection, gotShortage port.Shortage) (port.Physical, error) {
		calls++
		if gotCtx != ctx || gotSubject != subject || selection != carried.Selection {
			t.Error("reader did not receive the supplied context, subject and selection")
		}
		if gotShortage != shortage {
			t.Error("reader did not receive the supplied shortage")
		}
		return reading, nil
	}
	got, err := readPhysical(ctx, read, subject, carried, shortage)
	if err != nil || got.Cause != reading.Cause || calls != 1 {
		t.Fatalf("reading returned cause %v and error %v after %d calls", got.Cause, err, calls)
	}
	if !got.Short {
		t.Error("join discarded the reader's short flag")
	}
	result := reflect.ValueOf(got.Facts)
	for i := range result.NumField() {
		name := result.Type().Field(i).Name
		var source update.NextFacts
		switch name {
		case "Selection", "Admission", "Entry", "Binding", "Asker":
			source = carried
		case "Mark", "Prefix", "Suffix", "Fence", "Events", "Operation", "Reserve", "Abort", "Disposal",
			"TerminalAbort", "TerminalForward", "Programs", "PGLaunchedHere", "Candidate", "SQL", "Settings", "Ticket",
			"Layout", "LayoutDurable", "Manifest", "Reference", "ReferenceDurable":
			source = reading.Facts
		default:
			t.Fatalf("no fact source specified for %s", name)
		}
		if result.Field(i).Interface() != reflect.ValueOf(source).Field(i).Interface() {
			t.Errorf("%s came from the wrong source", name)
		}
	}
	t.Run("failed_read", func(t *testing.T) {
		failed := errors.New("physical reading failed")
		read := func(context.Context, port.Subject, update.NextSelection, port.Shortage) (port.Physical, error) {
			return reading, failed
		}
		got, err := readPhysical(ctx, read, subject, carried, shortage)
		if got != (port.Physical{}) || err != failed {
			t.Fatalf("failed read returned %+v, %v", got, err)
		}
	})
}
