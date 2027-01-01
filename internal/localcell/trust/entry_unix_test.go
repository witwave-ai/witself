//go:build linux || darwin

package trust

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const (
	entryTestGeneration = "payload/stable-1-0123456789abcdef"
	entryTestText       = entryTestGeneration + "/service_host/witself-service-host"
	entryTestNext       = "payload/stable-2-0123456789abcdef/service_host/witself-service-host"
	entryTestLeftover   = "payload/stable-3-0123456789abcdef/service_host/witself-service-host"
	entryTestShapeless  = "somewhere/else"
)

func entryTestLink(t *testing.T, root, leaf, text string) {
	t.Helper()
	requireInstallationPublishFixture(t, os.Symlink(text, filepath.Join(root, leaf)))
}

// entryTestLongLink reports whether this filesystem can hold so long a text.
// Some, such as those of darwin, stop below the validator's limit.
func entryTestLongLink(t *testing.T, root, text string) bool {
	t.Helper()
	err := os.Symlink(text, filepath.Join(root, installationEntryName))
	if errors.Is(err, unix.ENAMETOOLONG) {
		t.Logf("this filesystem cannot hold a link text of %d bytes", len(text))
		return false
	}
	requireInstallationPublishFixture(t, err)
	return true
}

// entryTestLeaf returns the text of a link and whether the name exists.
func entryTestLeaf(t *testing.T, root, leaf string) (string, bool) {
	t.Helper()
	text, err := os.Readlink(filepath.Join(root, leaf))
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	requireInstallationPublishFixture(t, err)
	return text, true
}

func entryTestStat(t *testing.T, root, leaf string) unix.Stat_t {
	t.Helper()
	var stat unix.Stat_t
	requireInstallationPublishFixture(t, unix.Lstat(filepath.Join(root, leaf), &stat))
	return stat
}

func entryTestRead(t *testing.T, root, leaf string) (installationEntryFound, error) {
	t.Helper()
	dir, err := os.Open(root)
	requireInstallationPublishFixture(t, err)
	defer func() { _ = dir.Close() }()
	return readInstallationEntry(dir, leaf)
}

// entryTestSteps runs work in one writer session and records its steps.
func entryTestSteps(t *testing.T, root string, at func(string), work func(*writerSession) error) ([]string, error) {
	t.Helper()
	var steps []string
	err := withWriterSession(t.Context(), root, func(s *writerSession) error {
		s.observe = func(step string) {
			steps = append(steps, step)
			if at != nil {
				at(step)
			}
		}
		return work(s)
	})
	return steps, err
}

func entryTestPublish(t *testing.T, root string, expected *string, text string, at func(string)) ([]string, error) {
	t.Helper()
	return entryTestSteps(t, root, at, func(s *writerSession) error {
		_, err := publishInstallationEntry(t.Context(), s, expected, text)
		return err
	})
}

func TestInstallationEntryValidator(t *testing.T) {
	leaves := []string{installationEntryName, installationEntryTemporary}
	for _, leaf := range leaves {
		for _, member := range []string{"service_host/witself-service-host", "service_host/libexec/deeper/witself-service-host"} {
			t.Run("V1/"+leaf+"/"+strconv.Itoa(strings.Count(member, "/")+1), func(t *testing.T) {
				root := installationParent(t)
				want := installationEntryText("stable-1-0123456789abcdef", member)
				entryTestLink(t, root, leaf, want)
				found, err := entryTestRead(t, root, leaf)
				if err != nil {
					t.Fatalf("V1 a valid link gave an error: %v", err)
				}
				if found.kind != installationEntryValid {
					t.Fatalf("V1 a valid link was classified %d", found.kind)
				}
				if found.text != want {
					t.Fatal("V1 a valid link lost its text")
				}
			})
		}
		t.Run("V2/"+leaf, func(t *testing.T) {
			found, err := entryTestRead(t, installationParent(t), leaf)
			if err != nil {
				t.Fatalf("V2 an absent name gave an error: %v", err)
			}
			if found != (installationEntryFound{kind: installationEntryAbsent}) {
				t.Fatal("V2 an absent name was not reported absent")
			}
		})
		t.Run("V3/"+leaf+"/file", func(t *testing.T) {
			root := installationParent(t)
			requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, leaf), []byte(entryTestText), 0600))
			found, err := entryTestRead(t, root, leaf)
			if err != nil {
				t.Fatalf("V3 a regular file gave an error: %v", err)
			}
			if found != (installationEntryFound{kind: installationEntryForeign}) {
				t.Fatal("V3 a regular file was not refused as foreign")
			}
		})
		t.Run("V3/"+leaf+"/directory", func(t *testing.T) {
			root := installationParent(t)
			requireInstallationPublishFixture(t, os.Mkdir(filepath.Join(root, leaf), 0700))
			found, err := entryTestRead(t, root, leaf)
			if err != nil {
				t.Fatalf("V3 a directory gave an error: %v", err)
			}
			if found != (installationEntryFound{kind: installationEntryForeign}) {
				t.Fatal("V3 a directory was not refused as foreign")
			}
		})
	}
	for _, row := range []struct{ name, text string }{
		{"absolute", "/" + entryTestText},
		{"parent", entryTestGeneration + "/../stable-2-0123456789abcdef/host"},
		{"leading_parent", "../cell/" + entryTestText},
		{"doubled_slash", entryTestGeneration + "//service_host/witself-service-host"},
		{"trailing_slash", entryTestText + "/"},
		{"current_directory", "./" + entryTestText},
		{"other_first_part", "programs/stable-1-0123456789abcdef/service_host/witself-service-host"},
		{"other_second_part", "payload/current/service_host/witself-service-host"},
		{"second_part_with_suffix", entryTestGeneration + ".old/service_host/witself-service-host"},
		{"two_parts", entryTestGeneration},
	} {
		t.Run("V4/"+row.name, func(t *testing.T) {
			root := installationParent(t)
			entryTestLink(t, root, installationEntryName, row.text)
			found, err := entryTestRead(t, root, installationEntryName)
			if err != nil {
				t.Fatalf("V4 %s gave an error: %v", row.name, err)
			}
			if found.kind != installationEntryShapeless {
				t.Fatalf("V4 %s was classified %d, want a link without the shape", row.name, found.kind)
			}
			if found.text != row.text {
				t.Fatalf("V4 %s lost its text", row.name)
			}
		})
	}
	t.Run("V4/length", func(t *testing.T) {
		prefix := entryTestGeneration + "/service_host/"
		for _, row := range []struct {
			size int
			kind installationEntryKind
		}{
			{1023, installationEntryValid},
			{1024, installationEntryValid},
			{1025, installationEntryShapeless},
			{1026, installationEntryShapeless},
			{3000, installationEntryShapeless},
		} {
			text := prefix + strings.Repeat("a", row.size-len(prefix))
			if installationEntryShape(text) != (row.kind == installationEntryValid) {
				t.Fatalf("V4 the shape of a text of %d bytes was judged wrongly", row.size)
			}
			root := installationParent(t)
			if !entryTestLongLink(t, root, text) {
				continue
			}
			found, err := entryTestRead(t, root, installationEntryName)
			if err != nil {
				t.Fatalf("V4 a text of %d bytes gave an error: %v", row.size, err)
			}
			if found.kind != row.kind {
				t.Fatalf("V4 a text of %d bytes was classified %d, want %d", row.size, found.kind, row.kind)
			}
		}
	})
	t.Run("V5/missing", func(t *testing.T) {
		root := installationParent(t)
		entryTestLink(t, root, installationEntryName, entryTestText)
		if found, err := entryTestRead(t, root, installationEntryName); err != nil || found.kind != installationEntryValid {
			t.Fatal("V5 a missing target changed the result")
		}
	})
	t.Run("V5/directory", func(t *testing.T) {
		root := installationParent(t)
		requireInstallationPublishFixture(t, os.MkdirAll(filepath.Join(root, entryTestText), 0700))
		entryTestLink(t, root, installationEntryName, entryTestText)
		if found, err := entryTestRead(t, root, installationEntryName); err != nil || found.kind != installationEntryValid {
			t.Fatal("V5 a directory as the target changed the result")
		}
	})
	t.Run("V5/loop", func(t *testing.T) {
		root := installationParent(t)
		requireInstallationPublishFixture(t, os.MkdirAll(filepath.Join(root, filepath.Dir(entryTestText)), 0700))
		entryTestLink(t, root, entryTestText, "../../../"+installationEntryName)
		entryTestLink(t, root, installationEntryName, entryTestText)
		if _, err := os.Stat(filepath.Join(root, installationEntryName)); !errors.Is(err, unix.ELOOP) {
			t.Fatal("V5 the fixture does not lead back to the entry")
		}
		if found, err := entryTestRead(t, root, installationEntryName); err != nil || found.kind != installationEntryValid {
			t.Fatal("V5 a target that leads back to the entry changed the result")
		}
	})
	t.Run("V6/mode", func(t *testing.T) {
		root := installationParent(t)
		entryTestLink(t, root, installationEntryName, entryTestText)
		requireInstallationPublishFixture(t, os.Chmod(root, 0750))
		if _, err := entryTestRead(t, root, installationEntryName); err != ReasonEntryInvalid {
			t.Fatalf("V6 a root of mode 0750 gave %v, want entry_invalid", err)
		}
	})
	t.Run("V6/closed", func(t *testing.T) {
		dir, err := os.Open(installationParent(t))
		requireInstallationPublishFixture(t, err)
		requireInstallationPublishFixture(t, dir.Close())
		if _, err := readInstallationEntry(dir, installationEntryName); err != ReasonStateIO {
			t.Fatalf("V6 an unusable root handle gave %v, want state_io", err)
		}
	})
}

