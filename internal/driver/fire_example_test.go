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

// fireCheckJS runs the page's script in Node against a stub canvas. It checks
// that the palette and frame sizes match, that every pixel is opaque, and that
// the animation loop draws the first frame and then cycles through the rest.
const fireCheckJS = `
const fs = require('fs');
const html = fs.readFileSync(process.argv[2], 'utf8');
const script = html.split('<script>')[1].split('</script>')[0];
let drawn = 0, timers = 0, lastOn = 0;
const ctx = {
  createImageData(w, h) { return { data: new Uint8ClampedArray(w * h * 4) }; },
  putImageData(img) {
    drawn++;
    lastOn = 0;
    for (let i = 0; i < img.data.length; i += 4) {
      if (img.data[i] || img.data[i + 1] || img.data[i + 2]) lastOn++;
      if (img.data[i + 3] !== 255) throw new Error('pixel not opaque');
    }
  },
};
global.document = { getElementById: (id) => (id === 'c' ? { getContext: () => ctx } : null) };
global.setTimeout = (fn) => { timers++; if (timers <= 9) fn(); };
eval(script + ';globalThis.__info = {W, H, pal: PAL.length, frames: FRAMES.length, cells: FRAMES[0].length};');
const info = globalThis.__info;
if (info.pal !== 36 * 3) throw new Error('palette size ' + info.pal);
if (info.cells !== info.W * info.H) throw new Error('cell count ' + info.cells);
if (drawn !== 10) throw new Error('draws ' + drawn + ', want 10');
console.log('ok frames=' + info.frames + ' lastOn=' + lastOn);
`

// TestFirePageScript runs the generated page's JavaScript under Node, when Node
// is installed, so the browser code is exercised and not only the file text.
func TestFirePageScript(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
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
	page := filepath.Join(dir, "fire.html")
	if out, err := exec.Command(bin, "file", page, "--frames", "4", "--width", "24", "--height", "12", "--seed", "3").CombinedOutput(); err != nil {
		t.Fatalf("fire file: %v\n%s", err, out)
	}
	check := filepath.Join(dir, "check.js")
	if err := os.WriteFile(check, []byte(fireCheckJS), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, check, page).CombinedOutput()
	if err != nil {
		t.Fatalf("page script failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "ok frames=4") {
		t.Errorf("unexpected output: %s", out)
	}
}
