// Package driver orchestrates the Zexi pipeline: source -> tokens -> AST ->
// typed program -> C -> native binary. It owns process-level concerns
// (temporary directories, invoking the C compiler) so that the pure stages
// stay pure and testable.
package driver

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"zexi/internal/ast"
	zenc "zexi/internal/codegen/c"
	"zexi/internal/diag"
	"zexi/internal/lexer"
	"zexi/internal/sema"
	"zexi/internal/token"
	"zexi/internal/types"
)

// Options controls a compilation.
type Options struct {
	// OptLevel is passed to the C compiler: "0", "1", "2", "3", or "s".
	OptLevel string
	// CC is the C compiler to invoke. Empty means $CC or "cc".
	CC string
	// Root is the project root directory. Named imports (`use foo;`,
	// `use pkg::util;`, `mod foo;`) are searched here as well as next to the
	// importing file, so a `src/main.zx` entry can reach modules at the
	// project root. Empty means derive it from the entry file (see
	// ProjectRoot).
	Root string
	// CFiles are extra C source files compiled and linked together with
	// the generated code — the implementation side of the C bridge (your
	// own glue code, or a C library's sources).
	CFiles []string
	// LinkLibs are libraries to link, as `-l<name>` (for example "m").
	LinkLibs []string
	// LibDirs are extra library search directories, as `-L<dir>`.
	LibDirs []string
	// IncludeDirs are extra header search directories, as `-I<dir>`,
	// used when compiling CFiles.
	IncludeDirs []string
	// Jobs is how many translation units to compile in parallel (0 picks
	// automatically; 1 forces the single-file path).
	Jobs int
	// ObjCacheDir, when set, caches compiled translation units by content:
	// a unit whose header, source, flags, and C compiler are unchanged is
	// linked from its stored object instead of being recompiled. Empty
	// disables it. Only multi-unit builds use it.
	ObjCacheDir string
	// Pthreads adds -pthread to the C compiler command line. The driver sets
	// it automatically when the program imports `thread`.
	Pthreads bool
	// Overlay supplies in-memory file contents (for unsaved editor buffers),
	// shadowing the disk for matching paths. Keys are cleaned to absolute,
	// symlink-resolved form when FrontEnd runs; values may be nil to mean
	// "deleted". The overlay is read-only from the driver's perspective.
	Overlay map[string][]byte
	// CheckOnly stops after type checking: no C is generated. The returned
	// Artifacts carry the semantic Info when checking produced one, even when
	// ok is false, so editor tooling can still answer queries over erroneous
	// programs. The regular Compile path is unaffected.
	CheckOnly bool
	// Backend picks the code generator: "" or "c" (the default, native C
	// backend), or "llvm" (MIR -> LLVM IR, linked with the backend's runtime
	// shim). The LLVM backend covers the mirrored MIR subset and rejects a
	// program that lowers to MIR outside it.
	Backend string
	// Bounds, when non-nil, is filled with the C backend's bounds-check
	// counters (checks emitted and checks elided). The C backend is the only
	// one that performs the elimination today.
	Bounds *zenc.BoundsStats
}

// Artifacts is the result of a successful front end + codegen run.
type Artifacts struct {
	Info *sema.Info
	CSrc string
	// FileID is the id of the source file in the emitter's table.
	FileID int
	// CExtra holds additional C source contents (as strings) to compile
	// and link into the binary, such as the networking runtime.
	CExtra []string
	// CHeader and CUnits hold the program split into several translation
	// units (a shared header plus function bodies) when compiling in
	// parallel; when empty, CSrc is the whole program.
	CHeader string
	CUnits  []string
	// NeedsPthread is set when the program uses the `thread` module, so the
	// C compiler is invoked with -pthread.
	NeedsPthread bool
	// LinkLibs are libraries the program itself asked for with
	// `#[link("name")]`, in source order, appended to Options.LinkLibs.
	LinkLibs []string
	// LinkDirs are directories the program asked for with `#[link_dir("path")]`,
	// appended to Options.LibDirs.
	LinkDirs []string
	// Files lists the on-disk source files the loader read (the entry points
	// plus every `use`/`import`/`mod` it reached), sorted. It is set even for
	// a CheckOnly front end, so a caller can hash a program's inputs before
	// deciding to build it.
	Files []string
	// Includes lists the `#[include("...")]` header names the program asked
	// for, in source order. Like Files, it is populated for a CheckOnly front
	// end so a run cache can invalidate on header edits.
	Includes []string
}

