package driver_test

import "testing"

// TestVecLiteralRuns: `vec![...]` builds a Vec whose element type comes from
// the binding, the parameter, or the return type, and the elements are moved
// in. Nested, empty, and shadowed-name cases run too.
func TestVecLiteralRuns(t *testing.T) {
	t.Parallel()
	src := `fn total(v: &Vec<i64>) -> i64 {
    let mut t: i64 = 0;
    for x in v {
        t += *x;
    }
    t
}

fn make() -> Vec<u8> {
    vec![1, 2, 250]
}

fn takes(v: Vec<u64>) -> u64 {
    v[1]
}

fn main() -> i32 {
    let nums: Vec<i64> = vec![10, 20, 30];
    let empty: Vec<String> = vec![];
    let words: Vec<String> = vec![String::from("a"), String::from("bb")];
    let nested: Vec<Vec<u8>> = vec![vec![1, 2], vec![3]];
    let vec = 7;
    let mixed: Vec<i64> = vec![vec, vec * 2];
    println(f"{total(&nums)} {empty.len()} {words.len()} {nested.len()}");
    println(f"{make().len()} {mixed[1]} {takes(vec![7, 8])}");
    0
}
`
	wantOutput(t, "vec_literal", src, "60 0 2 2\n3 14 8\n")
}
