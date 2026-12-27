package driver_test

import "testing"

// TestStrSliceAsArgument checks that a slice of a string used directly as a
// call argument, or bound with let, compiles and yields the right bytes. Such
// a slice is a new value, not a place, so codegen must not take its address.
func TestStrSliceAsArgument(t *testing.T) {
	t.Parallel()
	src := `
fn main() -> i32 {
    let digits = "0123456789";
    let k: usize = 3;
    let mut s = String::new();
    s.push_str(digits[k..k + 1]);
    let ch = digits[k..k + 1];
    s.push_str(ch);
    s.push_str(digits[..2]);
    println(s.as_str());
    0
}
`
	out, err := buildAndRun(t, "str_slice_arg", src, testOptions())
	if err != nil {
		t.Fatalf("run failed: %v\n%s", err, out)
	}
	if out != "3301\n" {
		t.Errorf("output = %q, want %q", out, "3301\n")
	}
}