func TestInstallationEntryPublication(t *testing.T) {
	published := []string{"entry link", "entry rename", "entry sync"}
	requirePublished := func(t *testing.T, root, want string) {
		t.Helper()
		if text, _ := entryTestLeaf(t, root, installationEntryName); text != want {
			t.Fatal("the leaf does not hold the published text")
		}
		if _, exists := entryTestLeaf(t, root, installationEntryTemporary); exists {
			t.Fatal("the publication left its temporary name")
		}
	}
	t.Run("P1", func(t *testing.T) {
		root := installedRoot(t)
		steps, err := entryTestPublish(t, root, nil, entryTestText, nil)
		if err != nil {
			t.Fatalf("P1 the first publication failed: %v", err)
		}
		if !slices.Equal(steps, published) {
			t.Fatalf("P1 announced %q", steps)
		}
		requirePublished(t, root, entryTestText)
		found, err := entryTestRead(t, root, installationEntryName)
		if err != nil || found.kind != installationEntryValid {
			t.Fatal("P1 the validator does not accept the published leaf")
		}
	})
	expected, shapeless := entryTestText, entryTestShapeless
	for _, row := range []struct {
		name     string
		leaf     string // empty for no leaf
		expected *string
	}{
		{"P2", entryTestText, nil},
		{"P4", entryTestNext, &expected},
		{"P5", "", &expected},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := installedRoot(t)
			if row.leaf != "" {
				entryTestLink(t, root, installationEntryName, row.leaf)
			}
			before := installationSnapshot(t, root)
			steps, err := entryTestPublish(t, root, row.expected, entryTestNext, nil)
			if err != ReasonEntryInvalid {
				t.Fatalf("%s an unexpected leaf gave %v, want entry_invalid", row.name, err)
			}
			if len(steps) != 0 {
				t.Fatalf("%s announced %q before it refused", row.name, steps)
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
	for name, text := range map[string]*string{"valid": &expected, "shapeless": &shapeless} {
		t.Run("P3/"+name, func(t *testing.T) {
			root := installedRoot(t)
			entryTestLink(t, root, installationEntryName, *text)
			steps, err := entryTestPublish(t, root, text, entryTestNext, nil)
			if err != nil {
				t.Fatalf("P3 replacing the expected text failed: %v", err)
			}
			if !slices.Equal(steps, published) {
				t.Fatalf("P3 announced %q", steps)
			}
			requirePublished(t, root, entryTestNext)
		})
	}
	for name, left := range map[string]string{"valid": entryTestNext, "shapeless": entryTestShapeless} {
		t.Run("P6/"+name, func(t *testing.T) {
			root := installedRoot(t)
			entryTestLink(t, root, installationEntryTemporary, left)
			steps, err := entryTestPublish(t, root, nil, entryTestText, nil)
			if err != nil {
				t.Fatalf("P6 a leftover link stopped the publication: %v", err)
			}
			if !slices.Equal(steps, append([]string{"entry clear"}, published...)) {
				t.Fatalf("P6 announced %q", steps)
			}
			requirePublished(t, root, entryTestText)
		})
	}
	for _, kind := range []string{"file", "directory"} {
		t.Run("P7/"+kind, func(t *testing.T) {
			root := installedRoot(t)
			entryTestLink(t, root, installationEntryName, entryTestText)
			path := filepath.Join(root, installationEntryTemporary)
			if kind == "file" {
				requireInstallationPublishFixture(t, os.WriteFile(path, nil, 0600))
			} else {
				requireInstallationPublishFixture(t, os.Mkdir(path, 0700))
			}
			before := installationSnapshot(t, root)
			steps, err := entryTestPublish(t, root, &expected, entryTestNext, nil)
			if err != ReasonEntryInvalid {
				t.Fatalf("P7 a %s at the temporary name gave %v, want entry_invalid", kind, err)
			}
			if len(steps) != 0 {
				t.Fatalf("P7 announced %q before it refused", steps)
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
	for _, row := range []struct {
		step            string
		leaf, temporary string
	}{
		{"entry clear", entryTestText, entryTestLeftover},
		{"entry link", entryTestText, ""},
		{"entry rename", entryTestText, entryTestNext},
		{"entry sync", entryTestNext, ""},
	} {
		t.Run("P8/"+strings.TrimPrefix(row.step, "entry "), func(t *testing.T) {
			root := installedRoot(t)
			entryTestLink(t, root, installationEntryName, entryTestText)
			if row.step == "entry clear" {
				entryTestLink(t, root, installationEntryTemporary, entryTestLeftover)
			}
			// Moving the root makes the ownership check of this step refuse. The
			// held handle would still reach the moved tree if the step went on.
			aside := root + ".aside"
			steps, err := entryTestPublish(t, root, &expected, entryTestNext, func(step string) {
				if step == row.step {
					requireInstallationPublishFixture(t, os.Rename(root, aside))
				}
			})
			requireInstallationPublishFixture(t, os.Rename(aside, root))
			if err != ReasonInstallationInvalid {
				t.Fatalf("P8 %s returned %v, want the session's refusal", row.step, err)
			}
			if len(steps) == 0 || steps[len(steps)-1] != row.step {
				t.Fatalf("P8 %s did not end the publication: %q", row.step, steps)
			}
			leaf, _ := entryTestLeaf(t, root, installationEntryName)
			if leaf != row.leaf {
				t.Fatalf("P8 %s left the wrong text at the leaf", row.step)
			}
			if temporary, _ := entryTestLeaf(t, root, installationEntryTemporary); temporary != row.temporary {
				t.Fatalf("P8 %s left the wrong text at the temporary name", row.step)
			}
			if err := openTestRemoval(t, root).Check(); err != nil {
				t.Fatalf("P8 removal refuses the root after %s: %v", row.step, err)
			}
			if _, err := entryTestPublish(t, root, &leaf, entryTestNext, nil); err != nil {
				t.Fatalf("P8 the second publication after %s failed: %v", row.step, err)
			}
			requirePublished(t, root, entryTestNext)
		})
	}
	t.Run("P9", func(t *testing.T) {
		root := installedRoot(t)
		_, err := entryTestPublish(t, root, nil, entryTestText, func(step string) {
			if step == "entry sync" {
				requireInstallationPublishFixture(t, os.Remove(filepath.Join(root, installationEntryName)))
				entryTestLink(t, root, installationEntryName, entryTestNext)
			}
		})
		if err != ReasonEntryInvalid {
			t.Fatalf("P9 a leaf swapped before the readback gave %v, want entry_invalid", err)
		}
	})
	t.Run("P10", func(t *testing.T) {
		root := installedRoot(t)
		entryTestLink(t, root, installationEntryTemporary, entryTestText)
		before := installationSnapshot(t, root)
		steps, err := entryTestPublish(t, root, nil, entryTestShapeless, nil)
		if err != ReasonEntryInvalid {
			t.Fatalf("P10 a text without the shape gave %v, want entry_invalid", err)
		}
		if len(steps) != 0 {
			t.Fatalf("P10 announced %q before it refused", steps)
		}
		requireUnchangedInstallation(t, root, before)
	})
	t.Run("P11", func(t *testing.T) {
		root := installedRoot(t)
		entryTestLink(t, root, installationEntryTemporary, entryTestText)
		before := installationSnapshot(t, root)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		steps, err := entryTestSteps(t, root, nil, func(s *writerSession) error {
			_, err := publishInstallationEntry(ctx, s, nil, entryTestText)
			return err
		})
		if err != ReasonStateIO {
			t.Fatalf("P11 a cancelled context gave %v, want state_io", err)
		}
		if len(steps) != 0 {
			t.Fatalf("P11 announced %q after the cancellation", steps)
		}
		requireUnchangedInstallation(t, root, before)
	})
}

func TestGuardedInstallationEntryReplacement(t *testing.T) {
	for _, row := range []struct {
		name, step, leaf, temporary string
		absent                      bool
	}{
		{"changed_old", "entry rename", installationEntryName, "", false},
		{"new_at_absent", "entry rename", installationEntryName, "", true},
		{"changed_temporary", "entry rename", installationEntryTemporary, "", false},
		{"changed_before_clear", "entry clear", installationEntryTemporary, entryTestLeftover, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := installedRoot(t)
			var expected *string
			if !row.absent {
				old := entryTestText
				expected = &old
				entryTestLink(t, root, installationEntryName, old)
			}
			if row.temporary != "" {
				entryTestLink(t, root, installationEntryTemporary, row.temporary)
			}
			_, err := entryTestSteps(t, root, nil, func(s *writerSession) error {
				_, err := writeInstallationEntry(t.Context(), s, expected, entryTestNext, func(step string) error {
					if step == row.step {
						leaf := filepath.Join(root, row.leaf)
						if !row.absent {
							requireInstallationPublishFixture(t, os.Remove(leaf))
						}
						requireInstallationPublishFixture(t, os.WriteFile(leaf, []byte("foreign"), 0600))
					}
					return nil
				})
				return err
			})
			if err != ReasonEntryInvalid {
				t.Fatalf("substituted publication name gave %v, want entry_invalid", err)
			}
			got, err := os.ReadFile(filepath.Join(root, row.leaf))
			if err != nil || string(got) != "foreign" {
				t.Fatal("the publication changed the substituted file")
			}
		})
	}
}

func entryTestActivated(t *testing.T) (string, string) {
	t.Helper()
	root, g, clock := payloadFixture(t)
	_, _, err := Activate(t.Context(), root, g.Name, clock)
	requireInstallationPublishFixture(t, err)
	return root, "payload/" + g.Name + "/" + g.Host
}

func TestInstallationEntryRepublish(t *testing.T) {
	republish := func(t *testing.T, root string) ([]string, error) {
		t.Helper()
		return entryTestSteps(t, root, nil, func(s *writerSession) error {
			_, err := republishInstallationEntry(t.Context(), s)
			return err
		})
	}
	requireLeaf := func(t *testing.T, root, want string) {
		t.Helper()
		if text, _ := entryTestLeaf(t, root, installationEntryName); text != want {
			t.Fatal("the entry does not name the activated generation")
		}
	}
	t.Run("R1", func(t *testing.T) {
		root, want := entryTestActivated(t)
		steps, err := republish(t, root)
		if err != nil {
			t.Fatalf("R1 a missing entry was not published: %v", err)
		}
		if !slices.Equal(steps, []string{"entry link", "entry rename", "entry sync"}) {
			t.Fatalf("R1 announced %q", steps)
		}
		requireLeaf(t, root, want)
	})
	t.Run("R2", func(t *testing.T) {
		root, want := entryTestActivated(t)
		entryTestLink(t, root, installationEntryName, want)
		before := entryTestStat(t, root, installationEntryName)
		steps, err := republish(t, root)
		if err != nil {
			t.Fatalf("R2 a right entry was refused: %v", err)
		}
		if len(steps) != 0 {
			t.Fatalf("R2 a right entry was published again: %q", steps)
		}
		if after := entryTestStat(t, root, installationEntryName); after.Ino != before.Ino || after.Ctim != before.Ctim {
			t.Fatal("R2 the right entry is not the same link as before")
		}
	})
	t.Run("R3", func(t *testing.T) {
		root, first, next := handoffSupersededFixture(t)
		entryTestLink(t, root, installationEntryName, "payload/"+first.Name+"/"+first.Host)
		if _, err := republish(t, root); err != nil {
			t.Fatalf("R3 an entry for the superseded generation was not replaced: %v", err)
		}
		requireLeaf(t, root, "payload/"+next.Name+"/"+next.Host)
	})
	// The long text is more than the validator reads.
	for name, text := range map[string]string{"short": entryTestShapeless, "long": strings.Repeat("a", 1800)} {
		t.Run("R4/"+name, func(t *testing.T) {
			root, want := entryTestActivated(t)
			if !entryTestLongLink(t, root, text) {
				return
			}
			if _, err := republish(t, root); err != nil {
				t.Fatalf("R4 a link without the shape was not replaced: %v", err)
			}
			requireLeaf(t, root, want)
		})
	}
	t.Run("R5", func(t *testing.T) {
		root, _ := entryTestActivated(t)
		requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, installationEntryName), nil, 0600))
		before := installationSnapshot(t, root)
		if _, err := republish(t, root); err != ReasonEntryInvalid {
			t.Fatalf("R5 a regular file at the leaf gave %v, want entry_invalid", err)
		}
		requireUnchangedInstallation(t, root, before)
	})
	t.Run("R6", func(t *testing.T) {
		// One generation is activated, so only the pending one can refuse.
		root, first, next := handoffSupersededFixture(t)
		j, err := loadHandoff(root)
		requireInstallationPublishFixture(t, err)
		funnelSetHandoffRow(&j, first.Name, "activating")
		requireInstallationPublishFixture(t, fixtureSaveHandoff(t, root, &j))
		if j.Generations[next.Name].State != "activated" {
			t.Fatal("R6 the fixture has no activated generation")
		}
		before := installationSnapshot(t, root)
		if _, err := republish(t, root); err != ReasonHandoffTransition {
			t.Fatalf("R6 a pending activation gave %v, want handoff_transition_invalid", err)
		}
		requireUnchangedInstallation(t, root, before)
	})
	for name, fixture := range map[string]func(*testing.T) string{
		"empty": installedRoot,
		"staged": func(t *testing.T) string {
			root, _, _ := payloadFixture(t)
			return root
		},
	} {
		t.Run("R7/"+name, func(t *testing.T) {
			root := fixture(t)
			before := installationSnapshot(t, root)
			if _, err := republish(t, root); err != ReasonHandoffTransition {
				t.Fatalf("R7 a root without an activated generation gave %v, want handoff_transition_invalid", err)
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
	t.Run("R8", func(t *testing.T) {
		root, want := entryTestActivated(t)
		if _, err := Republish(t.Context(), root, testInstallationID, allowRepublish); err != nil {
			t.Fatalf("R8 the operation did not publish a missing entry: %v", err)
		}
		requireLeaf(t, root, want)
		before := entryTestStat(t, root, installationEntryName)
		if _, err := Republish(t.Context(), root, testInstallationID, allowRepublish); err != nil {
			t.Fatalf("R8 the operation refused a right entry: %v", err)
		}
		if after := entryTestStat(t, root, installationEntryName); after.Ino != before.Ino || after.Ctim != before.Ctim {
			t.Fatal("R8 the operation replaced a right entry")
		}
		s, err := openWriterSession(t.Context(), root)
		requireInstallationPublishFixture(t, err)
		_, err = Republish(t.Context(), root, testInstallationID, allowRepublish)
		requireInstallationPublishFixture(t, s.close())
		if err != ReasonInstallationBusy {
			t.Fatalf("R8 a root with held fences gave %v, want installation_busy", err)
		}
	})
	t.Run("R9", func(t *testing.T) {
		root, want := entryTestActivated(t)
		entryTestLink(t, root, installationEntryName, want)
		entryTestLink(t, root, installationEntryTemporary, entryTestShapeless)
		before := installationSnapshot(t, root)
		steps, err := republish(t, root)
		if err != nil {
			t.Fatalf("R9 a leftover beside a right entry was refused: %v", err)
		}
		if len(steps) != 0 {
			t.Fatalf("R9 a leftover beside a right entry was cleared: %q", steps)
		}
		requireUnchangedInstallation(t, root, before)
	})
	t.Run("R10", func(t *testing.T) {
		root, want := entryTestActivated(t)
		name := strings.Split(want, "/")[1]
		requireInstallationPublishFixture(t, os.Chmod(filepath.Join(root, "payload", name), 0700))
		_, loadErr := LoadGeneration(root, name)
		before := installationSnapshot(t, root)
		if _, err := republish(t, root); loadErr == nil || err != loadErr {
			t.Fatalf("R10 an unloadable generation gave %v, want the loader's own %v", err, loadErr)
		}
		requireUnchangedInstallation(t, root, before)
	})
}

// The two names as a caller sees them in RepublishResult.Leaf.
const (
	entryTestLeafEntry     = "witself-service-host"
	entryTestLeafTemporary = ".witself-service-host.next"
)

func TestInstallationEntryResult(t *testing.T) {
	require := func(t *testing.T, got RepublishResult, err error, want RepublishResult, reason error) {
		t.Helper()
		if err != reason {
			t.Fatalf("the republication gave %v, want %v", err, reason)
		}
		if got != want {
			t.Fatalf("the result is %+v, want %+v", got, want)
		}
	}
	requireEntry := func(t *testing.T, root, want string) {
		t.Helper()
		if text, _ := entryTestLeaf(t, root, installationEntryName); text != want {
			t.Fatal("the entry does not name the activated generation")
		}
	}
	file := func(t *testing.T, root, leaf string) {
		t.Helper()
		requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, leaf), nil, 0600))
	}
	// republish runs the step of Republish in a session of its own, with an
	// observer that Republish itself does not offer.
	republish := func(t *testing.T, root string, at func(string)) (result RepublishResult, err error) {
		t.Helper()
		_, err = entryTestSteps(t, root, at, func(s *writerSession) (err error) {
			result, err = republishInstallationEntry(t.Context(), s)
			return err
		})
		return result, err
	}
	written := RepublishResult{Written: true, MayHaveWritten: true}
	marked := RepublishResult{MayHaveWritten: true}

	t.Run("T1", func(t *testing.T) {
		root, want := entryTestActivated(t)
		entryTestLink(t, root, installationEntryName, want)
		before := installationSnapshot(t, root)
		got, err := Republish(t.Context(), root, testInstallationID, allowRepublish)
		require(t, got, err, RepublishResult{Right: true}, nil)
		requireUnchangedInstallation(t, root, before)
	})
	t.Run("T2", func(t *testing.T) {
		root, want := entryTestActivated(t)
		got, err := Republish(t.Context(), root, testInstallationID, allowRepublish)
		require(t, got, err, written, nil)
		requireEntry(t, root, want)
	})
	t.Run("T3", func(t *testing.T) {
		root, first, next := handoffSupersededFixture(t)
		entryTestLink(t, root, installationEntryName, "payload/"+first.Name+"/"+first.Host)
		got, err := Republish(t.Context(), root, testInstallationID, allowRepublish)
		require(t, got, err, written, nil)
		requireEntry(t, root, "payload/"+next.Name+"/"+next.Host)
	})
	for name, leaf := range map[string]string{"T4": entryTestLeafEntry, "T5": entryTestLeafTemporary} {
		t.Run(name, func(t *testing.T) {
			root, _ := entryTestActivated(t)
			file(t, root, leaf)
			before := installationSnapshot(t, root)
			got, err := Republish(t.Context(), root, testInstallationID, allowRepublish)
			require(t, got, err, RepublishResult{Leaf: leaf}, ReasonEntryInvalid)
			requireUnchangedInstallation(t, root, before)
		})
	}
	t.Run("T6", func(t *testing.T) {
		root, want := entryTestActivated(t)
		entryTestLink(t, root, installationEntryName, want)
		file(t, root, entryTestLeafTemporary)
		before := installationSnapshot(t, root)
		got, err := Republish(t.Context(), root, testInstallationID, allowRepublish)
		require(t, got, err, RepublishResult{Right: true}, nil)
		requireUnchangedInstallation(t, root, before)
	})

	// Only what stands at one of the two names is a leaf to remove by hand. The
	// other causes of the same reason name none.
	expected := entryTestText
	for _, row := range []struct {
		name     string
		foreign  bool // what replaced the entry after the read is no link
		expected *string
	}{{"changed", false, &expected}, {"appeared", false, nil}, {"foreign", true, nil}} {
		t.Run("T7/"+row.name, func(t *testing.T) {
			root, _ := entryTestActivated(t)
			if row.foreign {
				file(t, root, installationEntryName)
			} else {
				entryTestLink(t, root, installationEntryName, entryTestLeftover)
			}
			before := installationSnapshot(t, root)
			var got RepublishResult
			_, err := entryTestSteps(t, root, nil, func(s *writerSession) (err error) {
				got, err = publishInstallationEntry(t.Context(), s, row.expected, entryTestNext)
				return err
			})
			require(t, got, err, RepublishResult{}, ReasonEntryInvalid)
			requireUnchangedInstallation(t, root, before)
		})
	}
	t.Run("T7/readback", func(t *testing.T) {
		root, _ := entryTestActivated(t)
		got, err := republish(t, root, func(step string) {
			if step == "entry sync" {
				requireInstallationPublishFixture(t, os.Remove(filepath.Join(root, installationEntryName)))
				file(t, root, installationEntryName)
			}
		})
		require(t, got, err, marked, ReasonEntryInvalid)
	})

	// The mark stands from the point where the first change is about to run.
	for _, row := range []struct {
		step     string
		leftover bool
		want     RepublishResult
	}{
		{"entry link", false, RepublishResult{}},
		{"entry rename", false, marked},
		{"entry sync", false, marked},
		{"entry clear", true, RepublishResult{}},
		{"entry link", true, marked},
		{"entry rename", true, marked},
		{"entry sync", true, marked},
	} {
		name := "T8/" + strings.TrimPrefix(row.step, "entry ")
		if row.leftover {
			name += "_leftover"
		}
		t.Run(name, func(t *testing.T) {
			root, _ := entryTestActivated(t)
			if row.leftover {
				entryTestLink(t, root, installationEntryTemporary, entryTestLeftover)
			}
			// As in P8, a moved root makes the session refuse at this step.
			aside := root + ".aside"
			got, err := republish(t, root, func(step string) {
				if step == row.step {
					requireInstallationPublishFixture(t, os.Rename(root, aside))
				}
			})
			requireInstallationPublishFixture(t, os.Rename(aside, root))
			require(t, got, err, row.want, ReasonInstallationInvalid)
		})
	}
	t.Run("T8/clear_fails", func(t *testing.T) {
		root, _ := entryTestActivated(t)
		entryTestLink(t, root, installationEntryTemporary, entryTestLeftover)
		got, err := republish(t, root, func(step string) {
			if step == "entry clear" {
				requireInstallationPublishFixture(t, os.Remove(filepath.Join(root, installationEntryTemporary)))
			}
		})
		require(t, got, err, marked, ReasonStateIO)
	})
	t.Run("T8/link_fails", func(t *testing.T) {
		root, _ := entryTestActivated(t)
		got, err := republish(t, root, func(step string) {
			if step == "entry link" {
				file(t, root, installationEntryTemporary)
			}
		})
		require(t, got, err, marked, ReasonStateIO)
	})

	// The session's closing check can still fail after the step has succeeded.
	// Republish has no seam for that: this row runs its step in a session of its
	// own and hands both answers to the function that Republish ends with.
	for name, right := range map[string]bool{"written": false, "right": true} {
		t.Run("T9/"+name, func(t *testing.T) {
			root, text := entryTestActivated(t)
			step, want := written, marked
			if right {
				entryTestLink(t, root, installationEntryName, text)
				step, want = RepublishResult{Right: true}, RepublishResult{}
			}
			var got RepublishResult
			err := withWriterSession(t.Context(), root, func(s *writerSession) error {
				var err error
				got, err = republishInstallationEntry(t.Context(), s)
				require(t, got, err, step, nil)
				requireInstallationPublishFixture(t, s.fences.guards[0].Close())
				return nil
			})
			require(t, republishOutcome(got, err), err, want, ReasonInstallationInvalid)
			requireEntry(t, root, text)
		})
	}
	// The rows above call that function themselves. This one reads that Republish
	// ends with it too, and does not hand out the step's own result.
	t.Run("T9/source", func(t *testing.T) {
		var returns []string
		ast.Inspect(entrySourceFunc(entrySourceFiles(t)["entry_unix.go"], "Republish").Body, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.FuncLit:
				return false // the session's body
			case *ast.ReturnStmt:
				returns = append(returns, handoffGuardSyntax(node))
			}
			return true
		})
		if want := []string{"return result, ReasonStateIO", "return republishOutcome(result, err), err"}; !slices.Equal(returns, want) {
			t.Fatalf("Republish returns %q, want %q", returns, want)
		}
	})
	t.Run("T9/leaf", func(t *testing.T) {
		blocked := RepublishResult{Leaf: entryTestLeafEntry}
		require(t, republishOutcome(blocked, ReasonEntryInvalid), nil, blocked, nil)
	})

	for name, outdated := range map[string]bool{"current": false, "outdated": true} {
		t.Run("T10/"+name, func(t *testing.T) {
			root, _ := entryTestActivated(t)
			if outdated {
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, "payload", "handoff.json"), []byte(`{"version":1,"revision":3,"generations":{}}`+"\n"), 0600))
			}
			before := installationSnapshot(t, root)
			got, err := Republish(t.Context(), root, "lc_ponmlkjihgfedcba", allowRepublish)
			require(t, got, err, RepublishResult{}, ReasonInstallationInvalid)
			requireUnchangedInstallation(t, root, before)
			if outdated {
				got, err := Republish(t.Context(), root, testInstallationID, allowRepublish)
				require(t, got, err, RepublishResult{}, ReasonInstallationOutdated)
				requireUnchangedInstallation(t, root, before)
			}
		})
	}
	// The open of the session, its fences and the admission look at the context
	// too, so this row cannot show that Republish looks first.
	t.Run("T11", func(t *testing.T) {
		root, _ := entryTestActivated(t)
		before := installationSnapshot(t, root)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		got, err := Republish(ctx, root, testInstallationID, allowRepublish)
		require(t, got, err, RepublishResult{}, ReasonStateIO)
		requireUnchangedInstallation(t, root, before)
	})
}

