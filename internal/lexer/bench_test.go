package lexer_test

import (
	"os"
	"testing"

	"zexi/internal/lexer"
)

// httpSource loads the largest embedded standard-library module, a good
// stand-in for "a real program" in the lexer benchmarks.
func httpSource(b *testing.B) []byte {
	b.Helper()
	src, err := os.ReadFile("../../internal/driver/std/http.zx")
	if err != nil {
		b.Skipf("benchmark corpus unavailable: %v", err)
	}
	return src
}

func BenchmarkAll(b *testing.B) {
	src := httpSource(b)
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		lx := lexer.New(0, 0, src)
		if toks := lx.All(); len(toks) == 0 {
			b.Fatal("lexer produced no tokens")
		}
	}
}

// BenchmarkOperators isolates the punctuation path that every source file
// exercises: comparisons, braces, commas, and arrows.
func BenchmarkOperators(b *testing.B) {
	src := []byte("a < b && c > d || e <= f >= g == h != i + j - k * l / m % n { [ ( , ; : :: -> => .. ... <<= >>= ] } )")
	b.SetBytes(int64(len(src)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		lx := lexer.New(0, 0, src)
		if toks := lx.All(); len(toks) == 0 {
			b.Fatal("lexer produced no tokens")
		}
	}
}
