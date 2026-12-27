package driver_test

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"testing"

	"zexi/internal/diag"
	"zexi/internal/driver"
)

// TestZxutilsSortParallel checks the parallel merge sort behind sort::str on an
// input large enough to be split across threads. It has duplicates, empty
// lines, CRs, and a record count that does not divide evenly among the runs.
// The expected output is Go's byte-order sort of the same lines.
func TestZxutilsSortParallel(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	entry, root, err := driver.ResolveEntry("../../examples/zxutils")
	if err != nil {
		t.Fatalf("ResolveEntry: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "zxutils")
	em := diag.NewEmitter()
	if _, ok := driver.Build(entry, bin, driver.Options{Root: root}, em); !ok {
		em.Render(os.Stderr, em.FirstFileID())
		t.Fatal("zxutils build failed")
	}

	rnd := rand.New(rand.NewSource(7))
	const n = 100003
	lines := make([]string, n)
	var input bytes.Buffer
	for i := range lines {
		switch rnd.Intn(5) {
		case 0:
			lines[i] = ""
		case 1:
			lines[i] = fmt.Sprintf("dup%d", rnd.Intn(3))
		case 2:
			lines[i] = fmt.Sprintf("line\r%d", rnd.Intn(1000))
		default:
			lines[i] = fmt.Sprintf("%x-%d", rnd.Uint64(), rnd.Intn(100000))
		}
		input.WriteString(lines[i])
		input.WriteByte('\n')
	}
	sort.Strings(lines)
	var want bytes.Buffer
	for _, l := range lines {
		want.WriteString(l)
		want.WriteByte('\n')
	}

	cmd := exec.Command(bin, "sort")
	cmd.Stdin = &input
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("sort: %v", err)
	}
	if !bytes.Equal(out.Bytes(), want.Bytes()) {
		t.Fatalf("sort output differs from byte-order sort (got %d bytes, want %d)", out.Len(), want.Len())
	}
}
