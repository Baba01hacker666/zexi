package sema_test

import (
	"slices"
	"testing"
)

// TestVecLiteralDiagnostics pins the errors `vec![...]` reports: it needs a
// Vec type from its context, and the elements must match that type.
func TestVecLiteralDiagnostics(t *testing.T) {
	cases := []struct {
		name string
		src  string
		code string
	}{
		{"no-annotation",
			"fn main() -> i32 { let v = vec![1, 2]; 0 }", "E0282"},
		{"element-mismatch",
			"fn main() -> i32 { let v: Vec<u8> = vec![1, \"x\"]; 0 }", "E0308"},
		{"non-vec-expected",
			"fn main() -> i32 { let x: i32 = vec![1]; x }", "E0308"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok {
				t.Fatalf("no error; want %s", tc.code)
			}
			if !slices.Contains(codes, tc.code) {
				t.Fatalf("codes = %v; want %s", codes, tc.code)
			}
			if len(codes) != 1 {
				t.Fatalf("codes = %v; want exactly one diagnostic", codes)
			}
		})
	}
	if ok, codes := check(t, "fn main() -> i32 { let v: Vec<u8> = vec![1, 2]; 0 }"); !ok {
		t.Fatalf("annotated vec![...] rejected: %v", codes)
	}
}

// TestMutableStringIsNotStrView: only a shared `&String` is a `str` view; a
// `&mut String` still needs a `&mut`-typed parameter.
func TestMutableStringIsNotStrView(t *testing.T) {
	ok, codes := check(t, "fn takes(t: &str) -> usize { t.len() }\nfn main() -> i32 { let mut s = String::from(\"x\"); takes(&mut s); 0 }")
	if ok || !slices.Contains(codes, "E0308") {
		t.Fatalf("ok=%v codes=%v; want E0308", ok, codes)
	}
}