func TestRepublishCheck(t *testing.T) {
	refusal := errors.New("republication check refused")
	for _, row := range []struct {
		name         string
		id           string
		outdated     bool
		foreignEntry bool
		stopAt       int
		wantCalls    int
		wantErr      error
		entryRight   bool
		bindingRight bool
		entryWritten bool
	}{
		{name: "nil", id: testInstallationID, wantErr: ReasonStateIO},
		{name: "identity_first", id: "lc_ponmlkjihgfedcba", stopAt: 1, wantErr: ReasonInstallationInvalid},
		{name: "admission_first", id: testInstallationID, outdated: true, stopAt: 1, wantErr: ReasonInstallationOutdated},
		{name: "before_look", id: testInstallationID, foreignEntry: true, stopAt: 1, wantCalls: 1, wantErr: refusal},
		{name: "before_entry", id: testInstallationID, stopAt: 2, wantCalls: 2, wantErr: refusal},
		{name: "before_binding", id: testInstallationID, stopAt: 3, wantCalls: 3, wantErr: refusal, entryWritten: true},
		{name: "binding_only", id: testInstallationID, stopAt: 2, wantCalls: 2, wantErr: refusal, entryRight: true},
		{name: "healthy", id: testInstallationID, wantCalls: 2, entryRight: true, bindingRight: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			defer func() {
				if p := recover(); p != nil {
					t.Fatalf("the republication panicked instead of refusing: %v", p)
				}
			}()
			c := newBindingTestCell(t)
			entry, binding := entryMissing, bindingTestStale
			if row.entryRight {
				entry = entryRight
			}
			if row.bindingRight {
				binding = bindingTestEncode(t, c.pair)
			}
			c.reset(t, entry, binding, "")
			if row.outdated {
				path := filepath.Join(c.root, "payload", "handoff.json")
				requireInstallationPublishFixture(t, os.WriteFile(path, []byte(`{"version":1,"revision":3,"generations":{}}`+"\n"), 0600))
			}
			if row.foreignEntry {
				path := filepath.Join(c.root, installationEntryName)
				requireInstallationPublishFixture(t, os.WriteFile(path, []byte("foreign entry"), 0600))
			}
			before := installationSnapshot(t, c.root)
			ctx := t.Context()
			calls := 0
			var check func(context.Context) error
			if row.name != "nil" {
				check = func(gotCtx context.Context) error {
					calls++
					if gotCtx != ctx {
						t.Fatal("the check did not get the caller's context")
					}
					session, err := openWriterSession(ctx, c.root)
					if session != nil {
						requireInstallationPublishFixture(t, session.close())
					}
					if err != ReasonInstallationBusy {
						t.Fatalf("an overlapping writer session returned %v, want %v", err, ReasonInstallationBusy)
					}
					if calls == row.stopAt {
						return refusal
					}
					return nil
				}
			}
			got, err := Republish(ctx, c.root, row.id, check)
			want := RepublishResult{Right: row.entryRight, Written: row.entryWritten, MayHaveWritten: row.entryWritten, BindingRight: row.bindingRight}
			if (row.entryRight || row.entryWritten) && row.wantErr != nil {
				want.BindingDue, want.BindingRefused = true, true
			}
			bindingTestRequire(t, got, err, want, row.wantErr)
			if calls != row.wantCalls {
				t.Fatalf("the check ran %d times, want %d", calls, row.wantCalls)
			}
			if row.entryWritten {
				if got, _ := entryTestLeaf(t, c.root, installationEntryName); got != c.text {
					t.Fatal("the entry was not written before the binding check")
				}
				bindingTestOnly(t, c.root, before, installationEntryName)
			} else {
				requireUnchangedInstallation(t, c.root, before)
			}
		})
	}
}

