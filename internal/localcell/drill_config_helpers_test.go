package localcell

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

// drillRecorder stands in for a test, so that a row can require a helper to fail.
type drillRecorder struct {
	testing.TB
	fatal []string
}

func (r *drillRecorder) Helper() {}

func (r *drillRecorder) Fatal(args ...any) { r.fatal = append(r.fatal, fmt.Sprint(args...)) }

func testDrillHelpers(t *testing.T) {
	t.Run("helpers/refusal", func(t *testing.T) {
		for _, row := range []struct {
			name, reason string
			err          error
			fatal        int
		}{
			{"match", "startup_alias", drillStartupError{reason: "startup_alias"}, 0},
			{"nil", "startup_alias", nil, 1},
			{"other_reason", "startup_alias", drillStartupError{reason: "signal"}, 1},
			{"other_type", "", errors.New("drill startup refused"), 1},
		} {
			recorder := &drillRecorder{}
			assertDrillRefusal(recorder, row.err, row.reason, row.name)
			if !slices.Equal(recorder.fatal, slices.Repeat([]string{row.name}, row.fatal)) {
				t.Fatal("the refusal helper must fail exactly when the error is not this refusal: " + row.name)
			}
		}
	})
	t.Run("helpers/refusal_text", func(t *testing.T) {
		for _, reason := range []string{"startup_alias", "main_config"} {
			if (drillStartupError{reason: reason}).Error() != "drill startup refused" {
				t.Fatal("a startup refusal's text must be fixed and carry no reason")
			}
		}
	})
	t.Run("helpers/setting_lines", func(t *testing.T) {
		main := "ssl=off\nssl on\nssl'on'\n  SSL = off\n\fssl=on\n\vssl=on\n\rssl=on\nsslx=1\n#ssl=off\n"
		want := []string{"ssl=off", "ssl on", "ssl'on'", "  SSL = off", "\fssl=on", "\vssl=on", "\rssl=on"}
		if !slices.Equal(drillSettingLines(main, []string{"ssl"}), want) {
			t.Fatal("the setting selector must see every spelling of an assignment to the key")
		}
	})
}
