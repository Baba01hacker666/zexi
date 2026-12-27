package main

// Content-addressed cache for `zexic check`, `build`, and `run`.
//
// Earlier `run` reused a built binary, but `check` and `build` paid full price
// every invocation: `check` even ran the whole front end through C code
// generation. Blood (anomalyco/blood) takes the opposite stance — seconds from
// edit to verdict — by caching the *result* of each command under a key that
// folds in everything that affects that result, and reusing it whenever the
// inputs are unchanged. This file is that cache, shared across the three
// commands.
//
// The store lives outside the project tree, in the OS cache directory
// (`$XDG_CACHE_HOME/zexi`, overridable by `ZEXI_CACHE_DIR`), one namespace per
// command: `check` caches the type-check verdict, `build` and `run` share one
// namespace holding the produced binary, and `obj` holds compiled translation
// units so an edit recompiles only the units it touches. A key hashes the compiler version, the options that change
// meaning (optimization level, backend, project root, overlay), every source
// file the loader read (entry points, imports, `mod` files), and — for `build`
// and `run`, which actually invoke the C toolchain — the C compiler's identity.
//
// Program arguments are deliberately not part of any key: they change what a
// program does, not what it is.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"time"

	"zexi/internal/driver"
)

// cacheKeep is how many entries are retained per cache kind. The caches are
// convenience speedups, not build-artifact stores, so they stay small.
const cacheKeep = 32

// objCacheKeep bounds the per-unit object store (see objCacheDir).
const objCacheKeep = 512

// cacheRoot returns the directory for one cache kind ("check", "build", or
// "run"). ZEXI_CACHE_DIR overrides the OS cache location (useful for tests and
// for keeping a project's cache on a faster disk). Blood keeps its cache in
// `$XDG_CACHE_HOME/blood`; we mirror that layout under zexi.
func cacheRoot(kind string) (string, bool) {
	var base string
	if d := os.Getenv("ZEXI_CACHE_DIR"); d != "" {
		base = d
	} else {
		b, err := os.UserCacheDir()
		if err != nil {
			return "", false
		}
		base = filepath.Join(b, "zexi")
	}
	d := filepath.Join(base, kind)
	if err := os.MkdirAll(d, 0o755); err != nil {
		return "", false
	}
	return d, true
}