func TestRepublishCheckSource(t *testing.T) {
	const step = "republishInstallationEntry"
	check := func(files map[string]*ast.File) string {
		if got := bindingSourceUsers(files, step); !slices.Equal(got, []string{"entry_unix.go Republish"}) {
			return "the republication step has another reference"
		}
		for _, call := range entrySourceCalls(entrySourceFunc(files["entry_unix.go"], "Republish").Body) {
			if entrySourceName(call.Fun) == step && handoffGuardSyntax(call) == step+"(ctx, s, check)" {
				return ""
			}
		}
		return "Republish does not pass its check to the publication step"
	}
	files := entrySourceFiles(t)
	if got := check(files); got != "" {
		t.Fatal(got)
	}
	for _, row := range []struct {
		name, file, source, want string
	}{
		{"alternate_path", "extra.go", "var step = republishInstallationEntry", "the republication step has another reference"},
		{"dropped_check", "entry_unix.go", "func Republish() { republishInstallationEntry(ctx, s) }", "Republish does not pass its check to the publication step"},
	} {
		t.Run(row.name, func(t *testing.T) {
			mutated := maps.Clone(files)
			mutated[row.file] = entrySourceParse(t, row.file, "package trust\n"+row.source)
			if got := check(mutated); got != row.want {
				t.Fatalf("the source check returned %q, want %q", got, row.want)
			}
		})
	}
}