// FrontEnd runs lexing, parsing, type checking, and C generation. It returns
// the artifacts and whether the program is error-free. Diagnostics are
// reported to em; callers render them.
// backendIsLLVM reports whether the options select the LLVM backend.
func backendIsLLVM(opts Options) bool {
	return opts.Backend == "llvm"
}

func FrontEnd(path string, opts Options, em *diag.Emitter) (*Artifacts, bool) {
	return FrontEndFiles([]string{path}, opts, em)
}

// FrontEndFiles is FrontEnd for a program split across several source files.
// The files are parsed independently (each keeps its own identity for
// diagnostics) and loaded as modules (see modules.go). `use` / `import`
// declarations import library files: `use "helpers.zx";` or
// `import "helpers.zx";` loads a relative file, while `use math;`,
// `import http.server;`, and `use std::math;` load a library by name — searched
// next to the importing file, in a `lib/` folder beside it, and finally in the
// standard library embedded in the compiler. `mod name;` loads `name.zx` or
// `name/mod.zx`. An import binds the module to a qualifier (`as alias`, else the
// full path and its last segment) so qualified paths are resolved and their
// `pub` visibility checked before checking. Imports are transitive, every file
// is loaded at most once, and cycles are harmless (a file being loaded counts as
// loaded). The first path is treated as the program.
func FrontEndFiles(paths []string, opts Options, em *diag.Emitter) (*Artifacts, bool) {
	if len(paths) == 0 {
		em.Report(diag.New("E9021", "no input files"))
		return nil, false
	}
	l := newLoader(em)
	l.overlay = normalizeOverlay(opts.Overlay)
	l.root = ProjectRoot(paths[0], opts.Root)
	for i, path := range paths {
		id := l.loadDiskFile(path)
		if i == 0 {
			l.firstID = id
		}
	}
	if em.HasErrors() {
		if opts.CheckOnly {
			return &Artifacts{FileID: l.firstID}, false
		}
		return nil, false
	}
	l.finish()
	if em.HasErrors() {
		if opts.CheckOnly {
			return &Artifacts{FileID: l.firstID}, false
		}
		return nil, false
	}
	merged := l.merged

	info, semaDiags := sema.Check(merged)
	em.Report(semaDiags...)
	if em.HasErrors() {
		if opts.CheckOnly {
			return &Artifacts{Info: info, FileID: l.firstID, Files: l.diskPaths()}, false
		}
		return nil, false
	}
	if opts.CheckOnly {
		return &Artifacts{Info: info, FileID: l.firstID, Files: l.diskPaths(), Includes: collectIncludes(merged.Items)}, true
	}

	art := &Artifacts{Info: info, FileID: l.firstID, Files: l.diskPaths()}
	// Debug builds check integer overflow; release builds wrap (see
	// docs/03-memory-model.md). Division by zero panics in both.
	cgOpts := zenc.Options{DebugChecks: opts.OptLevel == "0", ProjectDir: l.root, Bounds: opts.Bounds}
	if jobs := splitJobs(opts, len(info.FnOrder)); jobs > 1 {
		header, units, cerr := zenc.GenerateSplit(info, cgOpts, jobs)
		if cerr != nil {
			em.Report(diag.New("E9001", "code generation failed: %v", cerr))
			return nil, false
		}
		switch {
		case len(units) > 1:
			art.CHeader, art.CUnits = header, units
		case len(units) == 1:
			art.CSrc = header + units[0]
		default:
			art.CSrc = header
		}
	} else {
		csrc, cerr := zenc.Generate(info, cgOpts)
		if cerr != nil {
			em.Report(diag.New("E9001", "code generation failed: %v", cerr))
			return nil, false
		}
		art.CSrc = csrc
	}

	// Native code and libraries the program names in its own source. Appending
	// the text to the generated translation unit (rather than compiling it as a
	// separate file) means inline C can use the runtime helpers the generated
	// code already defines: `zx_String`, the Vec/hash helpers, and anything a
	// `#[no_mangle]` function exposes.
	blocks, libs, linkDirs, includes, pthread := collectNative(merged.Items)
	art.Includes = includes
	if len(includes) > 0 {
		// Headers must come first: a `c` body, an inline C block, or a
		// generated declaration may use their types and macros. In split
		// builds the shared header carries them so every unit sees them.
		var inc strings.Builder
		inc.WriteString("// --- headers requested by `#[include(...)]` ---\n")
		for _, h := range includes {
			inc.WriteString(`#include "` + h + "\"\n")
		}
		if len(art.CUnits) > 1 {
			art.CHeader = inc.String() + art.CHeader
		} else {
			art.CSrc = inc.String() + art.CSrc
		}
	}
	if len(blocks) > 0 {
		// Blocks come last: they may call generated runtime helpers that are
		// defined above them in the translation unit.
		text := "\n// --- C source included from Zexi (`c \"\"\"...\"\"\"` blocks) ---\n" + strings.Join(blocks, "\n")
		if len(art.CUnits) > 1 {
			art.CUnits[0] += text
		} else {
			art.CSrc += text
		}
	}
	art.LinkLibs = libs
	art.LinkDirs = linkDirs
	if pthread {
		art.NeedsPthread = true
	}
	return art, true
}

