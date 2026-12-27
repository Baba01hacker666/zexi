package driver_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"zexi/internal/diag"
	"zexi/internal/driver"
)

// TestFireExample builds examples/fire.zx and checks its file and ANSI output
// modes: the HTML page has one entry per requested frame, the ANSI frames carry
// 256-colour escapes, and the same seed gives the same bytes. It is skipped in
// short mode and when no C compiler is available.
func TestFireExample(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping end-to-end example test in short mode")
	}
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skip("no C compiler available")
	}
	bin := filepath.Join(t.TempDir(), "fire")
	em := diag.NewEmitter()
	if _, ok := driver.BuildFiles([]string{"../../examples/fire.zx"}, bin, testOptions(), em); !ok {
		em.Render(os.Stderr, em.FirstFileID())
		t.Fatal("failed to build examples/fire.zx")
	}

	dir := t.TempDir()
	html := filepath.Join(dir, "fire.html")
	run := func(args ...string) []byte {
		t.Helper()
		var out bytes.Buffer
		cmd := exec.Command(bin, args...)
		cmd.Stdout = &out
		cmd.Stderr = &out
		if err := cmd.Run(); err != nil {
			t.Fatalf("fire %v: %v\n%s", args, err, out.String())
		}
		return out.Bytes()
	}

	run("file", html, "--frames", "5", "--width", "16", "--height", "8", "--seed", "9")
	page, err := os.ReadFile(html)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), "const FRAMES=[") {
		t.Fatalf("HTML page has no frame table:\n%.300s", page)
	}
	if got := strings.Count(string(page), "\",\n"); got != 5 {
		t.Errorf("HTML page has %d frames, want 5", got)
	}
	if !strings.Contains(string(page), "const W=16,H=8,") {
		t.Errorf("HTML page has wrong size header")
	}

	a := run("ansi", "--frames", "3", "--width", "12", "--height", "6", "--seed", "4")
	b := run("ansi", "--frames", "3", "--width", "12", "--height", "6", "--seed", "4")
	if !bytes.Equal(a, b) {
		t.Errorf("same seed gave different output")
	}
	if !bytes.Contains(a, []byte("\x1b[48;5;")) || !bytes.Contains(a, []byte("▀")) {
		t.Errorf("ANSI output has no colour cells")
	}
}