func TestInstallationEntryRemoval(t *testing.T) {
	names := []string{installationEntryName, installationEntryTemporary}
	for _, row := range []struct {
		name   string
		leaves []string
		target bool
	}{
		{"leaf", names[:1], true},
		{"temporary", names[1:], true},
		{"both", names, true},
		{"missing_target", names[:1], false},
	} {
		t.Run("D1/"+row.name, func(t *testing.T) {
			root := installedRoot(t)
			if row.target {
				requireInstallationPublishFixture(t, os.MkdirAll(filepath.Join(root, filepath.Dir(entryTestText)), 0700))
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, entryTestText), nil, 0700))
			}
			for _, leaf := range row.leaves {
				entryTestLink(t, root, leaf, entryTestText)
			}
			if err := openTestRemoval(t, root).Check(); err != nil {
				t.Fatalf("D1 removal refuses %s: %v", row.name, err)
			}
		})
	}
	for _, leaf := range names {
		for _, kind := range []string{"file", "directory", "shapeless"} {
			t.Run("D2/"+leaf+"/"+kind, func(t *testing.T) {
				root := installedRoot(t)
				path := filepath.Join(root, leaf)
				switch kind {
				case "file":
					requireInstallationPublishFixture(t, os.WriteFile(path, nil, 0600))
				case "directory":
					requireInstallationPublishFixture(t, os.Mkdir(path, 0700))
				case "shapeless":
					entryTestLink(t, root, leaf, entryTestShapeless)
				}
				if err := openTestRemoval(t, root).Check(); err != ReasonInstallationForeign {
					t.Fatalf("D2 a %s at %s gave %v, want installation_foreign", kind, leaf, err)
				}
			})
		}
	}
	for cut := 1; cut <= 2; cut++ {
		t.Run(fmt.Sprintf("D4/%d", cut), func(t *testing.T) {
			root := installedRoot(t)
			for _, leaf := range names {
				entryTestLink(t, root, leaf, entryTestText)
			}
			r := openTestRemoval(t, root)
			requireInstallationPublishFixture(t, r.Lock(t.Context()))
			r.before = func(step int) error {
				if step == cut {
					return ReasonStateIO
				}
				return nil
			}
			if r.Delete() == nil {
				t.Fatalf("D4 the removal did not stop before step %d", cut)
			}
			requireInstallationPublishFixture(t, r.Close())
			for _, leaf := range names {
				if _, exists := entryTestLeaf(t, root, leaf); exists != (cut == 1) {
					t.Fatalf("D4 wrong lifetime of %s before step %d", leaf, cut)
				}
			}
			next := openTestRemoval(t, root)
			if err := next.Check(); err != nil {
				t.Fatalf("D4 the removal stopped before step %d is not admitted again: %v", cut, err)
			}
			requireInstallationPublishFixture(t, next.Lock(t.Context()))
			if err := next.Delete(); err != nil {
				t.Fatalf("D4 the removal stopped before step %d was not finished: %v", cut, err)
			}
			if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("D4 the removal stopped before step %d left the root", cut)
			}
		})
	}
}