// collectIncludes returns the distinct `#[include("...")]` header names on the
// program's items, in source order. The executable's own attrs count too, so a
// header used by a `fn` or `impl` method is found. Cached builds key on these
// headers' contents, so this must be available from a check-only front end.
func collectIncludes(items []ast.Item) []string {
	var includes []string
	seen := map[string]bool{}
	add := func(attrs []string) {
		for _, a := range attrs {
			if types.AttrName(a) != "include" {
				continue
			}
			hdr := strings.Trim(types.AttrArg(a), " \t\"'")
			if hdr == "" || seen[hdr] {
				continue
			}
			seen[hdr] = true
			includes = append(includes, hdr)
		}
	}
	for _, it := range items {
		switch d := it.(type) {
		case *ast.CBlock:
			add(d.Attrs)
		case *ast.FnDecl:
			add(d.Attrs)
		case *ast.StructDecl:
			add(d.Attrs)
		case *ast.EnumDecl:
			add(d.Attrs)
		case *ast.ImplBlock:
			for _, f := range d.Fns {
				add(f.Attrs)
			}
		}
	}
	return includes
}

// collectNative returns the `c r"..."` blocks, the libraries named by
// `#[link("name")]`, and whether pthread was asked for. Both are declarations
// in source, so a library can extend the program (a new syscall wrapper, a
// vendored C helper, a system library) without the compiler knowing about it.
func collectNative(items []ast.Item) (blocks, libs, linkDirs, includes []string, pthread bool) {
	seenLib := map[string]bool{}
	seenBlock := map[string]bool{}
	seenLinkDir := map[string]bool{}
	collect := func(attrs []string) {
		for _, a := range attrs {
			switch types.AttrName(a) {
			case "link":
				name := strings.Trim(types.AttrArg(a), " \t\"'")
				if name == "" {
					continue
				}
				if name == "pthread" {
					pthread = true
					continue
				}
				if seenLib[name] {
					continue
				}
				seenLib[name] = true
				libs = append(libs, name)
			case "link_dir":
				dir := strings.Trim(types.AttrArg(a), " \t\"'")
				if dir == "" {
					continue
				}
				if seenLinkDir[dir] {
					continue
				}
				seenLinkDir[dir] = true
				linkDirs = append(linkDirs, dir)
			}
		}
	}
	for _, it := range items {
		switch d := it.(type) {
		case *ast.CBlock:
			collect(d.Attrs)
			body := strings.TrimSpace(d.Body)
			if body == "" || seenBlock[body] {
				continue
			}
			seenBlock[body] = true
			blocks = append(blocks, body)
		case *ast.FnDecl:
			collect(d.Attrs)
		case *ast.StructDecl:
			collect(d.Attrs)
		case *ast.EnumDecl:
			collect(d.Attrs)
		case *ast.ImplBlock:
			for _, f := range d.Fns {
				collect(f.Attrs)
			}
		}
	}
	return blocks, libs, linkDirs, collectIncludes(items), pthread
}

