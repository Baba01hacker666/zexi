package driver_test

import (
	"os"
	"testing"

	"zexi/internal/diag"
	"zexi/internal/driver"
)

// BenchmarkFrontEndHTTP runs the whole front end (load, lex, parse, check,
// lower-to-C is skipped) over the largest shipped example, so changes to a
// stage can be measured end to end.
func BenchmarkFrontEndHTTP(b *testing.B) {
	const path = "../../examples/http_full.zx"
	if _, err := os.Stat(path); err != nil {
		b.Skipf("benchmark corpus unavailable: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		em := diag.NewEmitter()
		art, ok := driver.FrontEnd(path, driver.Options{CheckOnly: true}, em)
		if !ok || art == nil {
			b.Fatal("front end failed")
		}
	}
}
