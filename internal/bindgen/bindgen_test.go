package bindgen_test

import (
	"strings"
	"testing"

	"zexi/internal/bindgen"
)

func TestGenerateBasicHeader(t *testing.T) {
	src := `#include <stddef.h>
/* Adds two numbers. */
int add(int a, int b);
double sqrt(double x);
const char *greet(const char *name);
char *dupstr(char *s);
unsigned long hash(const void *data, size_t len);
long random(void);
size_t strlen(const char *s);
int puts(const char *);
void logmsg(const char *fmt, ...);
int frobnicate(widget_t *w);
struct Point { int x; int y; };
typedef int myint;
`
	res := bindgen.Generate([]byte(src), "sample.h")
	wantDecls := []string{
		`extern "C" fn add(a: i32, b: i32) -> i32;`,
		`extern "C" fn sqrt(x: f64) -> f64;`,
		`extern "C" fn greet(name: str) -> str;`,
		`extern "C" fn dupstr(s: *mut u8) -> *mut u8;`,
		`extern "C" fn hash(data: *u8, len: usize) -> usize;`,
		`extern "C" fn random() -> isize;`,
		`extern "C" fn strlen(s: str) -> usize;`,
		`extern "C" fn puts(a0: str) -> i32;`,
		`extern "C" fn logmsg(fmt: str, ...);`,
	}
	for _, want := range wantDecls {
		if !strings.Contains(res.Source, want) {
			t.Errorf("generated source is missing %q\n---\n%s", want, res.Source)
		}
	}
	if len(res.Bound) != len(wantDecls) {
		t.Errorf("bound %d functions, want %d: %v", len(res.Bound), len(wantDecls), res.Bound)
	}
	// Unknown-type functions are skipped, with reasons; variadic functions
	// are now bound with a `...` tail.
	if len(res.Skipped) != 1 {
		t.Fatalf("skipped = %v, want 1 entry", res.Skipped)
	}
	joined := strings.Join(res.Skipped, "\n")
	if !strings.Contains(joined, "frobnicate") {
		t.Errorf("expected a skip note for the unknown type, got %v", res.Skipped)
	}
}

// TestGenerateDeduplicatesRedeclarations pins that a library header which
// declares the same function twice is translated once. glibc does this for
// every function with more than one feature-macro guard: stdlib.h declares
// reallocarray under both __USE_MISC and __USE_GNU, and emitting both produced
// a bindings file that failed to compile with E0428 "the function
// `reallocarray` is defined multiple times".
func TestGenerateDeduplicatesRedeclarations(t *testing.T) {
	src := `extern void *reallocarray (void *__ptr, size_t __nmemb, size_t __size)
     __attribute__ ((__warn_unused_result__));
extern void *reallocarray (void *__ptr, size_t __nmemb, size_t __size)
     __attribute__ ((__warn_unused_result__)) __attribute__ ((__alloc_size__ (2, 3)));`
	res := bindgen.Generate([]byte(src), "stdlib.h")
	if got := strings.Count(res.Source, "fn reallocarray("); got != 1 {
		t.Fatalf("expected 1 declaration of reallocarray, got %d:\n%s", got, res.Source)
	}
	if len(res.Bound) != 1 {
		t.Fatalf("expected 1 bound name, got %v", res.Bound)
	}
}

func TestGenerateArrayAndPointerParams(t *testing.T) {
	src := "void fill(char buf[64], int n);\nint sum(const int *xs, size_t n);\n"
	res := bindgen.Generate([]byte(src), "arr.h")
	if !strings.Contains(res.Source, `extern "C" fn fill(buf: *mut u8, n: i32);`) {
		t.Errorf("array param not decayed to a pointer:\n%s", res.Source)
	}
	if !strings.Contains(res.Source, `extern "C" fn sum(xs: *i32, n: usize) -> i32;`) {
		t.Errorf("const pointer param mistranslated:\n%s", res.Source)
	}
}