// programKey hashes everything that determines a command's result. withToolchain
// adds the compiler binary and C-compiler identity; set it for `build` and
// `run`, which invoke the C toolchain, and clear it for `check`, which does not.
// It returns false when an input cannot be read, in which case the caller
// proceeds without caching rather than caching a guess.
func programKey(files, includes []string, opts driver.Options, withToolchain bool) (string, bool) {
	h := sha256.New()
	io.WriteString(h, "zexi-v1\x00")
	io.WriteString(h, versionString())
	// Only options that change meaning enter the key. OptLevel, Backend, and
	// Root affect type checking and import resolution; anything affecting only
	// the C toolchain is covered by withToolchain below.
	fmt.Fprintf(h, "\x00opt=%s\x00backend=%s\x00root=%s\x00jobs=%d\x00",
		opts.OptLevel, opts.Backend, opts.Root, opts.Jobs)
	for _, list := range [][]string{opts.LinkLibs, opts.LibDirs, opts.IncludeDirs} {
		for _, v := range list {
			io.WriteString(h, v)
			io.WriteString(h, "\x00")
		}
		io.WriteString(h, "\x01")
	}
	if withToolchain {
		// Extra C sources compiled with the program are inputs too, and their
		// path alone is not enough (editing one must invalidate the entry). They
		// only affect `build`/`run`, so they enter the key only there.
		for _, f := range opts.CFiles {
			b, err := os.ReadFile(f)
			if err != nil {
				return "", false
			}
			fmt.Fprintf(h, "csrc=%s\x00len=%d\x00", f, len(b))
			h.Write(b)
		}
	}
	// An in-memory overlay (editor buffers) shadows disk; its keys/values are
	// part of the program, so they enter the key even though they are not
	// on disk.
	if len(opts.Overlay) > 0 {
		keys := make([]string, 0, len(opts.Overlay))
		for k := range opts.Overlay {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(h, "overlay=%s\x00", k)
			h.Write(opts.Overlay[k])
			io.WriteString(h, "\x00")
		}
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return "", false
		}
		fmt.Fprintf(h, "file=%s\x00len=%d\x00", f, len(b))
		h.Write(b)
	}
	// User headers are inputs the C compiler reads, not the loader: editing one
	// must invalidate the entry. Only `build`/`run` reach them, but their names
	// are cheap to include for every command, so a header rename invalidates
	// all three consistently.
	for _, hdr := range includes {
		found := false
		for _, dir := range opts.IncludeDirs {
			b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(hdr)))
			if err != nil {
				continue
			}
			fmt.Fprintf(h, "header=%s\x00len=%d\x00", hdr, len(b))
			h.Write(b)
			found = true
			break
		}
		if !found {
			io.WriteString(h, "header="+hdr+"\x00")
		}
	}
	if withToolchain {
		// The compiler binary's own identity: a source build's version string
		// records the commit and dirty flag, not the bytes of an uncommitted
		// rebuild, so two different compilers could otherwise share a cache.
		if exe, err := os.Executable(); err == nil {
			io.WriteString(h, "exe="+exe+"\x00")
			if st, err := os.Stat(exe); err == nil {
				fmt.Fprintf(h, "exestat=%d\x00%d\x00", st.Size(), st.ModTime().UnixNano())
			}
		}
		// The system C compiler changing underneath the cache would otherwise
		// leave a binary compiled by a different toolchain. Include its path
		// and stat identity, not just the user-supplied name.
		cc := opts.CC
		if cc == "" {
			cc = os.Getenv("CC")
		}
		if cc == "" {
			cc = "cc"
		}
		if p, err := exec.LookPath(cc); err == nil {
			io.WriteString(h, "ccpath="+p+"\x00")
			if st, err := os.Stat(p); err == nil {
				fmt.Fprintf(h, "ccstat=%d\x00%d\x00", st.Size(), st.ModTime().UnixNano())
			}
		} else {
			io.WriteString(h, "ccname="+cc+"\x00")
		}
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

// runCacheDir and runCacheKey preserve the earlier run-cache surface, now
// backed by the shared cache. They keep existing callers working unchanged.
// `run` and `build` produce the same binary under the same key, so they share
// one namespace: a `build` makes the next `run` instant, and vice versa.
func runCacheDir() (string, bool) { return cacheRoot("build") }

// runCacheKey is the full binary identity: every source input plus the C
// toolchain. Equivalent to programKey(files, includes, opts, true).
func runCacheKey(files, includes []string, opts driver.Options) (string, bool) {
	return programKey(files, includes, opts, true)
}

// checkCacheKey is the type-check identity: source inputs only, no toolchain,
// because checking never invokes the C compiler.
func checkCacheKey(files, includes []string, opts driver.Options) (string, bool) {
	return programKey(files, includes, opts, false)
}

// cacheLookup returns the cached path for key, if it is still there.
func cacheLookup(dir, key string) (string, bool) {
	p := filepath.Join(dir, key)
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	return p, true
}

// cacheStoreBinary publishes a just-built binary under key by renaming it into
// the cache (used by `run`, which executes from the cache directly). The build
// already happened in a temporary directory on the same filesystem, so the
// rename is atomic; a concurrent process that published first wins harmlessly.
func cacheStoreBinary(dir, key, built string) (string, bool) {
	dst := filepath.Join(dir, key)
	if _, err := os.Stat(dst); err == nil {
		return dst, true
	}
	if err := os.Rename(built, dst); err != nil {
		if _, err := os.Stat(dst); err == nil {
			return dst, true
		}
		return "", false
	}
	pruneCache(dir)
	return dst, true
}

// cachePublishBinary copies src into the cache under key, leaving src in place
// (used by `build`, which must deliver the binary at its requested output
// path). A cache entry that already exists is the same content, so it is left
// untouched.
func cachePublishBinary(dir, key, src string) bool {
	dst := filepath.Join(dir, key)
	if _, err := os.Stat(dst); err == nil {
		return true
	}
	if err := copyFile(src, dst); err != nil {
		return false
	}
	pruneCache(dir)
	return true
}

// copyFile copies a regular file, used to mirror a build result into the cache.
func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// objCacheDir is the per-unit object store used by multi-unit `build`/`run`.
// Object files are small and a build produces several, so it has its own,
// larger retention limit.
func objCacheDir() string {
	d, ok := cacheRoot("obj")
	if !ok {
		return ""
	}
	pruneCacheKeep(d, objCacheKeep)
	return d
}

// pruneCache removes all but the newest cacheKeep entries.
func pruneCache(dir string) { pruneCacheKeep(dir, cacheKeep) }

// pruneCacheKeep removes all but the newest keep entries.
func pruneCacheKeep(dir string, keep int) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type entry struct {
		path string
		mod  time.Time
	}
	var files []entry
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, entry{filepath.Join(dir, e.Name()), info.ModTime()})
	}
	if len(files) <= keep {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.After(files[j].mod) })
	for _, f := range files[keep:] {
		_ = os.Remove(f.path)
	}
}
