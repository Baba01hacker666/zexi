package sema_test

import (
	"slices"
	"testing"
)

// TestCallResultBorrowsAllArguments: a free function's result may borrow from
// any borrowed argument, so mutating any of them while the result is used is
// an error. A `&self` method's result borrows from the receiver alone.
func TestCallResultBorrowsAllArguments(t *testing.T) {
	cases := []struct {
		name string
		src  string
		ok   bool
	}{
		{"second-arg-of-two-is-kept",
			"fn first(a: &String, b: &String) -> &String { a }\n" +
				"fn main() -> i32 { let mut s = String::from(\"abc\"); let t = String::from(\"zz\"); " +
				"let r = first(&s, &t); s.push('x'); println(r); 0 }", false},
		{"single-arg-mutation-rejected",
			"fn first(a: &String) -> &String { a }\n" +
				"fn main() -> i32 { let mut s = String::from(\"abc\"); let r = first(&s); s.push('x'); println(r); 0 }", false},
		{"loop-read-of-outer-holder-rejected",
			"fn main() -> i32 { let mut s = String::from(\"a\"); let r = &s; let mut i = 0; " +
				"while i < 2 { println(r); s.push('x'); i += 1; } 0 }", false},
		{"method-result-borrows-receiver-only",
			"struct Table { n: i64 }\nimpl Table {\n    fn get(&self, key: &String) -> &i64 { &self.n }\n}\n" +
				"fn main() -> i32 { let t = Table { n: 4 }; let mut k = String::from(\"a\"); " +
				"let r = t.get(&k); k.push('x'); println(*r); 0 }", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, codes := check(t, tc.src)
			if ok != tc.ok {
				t.Fatalf("ok=%v codes=%v; want ok=%v", ok, codes, tc.ok)
			}
			if !tc.ok && !slices.Contains(codes, "E0499") {
				t.Fatalf("codes=%v; want E0499", codes)
			}
		})
	}
}
