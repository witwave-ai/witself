//go:build linux || darwin

package trust

import (
	"os"
	"path/filepath"
	"testing"
)

const bindingTestDescriptorName = "descriptor.json"

// bindingTestPut writes one private file of the service folder and makes the
// folder when it is missing.
func bindingTestPut(t *testing.T, root, name, content string) {
	t.Helper()
	dir := filepath.Join(root, "service")
	requireInstallationPublishFixture(t, os.MkdirAll(dir, 0700))
	requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0600))
}

// The retirement's answers about a service descriptor. The descriptor's adapter
// changes none of them.
func TestDescriptorReferences(t *testing.T) {
	const generation, other = "stable-1-0123456789abcdef", "stable-2-0123456789abcdef"
	payload := func(generation string) string {
		return `"payload":{"generation":"` + generation + `","host":"/somewhere/host","args":["run"]}`
	}
	root := installationParent(t)
	require := func(t *testing.T, want error) {
		t.Helper()
		if err := descriptorReferences(root, generation); err != want {
			t.Fatalf("the answer is %v, want %v", err, want)
		}
	}
	t.Run("no_folder", func(t *testing.T) { require(t, nil) })
	requireInstallationPublishFixture(t, os.Mkdir(filepath.Join(root, "service"), 0700))
	t.Run("no_file", func(t *testing.T) { require(t, nil) })
	for adapter, member := range map[string]string{"no_adapter": "", "adapter": `"adapter":"systemd-user",`, "adapter_number": `"adapter":7,`} {
		for _, row := range []struct {
			name, content string
			mode          os.FileMode
			want          error
		}{
			{"equal", "{" + member + payload(generation) + "}", 0600, ReasonGenerationReferenced},
			{"another", "{" + member + payload(other) + "}", 0600, nil},
			{"only_generation", "{" + member + `"payload":{"generation":"` + generation + `"}}`, 0600, ReasonGenerationReferenced},
			{"mode", "{" + member + payload(generation) + "}", 0644, ReasonStateIO},
			{"no_json", "{" + member, 0600, ReasonStateInvalid},
			{"repeated_member", "{" + member + payload(other) + "," + payload(other) + "}", 0600, ReasonStateInvalid},
			{"no_payload", "{" + member + `"version":1}`, 0600, ReasonStateInvalid},
			{"payload_list", "{" + member + `"payload":["` + generation + `"]}`, 0600, ReasonStateInvalid},
			{"payload_null", "{" + member + `"payload":null}`, 0600, ReasonStateInvalid},
			{"host_number", "{" + member + `"payload":{"generation":"` + other + `","host":7}}`, 0600, ReasonStateInvalid},
			{"args_text", "{" + member + `"payload":{"generation":"` + other + `","args":"run"}}`, 0600, ReasonStateInvalid},
			{"blank_generation", "{" + member + payload(" ") + "}", 0600, ReasonStateInvalid},
			{"no_generation", "{" + member + `"payload":{"host":"/somewhere/host"}}`, 0600, ReasonStateInvalid},
		} {
			t.Run(row.name+"/"+adapter, func(t *testing.T) {
				bindingTestPut(t, root, bindingTestDescriptorName, row.content)
				requireInstallationPublishFixture(t, os.Chmod(filepath.Join(root, "service", bindingTestDescriptorName), row.mode))
				defer func() {
					requireInstallationPublishFixture(t, os.Remove(filepath.Join(root, "service", bindingTestDescriptorName)))
				}()
				require(t, row.want)
			})
		}
	}
}