// splitJobs decides how many translation units to compile in parallel: one
// for small programs (a second cc invocation would cost more than it saves),
// otherwise a capped number of CPUs.
func splitJobs(opts Options, fns int) int {
	if opts.Jobs == 1 {
		return 1
	}
	// Size-focused builds keep the single-file path: splitting duplicates
	// small runtime helpers across units, which costs a few KB of binary.
	if opts.OptLevel == "s" || opts.OptLevel == "z" {
		if opts.Jobs <= 0 {
			return 1
		}
	}
	n := opts.Jobs
	if n <= 0 {
		if fns < 64 {
			return 1
		}
		// Units are also the unit of incremental rebuild: an edit recompiles
		// only the units that hold the changed functions. At least 8 units keep
		// that to a fraction of the program even on small machines; more CPUs
		// than that still get their own units, up to 16.
		n = min(max(runtime.NumCPU(), 8), 16)
	}
	if n < 1 {
		n = 1
	}
	return n
}

// stdFS holds the standard library: small Zexi source files embedded in
// the compiler, importable with `use math;`, `use std::math;`,
// `import http.server;`, and the other facade paths — no installation needed.
//
//go:embed std/*.zx
var stdFS embed.FS

// Tokens returns the token stream for a file, for the `tokenize` command.
func Tokens(path string, em *diag.Emitter) ([]token.Token, int, bool) {
	src, err := os.ReadFile(path)
	if err != nil {
		em.Report(diag.New("E9020", "cannot read %s: %v", path, err))
		return nil, 0, false
	}
	fileID := em.AddFile(path, src)
	lx := lexer.New(fileID, 0, src)
	toks := lx.All()
	em.Report(lx.Errors()...)
	return toks, fileID, !em.HasErrors()
}

// Build compiles a source file to a native binary at outPath, returning the
// path of the emitted binary.
func Build(path, outPath string, opts Options, em *diag.Emitter) (string, bool) {
	return BuildFiles([]string{path}, outPath, opts, em)
}

// BuildFiles compiles a program made of several source files (see
// FrontEndFiles) to a native binary at outPath.
func BuildFiles(paths []string, outPath string, opts Options, em *diag.Emitter) (string, bool) {
	art, ok := FrontEndFiles(paths, opts, em)
	if !ok {
		return "", false
	}
	// When the program uses net/http, append the C networking runtime
	// (written to a temp file, like the generated C). Copy the caller's
	// slice first: Options is passed by value, and appending in place could
	// overwrite a caller's backing array.
	if len(art.CExtra) > 0 {
		cFiles := make([]string, 0, len(opts.CFiles)+len(art.CExtra))
		cFiles = append(cFiles, opts.CFiles...)
		for _, extra := range art.CExtra {
			f, err := os.CreateTemp("", "zexic-extra-*.c")
			if err != nil {
				em.Report(diag.New("E9002", "%v", err))
				return "", false
			}
			defer func() { _ = os.Remove(f.Name()) }()
			if _, err := f.WriteString(extra); err != nil {
				_ = f.Close()
				em.Report(diag.New("E9002", "%v", err))
				return "", false
			}
			_ = f.Close()
			cFiles = append(cFiles, f.Name())
		}
		opts.CFiles = cFiles
	}
	if outPath == "" {
		outPath = DefaultOutput(paths[0])
	}
	if art.NeedsPthread {
		opts.Pthreads = true
	}
	if len(art.LinkLibs) > 0 {
		opts.LinkLibs = append(append([]string(nil), opts.LinkLibs...), art.LinkLibs...)
	}
	if len(art.LinkDirs) > 0 {
		opts.LibDirs = append(append([]string(nil), opts.LibDirs...), art.LinkDirs...)
	}
	if backendIsLLVM(opts) {
		_, err := CompileLLVM(art.Info, outPath, opts, false)
		if err != nil {
			em.Report(diag.New("E9003", "%v", err))
			return "", false
		}
		return outPath, true
	}
	if len(art.CUnits) > 1 {
		if err := CompileUnits(art.CHeader, art.CUnits, outPath, opts); err != nil {
			em.Report(diag.New("E9002", "%v", err))
			return "", false
		}
	} else if err := CompileC(art.CSrc, outPath, opts); err != nil {
		em.Report(diag.New("E9002", "%v", err))
		return "", false
	}
	return outPath, true
}

