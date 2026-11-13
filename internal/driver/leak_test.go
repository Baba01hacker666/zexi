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

// TestTempStringBorrowDoesNotLeak pins the fix for the borrowed-temporary
// leak (NEXT_STEPS §2): a method that returns a borrow of a temporary
// receiver (`as_str`, `as_bytes`) must schedule the receiver's drop, so the
// buffer is freed at scope exit instead of being lost. Each program is
// compiled with AddressSanitizer + LeakSanitizer, like scripts/leaks.sh, and
// must run cleanly with its expected output.
func TestTempStringBorrowDoesNotLeak(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping sanitizer build in short mode")
	}
	ccBin := os.Getenv("CC")
	if ccBin == "" {
		ccBin = "cc"
	}
	if _, err := exec.LookPath(ccBin); err != nil {
		t.Skip("no C compiler available")
	}

	cases := []struct {
		name   string
		prog   string
		stdout string
	}{
		{
			// The reported shape: a temporary owner borrowed out of a
			// statement, printed, and then lost.
			name:   "printed temporary",
			prog:   `fn main() { println((String::from("a") + "bc").as_str()); }`,
			stdout: "abc\n",
		},
		{
			// The same temporary consumed by a call inside the statement,
			// and the bytes twin.
			name: "temporary passed to a call",
			prog: `fn shout(n: i64) -> String {
    "n=" + n
}
fn main() {
    println(shout(9).as_str());
    println((String::from("x") + "y").as_bytes().len());
}`,
			stdout: "n=9\n2\n",
		},
		{
			// A borrow stored in a variable must stay valid for the whole
			// scope (the temporary outlives it), then be freed.
			name: "borrowed temporary escapes the statement",
			prog: `fn main() {
    let s = (String::from("ab") + "cd").as_str();
    println(s);
    println(s);
}`,
			stdout: "abcd\nabcd\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "prog.zx")
			if err := os.WriteFile(src, []byte(tc.prog), 0o644); err != nil {
				t.Fatal(err)
			}
			em := diag.NewEmitter()
			art, ok := driver.FrontEnd(src, driver.Options{}, em)
			if !ok {
				var sb strings.Builder
				em.Render(&sb, em.FirstFileID())
				t.Fatalf("build failed:\n%s", sb.String())
			}
			cFile := filepath.Join(dir, "out.c")
			if err := os.WriteFile(cFile, []byte(art.CSrc), 0o644); err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(dir, "prog")
			cc := exec.Command(ccBin, "-std=gnu11", "-O1", "-g", "-fsanitize=address", "-o", bin, cFile)
			if out, err := cc.CombinedOutput(); err != nil {
				t.Fatalf("cc: %v\n%s", err, out)
			}
			cmd := exec.Command(bin)
			raw, err := cmd.Output()
			if err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					t.Fatalf("run failed (exit %d)\nstdout: %q\nstderr: %s", ee.ExitCode(), raw, ee.Stderr)
				}
				t.Fatalf("run failed: %v", err)
			}
			// LeakSanitizer reports to stderr and exits non-zero, so a clean
			// run with the right stdout means no leaks and no other error.
			if got := string(raw); got != tc.stdout {
				t.Fatalf("output mismatch\n got: %q\nwant: %q", got, tc.stdout)
			}
		})
	}
}
