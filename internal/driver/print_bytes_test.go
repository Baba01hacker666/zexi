package driver_test

import "testing"

// TestPrintStringBytes checks print/println of String and str values on stdout
// after they are written as raw bytes: print adds no newline and println adds
// one, and the text comes out unchanged.
func TestPrintStringBytes(t *testing.T) {
	t.Parallel()
	src := `
fn main() -> i32 {
    let mut s = String::new();
    s.push_str("ab");
    s.push_str("c");
    print(s);
    println(s.as_str());
    print(String::from("x"));
    println("lit");
    let mut z = String::new();
    z.push_str("p");
    z.push_str("\tq");
    println(z);
    0
}
`
	out, err := buildAndRun(t, "print_bytes", src, testOptions())
	if err != nil {
		t.Fatalf("run failed: %v\n%s", err, out)
	}
	want := "abcabc\nxlit\np\tq\n"
	if out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
}