// CompileC writes csrc to a temporary file and invokes the C compiler to
// produce a native binary at outPath.
func CompileC(csrc, outPath string, opts Options) error {
	dir, err := os.MkdirTemp("", "zexic-")
	if err != nil {
		return fmt.Errorf("creating temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	cfile := filepath.Join(dir, "out.c")
	if err := os.WriteFile(cfile, []byte(csrc), 0o644); err != nil {
		return fmt.Errorf("writing C source: %w", err)
	}

	cc, err := cCompiler(opts)
	if err != nil {
		return err
	}

	// Tree-shaking: each function/data gets its own section so the linker
	// can drop what the program never calls (only include what is used).
	args := append(commonCFlags(opts), "-o", outPath, cfile)
	// Extra C sources (the C side of the bridge) compile and link with
	// the generated code; libraries come last, as linkers require.
	args = append(args, opts.CFiles...)
	for _, dir := range opts.LibDirs {
		args = append(args, "-L"+dir)
	}
	for _, lib := range opts.LinkLibs {
		args = append(args, "-l"+lib)
	}
	// Drop sections no referenced symbol keeps alive (tree-shaking).
	if runtime.GOOS == "darwin" {
		args = append(args, "-Wl,-dead_strip")
	} else {
		args = append(args, "-Wl,--gc-sections")
	}
	cmd := exec.Command(cc, args...)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("c compiler (%s %s) failed: %w", cc, strings.Join(args, " "), err)
	}
	return nil
}

// CompileUnits compiles several translation units in parallel (each is the
// shared header plus one slice of function bodies) and links them with the
// extra C sources into a native binary at outPath. The units are the modular
// form of the generated C: the compiler front end never changes, only how
// the back end hands work to `cc`.
func CompileUnits(header string, units []string, outPath string, opts Options) error {
	dir, err := os.MkdirTemp("", "zexic-mod-")
	if err != nil {
		return fmt.Errorf("creating temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	if err := os.WriteFile(filepath.Join(dir, "zexi_gen.h"), []byte(header), 0o644); err != nil {
		return fmt.Errorf("writing generated header: %w", err)
	}

	cc, err := cCompiler(opts)
	if err != nil {
		return err
	}

	// The generated header lives in dir; user include dirs are already part
	// of the common flags, because a unit may use `#[include]` too.
	base := append(commonCFlags(opts), "-I"+dir)
	objs := make([]string, len(units))
	errs := make([]string, len(units))
	var wg sync.WaitGroup
	var unitKeyPrefix string
	if opts.ObjCacheDir != "" {
		// The salt uses the stable flags, not `base`: `base` carries the
		// per-build temp directory, which would change the key every time.
		unitKeyPrefix = objCacheSalt(cc, commonCFlags(opts), header)
	}
	for i, src := range units {
		objs[i] = filepath.Join(dir, fmt.Sprintf("unit%d.o", i))
		var cached, key string
		if unitKeyPrefix != "" {
			key = unitObjKey(unitKeyPrefix, src)
			cached = filepath.Join(opts.ObjCacheDir, key)
			if st, err := os.Stat(cached); err == nil && st.Mode().IsRegular() {
				// Reuse the stored object; the link reads it, never writes it.
				objs[i] = cached
				continue
			}
		}
		cfile := filepath.Join(dir, fmt.Sprintf("unit%d.c", i))
		if err := os.WriteFile(cfile, []byte("#include \"zexi_gen.h\"\n"+src), 0o644); err != nil {
			return fmt.Errorf("writing unit: %w", err)
		}
		wg.Add(1)
		go func(i int, key string) {
			defer wg.Done()
			args := append(append([]string{}, base...), "-c", cfile, "-o", objs[i])
			var stderr bytes.Buffer
			cmd := exec.Command(cc, args...)
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				errs[i] = fmt.Sprintf("compiling unit %d (%s): %v\n%s", i, cfile, err, stderr.String())
				return
			}
			if key != "" {
				publishObject(objs[i], filepath.Join(opts.ObjCacheDir, key))
			}
		}(i, key)
	}
	wg.Wait()
	for _, e := range errs {
		if e != "" {
			return fmt.Errorf("%s", e)
		}
	}

	// Extra C bridge sources are compiled during this final link invocation, so
	// carry the same signed-overflow semantics as generated translation units.
	args := append(commonCFlags(opts), "-o", outPath)
	args = append(args, objs...)
	args = append(args, opts.CFiles...)
	for _, libDir := range opts.LibDirs {
		args = append(args, "-L"+libDir)
	}
	for _, lib := range opts.LinkLibs {
		args = append(args, "-l"+lib)
	}
	if runtime.GOOS == "darwin" {
		args = append(args, "-Wl,-dead_strip")
	} else {
		args = append(args, "-Wl,--gc-sections")
	}
	cmd := exec.Command(cc, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("linker (%s) failed: %w\n%s", cc, err, stderr.String())
	}
	return nil
}

// DefaultOutput derives an output path from a source path: "a/b/hello.zx"
// becomes "hello" in the current directory.
func DefaultOutput(srcPath string) string {
	base := filepath.Base(srcPath)
	base = strings.TrimSuffix(base, filepath.Ext(base))
	if base == "" {
		base = "a.out"
	}
	return base
}

// cCompiler resolves the C compiler: Options.CC, then $CC, then "cc". It
// also verifies the program exists, so the failure is a clear diagnostic
// instead of an exec error from deep inside a build.
func cCompiler(opts Options) (string, error) {
	cc := opts.CC
	if cc == "" {
		cc = os.Getenv("CC")
	}
	if cc == "" {
		cc = "cc"
	}
	if _, err := exec.LookPath(cc); err != nil {
		return "", fmt.Errorf("c compiler %q not found; install gcc or clang, or set CC", cc)
	}
	return cc, nil
}

// commonCFlags is the flag set shared by every invocation that compiles or
// links generated code and C bridge sources. Keeping one list means the
// single-unit and split builds cannot drift (the split build previously
// dropped IncludeDirs while compiling its units).
func commonCFlags(opts Options) []string {
	args := []string{"-std=gnu11", optFlag(opts.OptLevel), "-fwrapv", "-ffunction-sections", "-fdata-sections"}
	if opts.Pthreads {
		args = append(args, "-pthread")
	}
	for _, dir := range opts.IncludeDirs {
		args = append(args, "-I"+dir)
	}
	return args
}

func optFlag(level string) string {
	switch level {
	case "", "2":
		return "-O2"
	case "s", "z":
		return "-Os"
	case "0", "1", "3":
		return "-O" + level
	default:
		return "-O2"
	}
}

// objCacheSalt hashes what every unit of one build shares: the compiler's
// identity, the flags, and the generated header. A unit's object depends on all
// three, so the salt is folded into each unit's key.
func objCacheSalt(cc string, flags []string, header string) string {
	h := sha256.New()
	io.WriteString(h, "zexi-obj-v1\x00"+cc+"\x00")
	if p, err := exec.LookPath(cc); err == nil {
		if st, err := os.Stat(p); err == nil {
			fmt.Fprintf(h, "ccstat=%d\x00%d\x00", st.Size(), st.ModTime().UnixNano())
		}
	}
	for _, f := range flags {
		io.WriteString(h, f+"\x00")
	}
	io.WriteString(h, "header\x00")
	io.WriteString(h, header)
	return hex.EncodeToString(h.Sum(nil))
}

// unitObjKey is the cache name for one unit's object: the shared salt plus the
// unit's own text. The unit's file wrapper is constant, so it is not hashed.
func unitObjKey(salt, src string) string {
	h := sha256.New()
	io.WriteString(h, salt+"\x00unit\x00"+src)
	return "obj-" + hex.EncodeToString(h.Sum(nil))
}

// publishObject stores a freshly compiled object in the cache via a temporary
// name and a rename, so a concurrent reader never sees a partial file. Failure
// only loses the cache entry, never the build.
func publishObject(src, dst string) {
	in, err := os.Open(src)
	if err != nil {
		return
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), "obj-*.tmp")
	if err != nil {
		return
	}
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		os.Remove(tmp.Name())
	}
}
