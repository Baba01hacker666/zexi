package driver_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"zexi/internal/diag"
	"zexi/internal/driver"
)

// TestStdBehavior runs testdata/std_behavior.zx and compares its output with
// testdata/std_behavior.golden. The program covers standard-library functions
// whose implementations are performance-sensitive (searching, splitting,
// encoding, number formatting, math, path/URL handling), so a faster
// implementation has to stay observably identical.
//
// After an intended behaviour change, regenerate the golden file from a
// scratch directory (the program writes and removes a file there):
//
//	cd "$(mktemp -d)" && zexic run $REPO/internal/driver/testdata/std_behavior.zx \
//	    > $REPO/internal/driver/testdata/std_behavior.golden
func TestStdBehavior(t *testing.T) {
	t.Parallel()
	checkGoldenProgram(t, "std_behavior")
}

// TestHashMapOps runs seeded random inserts, removals, lookups, clears and
// snapshots on maps with String, str, integer, byte and owned-value types,
// small enough to force long collision runs. The golden output, including the
// order of keys_vec, was recorded with the earlier slot layout.
func TestHashMapOps(t *testing.T) {
	t.Parallel()
	checkGoldenProgram(t, "hashmap_ops")
}

// checkGoldenProgram builds testdata/<name>.zx, runs it in a scratch directory
// and compares its output with testdata/<name>.golden.
func checkGoldenProgram(t *testing.T, name string) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping end-to-end build in short mode")
	}
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	want, err := os.ReadFile(filepath.Join("testdata", name+".golden"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	out := filepath.Join(dir, name)
	em := diag.NewEmitter()
	if _, ok := driver.Build(filepath.Join("testdata", name+".zx"), out, testOptions(), em); !ok {
		var sb strings.Builder
		em.Render(&sb, em.FirstFileID())
		t.Fatalf("failed to build %s:\n%s", name, sb.String())
	}
	cmd := exec.Command(out)
	cmd.Dir = dir
	got, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", name, err, got)
	}
	if string(got) == string(want) {
		return
	}
	gl, wl := strings.Split(string(got), "\n"), strings.Split(string(want), "\n")
	for i := 0; i < len(gl) || i < len(wl); i++ {
		g, w := "<end of output>", "<end of output>"
		if i < len(gl) {
			g = gl[i]
		}
		if i < len(wl) {
			w = wl[i]
		}
		if g != w {
			t.Fatalf("output differs from testdata/%s.golden at line %d\n got: %q\nwant: %q", name, i+1, g, w)
		}
	}
}
