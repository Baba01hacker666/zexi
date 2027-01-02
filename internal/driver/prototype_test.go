package driver_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zexi/internal/diag"
	"zexi/internal/driver"
)

// TestUnusedHelperPrototypesAreOmitted: a program that never panics, prints a
// `char`, or writes to stderr must not declare the helpers for those, since a
// declaration without a definition is a compiler warning.
func TestUnusedHelperPrototypesAreOmitted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "plain.zx")
	if err := os.WriteFile(src, []byte("fn main() -> i32 {\n    println(1);\n    0\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c, ok := driver.EmitC([]string{src}, driver.Options{OptLevel: "0"}, diag.NewEmitter())
	if !ok {
		t.Fatal("front end reported errors")
	}
	for _, proto := range []string{"zx_panicf(const char *fmt, ...);", "zx_print_char(uint32_t c);", "zx_eprintf(const char *fmt, ...);"} {
		if strings.Contains(c, proto) {
			t.Fatalf("emitted C declares %q without defining it", proto)
		}
	}
	if strings.Contains(c, "zx-proto:") {
		t.Fatal("a prototype placeholder was left in the emitted C")
	}
}
