package pgstage

import (
	"path/filepath"
	"testing"
)

func TestPostgres16Runpath(t *testing.T) {
	if err := validateRunpath(elfLinks{Runpath: []string{requiredRunpath}}); err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		links elfLinks
		want  string
	}{
		{elfLinks{Runpath: []string{requiredRunpath + ":/work/root/lib"}}, "absolute ELF runpath entry"},
		{elfLinks{Runpath: []string{logicalPrefix + "/lib"}}, "absolute ELF runpath entry"},
		{elfLinks{Runpath: []string{"/usr/other/lib"}}, "absolute ELF runpath entry"},
		{elfLinks{Runpath: []string{"$ORIGIN/lib"}}, "unexpected relative ELF runpath"},
		{elfLinks{Runpath: []string{requiredRunpath}, Rpath: []string{requiredRunpath}}, "legacy ELF rpath present"},
		{elfLinks{Runpath: []string{requiredRunpath, requiredRunpath}}, "ELF runpath entry count"},
		{elfLinks{}, "ELF runpath entry count"},
	}
	executed := 0
	for _, row := range rows {
		wantError(t, "ELF runpath refusal", validateRunpath(row.links), row.want)
		executed++
	}
	if executed != 7 {
		t.Fatal("ELF refusal case census")
	}
	bundled := filepath.Join(t.TempDir(), "postgresql", "lib", libpqName)
	system := filepath.Join(t.TempDir(), "lib", libpqName)
	if err := requireLibraryOrigin(bundled, bundled); err != nil {
		t.Fatal(err)
	}
	wantError(t, "synthetic wrong library origin", requireLibraryOrigin(system, bundled), "wrong libpq origin")
}
