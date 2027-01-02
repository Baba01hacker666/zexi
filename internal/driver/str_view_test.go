package driver_test

import "testing"

// TestStrViewConversions: `&str` is `str`, so literals fill it, and a shared
// `&String` converts to it in every context that expects `str`: a let, a
// struct field, an argument, a return value, and a Vec element.
func TestStrViewConversions(t *testing.T) {
	t.Parallel()
	src := `struct Holder { name: &str }

fn takes(t: &str) -> usize {
    t.len()
}

fn give(s: &String) -> &str {
    s
}

fn first(a: &str, b: &str) -> &str {
    a
}

fn main() -> i32 {
    let n: &str = "lit";
    let s = String::from("hi");
    let t: &str = &s;
    let h = Holder { name: &s };
    let k = Holder { name: "z" };
    let mut w: Vec<&str> = Vec::new();
    w.push(&s);
    w.push("lit2");
    println(f"{n} {t} {h.name} {k.name} {takes(&s)} {give(&s)} {first("p", "q")}");
    println(f"{w.len()} {w[0]} {w[1]}");
    0
}
`
	wantOutput(t, "str_view", src, "lit hi hi z 2 hi p\n2 hi lit2\n")
}