func entrySourceParse(t *testing.T, name string, source any) *ast.File {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("could not parse a source file (%T)", err)
	}
	return file
}

// entrySourceFiles returns every non-test file of the package, whatever its
// build constraint is.
func entrySourceFiles(t *testing.T) map[string]*ast.File {
	t.Helper()
	names, err := filepath.Glob("*.go")
	requireInstallationPublishFixture(t, err)
	files := map[string]*ast.File{}
	for _, name := range names {
		if !strings.HasSuffix(name, "_test.go") {
			files[name] = entrySourceParse(t, name, nil)
		}
	}
	return files
}

func entrySourceFunc(file *ast.File, name string) *ast.FuncDecl {
	for _, declaration := range file.Decls {
		if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Name.Name == name && fn.Body != nil {
			return fn
		}
	}
	return nil
}

// entrySourceName spells an identifier or a chain of selectors.
func entrySourceName(node ast.Expr) string {
	switch node := node.(type) {
	case *ast.Ident:
		return node.Name
	case *ast.SelectorExpr:
		return entrySourceName(node.X) + "." + node.Sel.Name
	}
	return ""
}

func entrySourceCalls(node ast.Node) []*ast.CallExpr {
	var calls []*ast.CallExpr
	ast.Inspect(node, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			calls = append(calls, call)
		}
		return true
	})
	return calls
}

