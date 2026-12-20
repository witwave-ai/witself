package main

import (
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func selectorSource(t *testing.T, name string) string {
	t.Helper()
	return strings.ReplaceAll(string(readFixture(t, filepath.Join("..", "..", name))), "\r\n", "\n")
}

func uniqueSelector(t *testing.T, source, pattern string) string {
	t.Helper()
	matches := regexp.MustCompile(pattern).FindAllStringSubmatch(source, -1)
	if len(matches) != 1 {
		t.Fatal("missing or ambiguous ordinary asset selector")
	}
	return matches[0][1]
}

func matchesArm(t *testing.T, arm, name string) bool {
	t.Helper()
	for _, pattern := range strings.Split(arm, "|") {
		match, err := path.Match(strings.TrimSpace(pattern), name)
		if err != nil {
			t.Fatal("invalid selector glob")
		}
		if match {
			return true
		}
	}
	return false
}

func TestOrdinarySelectors(t *testing.T) {
	contract := selectorSource(t, "scripts/verify-release-artifact-contract.sh")
	body := uniqueSelector(t, contract, `(?s)expected_binary_for_archive\(\) \{\n  case \$1 in\n(.*?)\n  esac`)
	var arms []string
	for _, line := range strings.Split(body, "\n") {
		arm, action, ok := strings.Cut(strings.TrimSpace(line), ")")
		if !ok || arm == "" || !strings.HasSuffix(action, ";;") {
			t.Fatal("unrecognized archive case arm")
		}
		arms = append(arms, arm)
	}
	if len(arms) < 8 || !slices.Contains(arms, "witself_*") || !slices.Contains(arms, "witself_*.zip") ||
		arms[len(arms)-1] != "*" || !strings.HasSuffix(body, "*) return 1 ;;") {
		t.Fatal("incomplete release case selector")
	}

	unix := selectorSource(t, "install.sh")
	binaries := uniqueSelector(t, unix, `case "\$BINARY" in\n  ([^\n)]+)\) ;;`)
	template := uniqueSelector(t, unix, `(?m)^asset="([^"]+)"$`)
	winTemplate := uniqueSelector(t, selectorSource(t, "install.ps1"), `(?m)^\s*\$asset = "([^"]+)"$`)
	choice := uniqueSelector(t, selectorSource(t, "scripts/test-install-unix.sh"), `case "\$name" in ([^)]+)\) cp `)
	if !matchesArm(t, binaries, "witself") || !matchesArm(t, binaries, "witself-server") ||
		template != `${BINARY}_${ver}_${os}_${arch}.tar.gz` || winTemplate != `witself_${versionWithoutPrefix}_windows_amd64.zip` ||
		!matchesArm(t, choice, "checksums.txt") || !matchesArm(t, choice, channelName) {
		t.Fatal("ordinary asset selector not recognized")
	}
	var assets []string
	for _, binary := range strings.Split(binaries, "|") {
		assets = append(assets, strings.NewReplacer("${BINARY}", strings.TrimSpace(binary), "${ver}", version, "${os}", "linux", "${arch}", "amd64").Replace(template))
	}
	assets = append(assets, strings.ReplaceAll(winTemplate, "${versionWithoutPrefix}", version))
	for _, c := range cases {
		t.Run(c.command, func(t *testing.T) {
			for i, arm := range arms {
				if matchesArm(t, arm, c.output) != (i == len(arms)-1) {
					t.Fatal("output matched an ordinary release case arm")
				}
			}
			if slices.Contains(assets, c.output) || matchesArm(t, choice, c.output) {
				t.Fatal("output matched an ordinary installer asset")
			}
		})
	}
}
