package lean

import (
	"os"
	"path/filepath"
	"testing"
)

// The frozen benchmark statements must be accepted as Lean input.
func TestBenchLeanFilesParse(t *testing.T) {
	files, _ := filepath.Glob("../../bench/problems_in_lean/*.lean")
	if len(files) == 0 {
		t.Skip("no bench/problems_in_lean files")
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		sig, _, ok := ParseDeclaration(string(b))
		if !ok {
			t.Errorf("%s: not parsed as one declaration", filepath.Base(f))
			continue
		}
		if err := (Statement{Name: "stmt_1", Signature: sig}).Validate(); err != nil {
			t.Errorf("%s: %v", filepath.Base(f), err)
		}
	}
}