// entrySourceOrder lists the session's calls in InstallGeneration, in order.
func entrySourceOrder(file *ast.File) []string {
	order := []string{}
	install := entrySourceFunc(file, "InstallGeneration")
	if install == nil {
		return order
	}
	for _, call := range entrySourceCalls(install.Body) {
		if entrySourceName(call.Fun) != "withWriterSession" || len(call.Args) != 3 {
			continue
		}
		session, ok := call.Args[2].(*ast.FuncLit)
		if !ok {
			continue
		}
		for _, call := range entrySourceCalls(session.Body) {
			order = append(order, entrySourceName(call.Fun))
		}
	}
	return slices.DeleteFunc(order, func(name string) bool {
		return !slices.Contains([]string{"admitWriterSession", "writeChannelReceipt", "stageAcceptedGeneration", "publishInstallationEntry", "activate", "s.revalidate", "install"}, name)
	})
}

// entrySourcePublishers names every declaration that mentions the publication
// step, so a function value cannot hide a caller.
func entrySourcePublishers(files map[string]*ast.File) []string {
	var users []string
	for _, file := range files {
		for _, declaration := range file.Decls {
			var node ast.Node = declaration
			user := "a declaration outside functions"
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				if fn.Body == nil {
					continue
				}
				node, user = fn.Body, fn.Name.Name
			}
			ast.Inspect(node, func(node ast.Node) bool {
				if name, ok := node.(*ast.Ident); ok && name.Name == "publishInstallationEntry" {
					users = append(users, user)
				}
				return true
			})
		}
	}
	slices.Sort(users)
	return slices.Compact(users)
}

