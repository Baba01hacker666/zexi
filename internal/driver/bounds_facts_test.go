package driver_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	zenc "zexi/internal/codegen/c"
	"zexi/internal/diag"
	"zexi/internal/driver"
)

// boundsCounts runs the front end over src and returns the --report-bounds
// counters, so a test can assert which index sites the fact analyser proved.
func boundsCounts(t *testing.T, name, src string) zenc.BoundsStats {
	t.Helper()
	path := filepath.Join(t.TempDir(), name+".zx")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	var stats zenc.BoundsStats
	em := diag.NewEmitter()
	if _, ok := driver.FrontEndFiles([]string{path}, driver.Options{Bounds: &stats}, em); !ok {
		var sb strings.Builder
		em.Render(&sb, em.FirstFileID())
		t.Fatalf("front end reported errors:\n%s", sb.String())
	}
	return stats
}

func wantBounds(t *testing.T, name, src string, elided, kept int) {
	t.Helper()
	stats := boundsCounts(t, name, src)
	if stats.Elided != elided || stats.Checked != kept {
		t.Fatalf("bounds stats = %d elided, %d kept; want %d and %d",
			stats.Elided, stats.Checked, elided, kept)
	}
}

// TestBoundsFactBackEdgeWrite is the soundness regression: a write to the loop
// variable late in a nested loop body must re-arm the check for the earlier
// read in that body, on the next iteration.
func TestBoundsFactBackEdgeWrite(t *testing.T) {
	t.Parallel()
	src := `fn main() -> i32 {
    let a: [i64; 4] = [0; 4];
    for i in 0..4 {
        let mut k: i64 = 0;
        while k < 2 {
            println(a[i]);
            i = 9;
            k += 1;
        }
    }
    0
}
`
	got, ee := buildAndRun(t, "bounds_back_edge", src, testOptions())
	if ee == nil {
		t.Fatalf("expected an out-of-bounds panic, got output %q", got)
	}
	if !strings.Contains(got, "index 9 out of bounds for length 4") {
		t.Fatalf("wrong panic: %q", got)
	}
	if !strings.HasPrefix(got, "0\n") {
		t.Fatalf("first iteration should print before the panic, got %q", got)
	}
}

// TestBoundsFactNonzeroLowerBound: `for i in lo..hi` with a constant lo >= 0
// proves 0 <= i < hi, so the check goes for both fixed arrays and slices.
func TestBoundsFactNonzeroLowerBound(t *testing.T) {
	t.Parallel()
	src := `fn main() -> i32 {
    let mut a: [i64; 8] = [0; 8];
    for i in 2..8 {
        a[i] = i as i64;
    }
    let s: &[i64] = &a;
    let mut n: i64 = 0;
    for i in 1..s.len() {
        n += s[i];
    }
    println(n);
    0
}
`
	wantBounds(t, "bounds_lower", src, 2, 0)
	wantOutput(t, "bounds_lower_out", src, "27\n")
}

// TestBoundsFactGuard: `if i < N` and `if i < s.len()` prove the index inside
// the then-block, including through `&&`; a fact never leaks into `else`.
func TestBoundsFactGuard(t *testing.T) {
	t.Parallel()
	src := `fn main() -> i32 {
    let a: [i64; 4] = [1, 2, 3, 4];
    let i: usize = 3;
    if i < a.len() {
        println(a[i]);
    }
    if i < 4 && i < a.len() {
        println(a[i]);
    }
    if i < 2 {
        println(0);
    } else {
        println(a[i]);
    }
    0
}
`
	wantBounds(t, "bounds_guard", src, 2, 1)
	wantOutput(t, "bounds_guard_out", src, "4\n4\n4\n")
}

// TestBoundsFactGuardSignedKept: a signed index is not proven non-negative by
// `i < N`, so the check stays. zx_bounds normalizes a negative index from the
// end, which is the behaviour that must survive.
func TestBoundsFactGuardSignedKept(t *testing.T) {
	t.Parallel()
	src := `fn main() -> i32 {
    let a: [i64; 4] = [10, 20, 30, 40];
    let i: i64 = -1;
    if i < 4 {
        println(a[i]);
    }
    0
}
`
	wantBounds(t, "bounds_signed", src, 0, 1)
	wantOutput(t, "bounds_signed_out", src, "40\n")
}

// TestBoundsFactVecLength: an owned Vec whose length bounds a loop, and a guard
// on the same Vec, both prove the index.
func TestBoundsFactVecLength(t *testing.T) {
	t.Parallel()
	src := `fn main() -> i32 {
    let mut v: Vec<i64> = Vec::new();
    for i in 0..5 {
        v.push(i as i64);
    }
    let mut s: i64 = 0;
    for i in 0..v.len() {
        s += v[i];
    }
    let k: usize = 2;
    if k < v.len() {
        s += v[k];
    }
    println(s);
    0
}
`
	wantBounds(t, "bounds_vec", src, 2, 0)
	wantOutput(t, "bounds_vec_out", src, "12\n")
}

// TestBoundsFactVecResizeKept: a push inside the loop can change the length, so
// the check on that index must stay. The loop bound was read before the push.
func TestBoundsFactVecResizeKept(t *testing.T) {
	t.Parallel()
	src := `fn main() -> i32 {
    let mut v: Vec<i64> = Vec::new();
    v.push(1);
    let mut n: i64 = 0;
    for i in 0..v.len() {
        v.push(2);
        n += v[i];
    }
    println(n);
    0
}
`
	wantBounds(t, "bounds_vec_resize", src, 0, 1)
	wantOutput(t, "bounds_vec_resize_out", src, "1\n")
}

// TestBoundsFactCastKept: `i as u8` wraps an index above 255, so the check
// stays when the loop can reach such values; a cast that cannot wrap is
// looked through.
func TestBoundsFactCastKept(t *testing.T) {
	t.Parallel()
	src := `fn main() -> i32 {
    let a: [i64; 300] = [0; 300];
    let mut n: i64 = 0;
    for i in 0..300 {
        n += a[i as u8 as usize];
    }
    for i in 0..200 {
        n += a[i as u8 as usize];
    }
    println(n);
    0
}
`
	wantBounds(t, "bounds_cast", src, 1, 1)
	wantOutput(t, "bounds_cast_out", src, "0\n")
}

// TestBoundsFactLoopVarWriteNextIteration: a write to the loop variable must not
// leak into the next iteration's range. The variable is a copy of the counter,
// so `i = -3` at the end of one pass still leaves the next pass at `i = 1`.
func TestBoundsFactLoopVarWriteNextIteration(t *testing.T) {
	t.Parallel()
	src := `fn main() -> i32 {
    let mut a: [i64; 4] = [0; 4];
    for i in 0..4 {
        a[i] = a[i] + 1;
        i = -3;
    }
    println(a[0] + a[1] + a[2] + a[3]);
    0
}
`
	wantOutput(t, "bounds_next_iter", src, "4\n")
}
