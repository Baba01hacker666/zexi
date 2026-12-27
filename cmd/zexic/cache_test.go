package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zexi/internal/driver"
)

// TestRunCacheKeyTracksInputs checks that the key is stable for unchanged
// inputs and changes when either the source or a compilation option does.
func TestRunCacheKeyTracksInputs(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "main.zx")
	if err := os.WriteFile(src, []byte("fn main() { println(1); }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := driver.Options{OptLevel: "2"}
	k1, ok := runCacheKey([]string{src}, nil, opts)
	if !ok || k1 == "" {
		t.Fatal("runCacheKey failed on a readable file")
	}
	k2, _ := runCacheKey([]string{src}, nil, opts)
	if k1 != k2 {
		t.Fatalf("key changed without a change: %s vs %s", k1, k2)
	}
	kOtherOpt, _ := runCacheKey([]string{src}, nil, driver.Options{OptLevel: "0"})
	if kOtherOpt == k1 {
		t.Fatal("optimization level is not part of the key")
	}
	if err := os.WriteFile(src, []byte("fn main() { println(2); }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	k3, _ := runCacheKey([]string{src}, nil, opts)
	if k3 == k1 {
		t.Fatal("source content is not part of the key")
	}
}

// TestRunCacheKeyTracksCFiles checks that extra C sources are hashed by
// content: editing one must invalidate the cached binary even though its path
// is unchanged.
func TestRunCacheKeyTracksCFiles(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "main.zx")
	if err := os.WriteFile(src, []byte("fn main() { println(1); }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(dir, "extra.c")
	if err := os.WriteFile(extra, []byte("int helper(void) { return 1; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := driver.Options{OptLevel: "2", CFiles: []string{extra}}
	k1, ok := runCacheKey([]string{src}, nil, opts)
	if !ok {
		t.Fatal("runCacheKey failed on readable inputs")
	}
	if err := os.WriteFile(extra, []byte("int helper(void) { return 2; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	k2, ok := runCacheKey([]string{src}, nil, opts)
	if !ok {
		t.Fatal("runCacheKey failed after editing the C source")
	}
	if k1 == k2 {
		t.Fatal("extra C source content is not part of the key")
	}
}

// TestRunCacheKeyTracksIncludeHeaders checks that a user header reached through
// an include directory is hashed by content: cc reads it, not the loader, so
// without this an edited header would keep a stale warm binary.
func TestRunCacheKeyTracksIncludeHeaders(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "main.zx")
	if err := os.WriteFile(src, []byte("fn main() { println(1); }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	incDir := filepath.Join(dir, "inc")
	if err := os.MkdirAll(incDir, 0o755); err != nil {
		t.Fatal(err)
	}
	header := filepath.Join(incDir, "answer.h")
	if err := os.WriteFile(header, []byte("#define ANSWER 42\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := driver.Options{OptLevel: "2", IncludeDirs: []string{incDir}}
	includes := []string{"answer.h"}
	k1, ok := runCacheKey([]string{src}, includes, opts)
	if !ok {
		t.Fatal("runCacheKey failed on readable inputs")
	}
	if err := os.WriteFile(header, []byte("#define ANSWER 43\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	k2, ok := runCacheKey([]string{src}, includes, opts)
	if !ok {
		t.Fatal("runCacheKey failed after editing the header")
	}
	if k1 == k2 {
		t.Fatal("included header content is not part of the key")
	}
}

// TestRunCacheStoreAndLookup publishes a build and finds it again, without
// leaving the temporary build path behind.
func TestRunCacheStoreAndLookup(t *testing.T) {
	dir := t.TempDir()
	built := filepath.Join(dir, "build.tmp")
	if err := os.WriteFile(built, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("ab", 32)
	got, ok := cacheStoreBinary(dir, key, built)
	if !ok {
		t.Fatal("cacheStoreBinary failed")
	}
	if _, err := os.Stat(built); !os.IsNotExist(err) {
		t.Fatalf("the temporary build still exists at %s", built)
	}
	hit, ok := cacheLookup(dir, key)
	if !ok || hit != got {
		t.Fatalf("cacheLookup = %q, %v; want %q", hit, ok, got)
	}
	// Publishing the same key again is harmless and returns the same path.
	built2 := filepath.Join(dir, "build2.tmp")
	if err := os.WriteFile(built2, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	again, ok := cacheStoreBinary(dir, key, built2)
	if !ok || again != got {
		t.Fatalf("second store = %q, %v; want the existing entry", again, ok)
	}
}

// TestCheckCacheKeyOmitsToolchain checks that `check`'s key ignores the C
// compiler's identity: checking never invokes cc, so swapping the toolchain
// must not invalidate a cached verdict.
func TestCheckCacheKeyOmitsToolchain(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "main.zx")
	if err := os.WriteFile(src, []byte("fn main() { println(1); }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	k1, ok := checkCacheKey([]string{src}, nil, driver.Options{OptLevel: "2"})
	if !ok {
		t.Fatal("checkCacheKey failed")
	}
	k2, ok := checkCacheKey([]string{src}, nil, driver.Options{OptLevel: "2", CC: "clang"})
	if !ok {
		t.Fatal("checkCacheKey failed with a different CC")
	}
	if k1 != k2 {
		t.Fatal("check key changed with the C compiler, though check never invokes cc")
	}
	// The check key must still differ from the run key for the same source:
	// the run key folds in the toolchain.
	rk, ok := runCacheKey([]string{src}, nil, driver.Options{OptLevel: "2"})
	if !ok || rk == k1 {
		t.Fatal("check and run keys must differ")
	}
}

// TestBuildCachePublishAndRestore checks that a built binary can be published
// into the build cache (leaving the original in place) and later restored to a
// new output path, the path a repeated `build` would skip the C compile for.
func TestBuildCachePublishAndRestore(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "prog")
	if err := os.WriteFile(out, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("cd", 32)
	if !cachePublishBinary(dir, key, out) {
		t.Fatal("cachePublishBinary failed")
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatalf("the original output should survive publishing: %v", err)
	}
	restored := filepath.Join(dir, "prog2")
	if err := copyFile(filepath.Join(dir, key), restored); err != nil {
		t.Fatalf("copy from cache failed: %v", err)
	}
	hit, ok := cacheLookup(dir, key)
	if !ok || hit != filepath.Join(dir, key) {
		t.Fatalf("cacheLookup = %q, %v", hit, ok)
	}
}
