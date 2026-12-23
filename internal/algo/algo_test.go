package algo

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

func TestExport_WritesEveryScriptAndReplacesOldOnes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "folder")
	if _, err := Export(dir); err != nil {
		t.Fatal(err)
	}
	start := filepath.Join(dir, "Start.ps1")
	if err := os.WriteFile(start, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	names, err := Export(dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"BCDock.AlGo.psm1", "Cancel.cs", "RangeStream.cs", "Start.ps1"}; !slices.Equal(names, want) {
		t.Fatalf("exported %v, want %v", names, want)
	}
	for _, n := range names {
		got, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		src, err := os.ReadFile(filepath.Join("scripts", n))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(src) {
			t.Errorf("%s differs from its source", n)
		}
	}
}

// Every file Start.ps1 and the module load from their own folder must be one
// the export writes, or a build fails with a missing file.
func TestScripts_OnlyLoadExportedFiles(t *testing.T) {
	names, err := Export(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	loads := regexp.MustCompile(`Join-Path \$PSScriptRoot '([^']+)'`)
	found := 0
	for _, n := range names {
		src, err := scripts.ReadFile("scripts/" + n)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range loads.FindAllStringSubmatch(string(src), -1) {
			found++
			if !slices.Contains(names, m[1]) {
				t.Errorf("%s loads %s, which is not exported", n, m[1])
			}
		}
	}
	if found < 2 {
		t.Fatalf("found %d loads, expected at least 2: the pattern no longer matches", found)
	}
}