// entrySourceRemoval returns what is wrong with the removal's entry step.
func entrySourceRemoval(file *ast.File) string {
	remove, step := entrySourceFunc(file, "Delete"), entrySourceFunc(file, "deleteEntry")
	if remove == nil || step == nil {
		return "a function is missing"
	}
	first := ""
	ast.Inspect(remove.Body, func(node ast.Node) bool {
		assign, ok := node.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 || entrySourceName(assign.Lhs[0]) != "steps" {
			return true
		}
		if list, ok := assign.Rhs[0].(*ast.CompositeLit); ok && len(list.Elts) != 0 {
			first = entrySourceName(list.Elts[0])
		}
		return true
	})
	if first != "r.deleteEntry" {
		return "the entry step is not first"
	}
	var effects []string
	for _, call := range entrySourceCalls(step.Body) {
		effect := entrySourceName(call.Fun)
		for _, argument := range call.Args {
			effect += " " + entrySourceName(argument)
		}
		effects = append(effects, effect)
	}
	if !slices.Equal(effects, []string{"r.removeFile installationEntryName", "r.removeFile installationEntryTemporary", "r.view.dir.Sync"}) {
		return "the entry step does not remove both names and sync"
	}
	return ""
}

// entrySourceLiterals names the files that spell one of the two names.
func entrySourceLiterals(files map[string]*ast.File) []string {
	var found []string
	for file, source := range files {
		ast.Inspect(source, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			// The leaf is also a part of the temporary name.
			if value, err := strconv.Unquote(literal.Value); err != nil || strings.Contains(value, installationEntryName) {
				found = append(found, file)
			}
			return true
		})
	}
	slices.Sort(found)
	return slices.Compact(found)
}

func TestInstallationEntrySource(t *testing.T) {
	files := entrySourceFiles(t)
	t.Run("S1", func(t *testing.T) {
		want := []string{"admitWriterSession", "writeChannelReceipt", "stageAcceptedGeneration", "publishInstallationEntry", "activate", "s.revalidate", "install"}
		if got := entrySourceOrder(files["install_linux_amd64.go"]); !slices.Equal(got, want) {
			t.Fatalf("S1 the install session calls %q", got)
		}
		late := entrySourceParse(t, "late.go", `package trust
func InstallGeneration() error {
	return withWriterSession(ctx, root, func(s *writerSession) error {
		admitWriterSession()
		writeChannelReceipt()
		stageAcceptedGeneration()
		activate()
		publishInstallationEntry()
		s.revalidate()
		return install()
	})
}`)
		if got := entrySourceOrder(late); len(got) != len(want) || slices.Equal(got, want) {
			t.Fatal("S1 the check misses a publication after the activation")
		}
	})
	t.Run("S2", func(t *testing.T) {
		want := []string{"InstallGeneration", "republishInstallationEntry"}
		if got := entrySourcePublishers(files); !slices.Equal(got, want) {
			t.Fatalf("S2 the publication step is used by %q", got)
		}
		third := entrySourceParse(t, "third.go", `package trust
func InstallGeneration() { publishInstallationEntry() }
func republishInstallationEntry() { publishInstallationEntry() }
func activate() { step := publishInstallationEntry; step() }`)
		if got := entrySourcePublishers(map[string]*ast.File{"third.go": third}); slices.Equal(got, want) {
			t.Fatal("S2 the check misses a third user")
		}
		shared := []string{"entry_unix.go publishInstallationEntry", "update_idle_names_linux.go updateSession.restoreIdleNames", "update_project_linux.go updateSession.projectUpdateName"}
		if got := bindingSourceUsers(files, "writeInstallationEntry"); !slices.Equal(got, shared) {
			t.Fatalf("S2 the shared writer is used by %q", got)
		}
		with := maps.Clone(files)
		with["third.go"] = entrySourceParse(t, "third.go", "package trust\nvar step = writeInstallationEntry")
		if got := bindingSourceUsers(with, "writeInstallationEntry"); slices.Equal(got, shared) {
			t.Fatal("S2 the check misses an additional user of the shared writer")
		}
	})
	t.Run("S3", func(t *testing.T) {
		if wrong := entrySourceRemoval(files["removal_unix.go"]); wrong != "" {
			t.Fatalf("S3 %s", wrong)
		}
		const (
			list = "package trust\nfunc (r *Removal) Delete() error { steps := []func() error{%s}; return nil }\n"
			body = "func (r *Removal) deleteEntry() error { r.removeFile(installationEntryName); %s }\n"
		)
		both := "r.removeFile(installationEntryTemporary); return r.view.dir.Sync()"
		for name, row := range map[string]struct{ list, body, want string }{
			"right":    {"r.deleteEntry, r.deleteDescriptor", both, ""},
			"second":   {"r.deleteDescriptor, r.deleteEntry", both, "the entry step is not first"},
			"one_name": {"r.deleteEntry", "return r.view.dir.Sync()", "the entry step does not remove both names and sync"},
			"no_sync":  {"r.deleteEntry", "return r.removeFile(installationEntryTemporary)", "the entry step does not remove both names and sync"},
		} {
			source := fmt.Sprintf(list, row.list) + fmt.Sprintf(body, row.body)
			if got := entrySourceRemoval(entrySourceParse(t, "removal.go", source)); got != row.want {
				t.Fatalf("S3 the check judges the %s fixture %q", name, got)
			}
		}
	})
	t.Run("S4", func(t *testing.T) {
		if got := entrySourceLiterals(files); !slices.Equal(got, []string{"entry_unix.go"}) {
			t.Fatalf("S4 the entry's names are spelled in %q", got)
		}
		for name, source := range map[string]string{
			"leaf":      "package trust\nvar leaf = \"" + installationEntryName + "\"",
			"temporary": "package trust\nvar leaf = `" + installationEntryTemporary + "`",
		} {
			if got := entrySourceLiterals(map[string]*ast.File{"other.go": entrySourceParse(t, "other.go", source)}); len(got) != 1 {
				t.Fatalf("S4 the check misses the %s name", name)
			}
		}
	})
}
