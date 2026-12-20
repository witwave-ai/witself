package releaseprofile

import (
	"io/fs"
	"testing"

	"github.com/witwave-ai/witself/tools/internal/privatezip"
)

func TestApplication(t *testing.T) {
	good := privatezip.Member{Name: "witself", Mode: 0755, Data: []byte("program")}
	if Application([]privatezip.Member{good}) != nil {
		t.Fatal("valid application refused")
	}
	for name, members := range map[string][]privatezip.Member{
		"none": nil, "two": {good, good},
		"name":   {{Name: "bin/witself", Mode: good.Mode, Data: good.Data}},
		"longer": {{Name: "witself-server", Mode: good.Mode, Data: good.Data}},
		"mode":   {{Name: good.Name, Mode: 0644, Data: good.Data}},
		"group":  {{Name: good.Name, Mode: 0750, Data: good.Data}},
		"setuid": {{Name: good.Name, Mode: 0755 | fs.ModeSetuid, Data: good.Data}},
		"empty":  {{Name: good.Name, Mode: good.Mode}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := Application(members); err != ErrReleaseProfile || err.Error() != "invalid release profile" {
				t.Fatal("invalid application selection was not refused")
			}
		})
	}
}

func TestPrivate(t *testing.T) {
	for _, role := range []string{"service_host", "server", "worker", "postgresql"} {
		t.Run(role, func(t *testing.T) {
			good := privatezip.Member{Name: role + "/bin/run"}
			otherRole := "server"
			if role == "server" {
				otherRole = "worker"
			}
			other := privatezip.Member{Name: otherRole + "/run"}
			if Private(role, []privatezip.Member{good, {Name: role + "/data"}}) != nil {
				t.Fatal("valid private selection refused")
			}
			for name, members := range map[string][]privatezip.Member{
				"none": nil, "bare": {{Name: role}}, "longer": {{Name: role + "x/run"}},
				"first": {other, good}, "last": {good, other}, "escape": {{Name: role + "/../run"}},
				"nested": {{Name: otherRole + "/" + role + "/run"}},
			} {
				t.Run(name, func(t *testing.T) {
					if err := Private(role, members); err != ErrReleaseProfile || err.Error() != "invalid release profile" {
						t.Fatal("invalid private selection was not refused")
					}
				})
			}
		})
	}
}
