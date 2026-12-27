package driver

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"zexi/internal/diag"
)

// TestObjCacheRebuildsOnlyEditedUnit checks the incremental path: after one
// function changes, only the unit that holds it is recompiled. Other units
// are linked from their stored objects.
func TestObjCacheRebuildsOnlyEditedUnit(t *testing.T) {
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "main.zx")
	write := func(scale int) {
		var b strings.Builder
		for i := 0; i < 96; i++ {
			fmt.Fprintf(&b, "fn f%d(x: i64) -> i64 { let mut s: i64 = x; let mut k: i64 = 0; while k < 10 { s = s + k * %d; k = k + 1; } return s; }\n", i, i)
		}
		b.WriteString("fn main() {\n    let mut t: i64 = 0;\n")
		for i := 0; i < 96; i++ {
			fmt.Fprintf(&b, "    t = t + f%d(%d);\n", i, scale)
		}
		b.WriteString("    println(t);\n}\n")
		if err := os.WriteFile(src, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	objDir := t.TempDir()
	const jobs = 8
	build := func() {
		t.Helper()
		opts := Options{OptLevel: "2", Jobs: jobs, ObjCacheDir: objDir}
		em := diag.NewEmitter()
		if _, ok := BuildFiles([]string{src}, filepath.Join(dir, "app"), opts, em); !ok {
			t.Fatalf("build failed: %v", em)
		}
	}
	count := func() int {
		ents, err := os.ReadDir(objDir)
		if err != nil {
			t.Fatal(err)
		}
		return len(ents)
	}

	write(1)
	build()
	cold := count()
	if cold != jobs {
		t.Fatalf("cold build stored %d objects, want %d", cold, jobs)
	}

	build() // unchanged source: every unit is reused
	if n := count(); n != cold {
		t.Fatalf("unchanged rebuild stored new objects: %d -> %d", cold, n)
	}

	// Edit one function's body: a single unit's text changes.
	write(2)
	build()
	if n := count(); n != cold+1 {
		t.Fatalf("one-function edit recompiled %d units, want exactly 1", n-cold)
	}
}
