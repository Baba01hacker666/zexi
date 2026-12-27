// Package c lowers a checked Zexi program to C11 and hands it to the system C
// compiler. This is the M0 backend described in docs/04 §4.1: C is a portable,
// AOT compile target with a mature optimizer, not an interpreter. It buys
// Rust-class code quality and C-class binary size before we invest in a native
// emitter (M2).
//
// The emitted code is deliberately conservative: every function is `static`
// except `main` and `extern` declarations so the linker's section GC can drop
// what is unused.
//
// Value-producing expressions that contain statements (blocks, if/else) are
// emitted with GNU statement expressions, `({ ... })`. We therefore require a
// GCC/Clang-compatible `cc`, which is the same toolchain the design targets.
package c

import (
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"
	"strings"

	"zexi/internal/ast"
	"zexi/internal/sema"
	"zexi/internal/token"
	"zexi/internal/types"
)

// Options configures C emission.
type Options struct {
	// NoStd drops the standard headers for freestanding targets. Unused in M0.
	NoStd bool
	// DebugChecks turns on the checks that release builds elide: signed and
	// unsigned integer overflow on `+ - * -` panics instead of wrapping.
	// Division and modulo by zero always panic, in every profile, because
	// they are not a performance choice — they are undefined behaviour.
	DebugChecks bool
	// ProjectDir is the absolute directory of the program's entry file, baked
	// into the binary for the `project_dir()` builtin. Empty means "unknown",
	// and `project_dir()` then yields "".
	ProjectDir string
	// Bounds, when non-nil, receives how many statically known index checks
	// were emitted and how many were elided by conservative bounds-check
	// elimination. It is a diagnostic counter, not a compilation input.
	Bounds *BoundsStats
}

// BoundsStats counts bounds-checked indexes in the generated program.
type BoundsStats struct {
	Checked int // zx_bounds(...) calls emitted
	Elided  int // indexes proven in range and emitted unchecked
}

type gen struct {
	info *sema.Info
	w    *writer
	opts Options
	tmp  int
	// tmpPrefix namespaces temporaries. Inside a function it is derived from
	// the function's name and the counter restarts, so a function's C text
	// does not depend on how many temporaries earlier functions used.
	tmpPrefix string
	// argPre/argPost hold the declarations and destructors owed by the call
	// arguments currently being built. `cstr(<computed String>)` binds a
	// temporary: its declaration has to sit before the call (so the pointer
	// expression can name it) and its free after the call (so the buffer is not
	// freed while the callee still holds it). inCallArgs is the depth of that
	// context; outside a call there is nowhere to put them, and cstr keeps the
	// old intentional-leak behaviour.
	argPre     []string
	argPost    []string
	inCallArgs int
	counts     map[string]int
	scopes     []map[string]string
	arrays     map[string]*types.Type // array type name -> array type
	arrSeen    map[string]bool
	arrayOrder []string
	vecs       map[string]*types.Type // Vec handle struct name -> Vec type
	vecSeen    map[string]bool
	vecOrder   []string
	slices     map[string]*types.Type // slice struct name -> slice type
	sliceSeen  map[string]bool
	sliceOrder []string
	maps       map[string]*types.Type // HashMap handle struct name -> map type
	mapSeen    map[string]bool
	mapOrder   []string
	hashSeen   map[string]bool // key mangled names whose hash/eq helpers exist
	dropFrames []*dropFrame
	dropTypes  []*dropType
	dropSeen   map[string]bool
	loopFrames []int // drop-frame depth at the start of each active loop body
	loopLabels []loopLabel
	trapDepth  int  // compiler-generated constructs (matches) since the innermost loop
	hasString  bool // whether the program uses the builtin `String`
	hasChar    bool // whether a `char` value is printed (needs the UTF-8 helper)
	hasEprint  bool // whether `eprint`/`eprintln` is used (needs the stderr sink)
	// hasPanic marks that the program contains at least one run-time check
	// that can fail, so `zx_panicf` must be defined in the unit.
	hasPanic bool
	// externNames is the set of C-visible function names (`extern "C"`
	// declarations, `main`, and every ordinary function): locals mangle to
	// `zx_<name>`, which must never shadow one of these. A local `motto` would
	// otherwise hide the C function `zx_motto` it may need to call, so
	// `let motto = motto(x)` failed to compile with "called object is not a
	// function or function pointer".
	externNames map[string]bool
	// used is the set of functions reachable from `main`; unreachable
	// functions are omitted from the output entirely.
	used map[*sema.Fn]bool
	// split marks multi-unit emission: user functions, drop helpers, and
	// constants get external linkage so cross-unit references link, and
	// their definitions are collected in core (emitted into unit 0).
	split bool
	core  *writer
	// pendingMoves tracks owned pattern bindings that were copied out for a
	// guard and must be taken (moved) once the guard succeeds.
	pendingMoves []pendingMove
	// subExpr counts the active value-position sub-writers (match/if/loop
	// values built as one statement expression). Inside one, a hoisted
	// temporary would be scoped to the expression while its destructor is
	// registered on the enclosing frame, so receivers that must outlive a
	// borrow stay bound inside the expression instead of being hoisted.
	subExpr int
	// borrowOutlives counts the contexts where a produced borrow escapes the
	// function or block (a return value, an assignment). A temporary receiver
	// of `as_str`/`as_bytes` must not be dropped at scope exit there: the
	// borrow would dangle, so it stays bound inside the expression (leaking,
	// as before lifetimes are tracked). A `let` binding keeps the borrow in
	// the same scope, so the temporary is materialized and dropped at scope
	// exit instead.
	borrowOutlives int
	// freeTemps is set while lowering an escaping expression whose result
	// cannot hold a borrow, so its temporaries can still be dropped.
	freeTemps bool
	// lambdas maps each closure to its emission index, in source order.
	lambdas map[*ast.LambdaExpr]int
	// ret is the declared return type of the function being emitted, used to
	// coerce a returned array borrow into a slice.
	ret *types.Type
	// boundsFacts are loop-variable ranges proven while their loop body is
	// being emitted. A fact is dropped when the loop ends, and killed if the
	// variable (or the slice whose length it was compared against) is
	// assigned or borrowed exclusively inside the body.
	boundsFacts []boundsFact
}

// boundsFact records that loop variable `cvar` is in `[0, hi)` throughout the
// current loop body. When `sliceC` is set, the body's exclusive bound is also
// the length of that local slice, so indexing `sliceC` with the variable is in
// range too.
type boundsFact struct {
	cvar   string
	hi     int64
	sliceC string
	dead   bool
}

// pendingMove is an owned pattern binding whose move out of the scrutinee is
// deferred until a guard has passed.
type pendingMove struct {
	name string
	ty   *types.Type
	expr string
}

// loopLabel are the jump targets of one source-level loop.
type loopLabel struct {
	brk, cont         string
	brkUsed, contUsed bool   // whether a jump inside a trap targets the label
	outerTrap         int    // trapDepth to restore when the loop body ends
	result            string // C temp receiving a `break <expr>` value, or "" (see loopResult)
}

// dropFrame is the set of locals declared in one lexical scope, in declaration
// order; destructors run in reverse. It also holds the scope's deferred
// expressions, which run (last-in-first-out) before the destructors.
type dropFrame struct {
	vars   []dropVar
	defers []ast.Expr
}

type dropVar struct {
	cname string
	ty    *types.Type
}

// dropType is a type that needs generated destructor/move helpers.
type dropType struct {
	name string // mangled, used as `zx_drop_<name>`
	t    *types.Type
}

type writer struct {
	b      strings.Builder
	indent int
}

func (w *writer) line(format string, a ...any) {
	for range w.indent {
		w.b.WriteString("    ")
	}
	fmt.Fprintf(&w.b, format, a...)
	w.b.WriteByte('\n')
}

func (w *writer) write(format string, a ...any) { fmt.Fprintf(&w.b, format, a...) }

// raw appends already-formatted text (including its own newlines/indentation).
func (w *writer) raw(s string) { w.b.WriteString(s) }

// Generate emits a complete C translation unit for the program.
func Generate(info *sema.Info, opts Options) (string, error) {
	g := newGen(info, opts)
	g.emitPrefix()
	g.w.raw("// Command-line argument storage (defined once per program).\nint zx_argc;\nchar **zx_argv;\n\n")
	for _, fn := range g.reachableFns() {
		g.funcDef(fn)
	}
	g.lateRuntime()
	return g.w.b.String(), nil
}

// GenerateSplit emits the program as one shared header plus n translation
// units (reachable function bodies dealt round-robin), so the driver can
// compile them in parallel. Every generated symbol is `static` except the
// argument globals, so each unit may include the full header without link
// conflicts and the linker's section GC drops what a unit does not use.
func GenerateSplit(info *sema.Info, opts Options, n int) (string, []string, error) {
	if n <= 1 {
		s, err := Generate(info, opts)
		return s, nil, err
	}
	g := newGen(info, opts)
	g.split = true
	g.core = &writer{}
	g.emitPrefix()
	header := g.w.b.String()

	fns := g.reachableFns()
	if len(fns) == 0 {
		return header, nil, nil
	}
	if len(fns) < n {
		n = len(fns)
	}
	writers := make([]*writer, n)
	for i := range writers {
		writers[i] = &writer{}
	}
	for _, fn := range fns {
		g.w = writers[unitOf(fn, n)]
		g.funcDef(fn)
	}
	// The char printer is discovered while emitting bodies; each unit gets
	// its own static copy (unused ones are dropped by the linker).
	units := make([]string, n)
	for i, w := range writers {
		g.w = w
		g.lateRuntime()
		body := w.b.String()
		if i == 0 {
			body = "// Command-line argument storage (defined once per program).\nint zx_argc;\nchar **zx_argv;\n\n" + g.core.b.String() + body
		}
		units[i] = body
	}
	return header, units, nil
}

// unitOf assigns a function to a translation unit by hashing its name, not by
// its position in the program. Positional assignment reshuffles every later
// function whenever one is added or removed, which would invalidate every
// unit's cached object; a name hash keeps each function in the same unit.
func unitOf(fn *sema.Fn, n int) int {
	h := fnv.New32a()
	h.Write([]byte(funcName(fn)))
	return int(h.Sum32() % uint32(n))
}

// fnTmpPrefix is the temporary-name prefix for one function's body. Temporaries
// are function-local C names, so a per-function prefix only has to be stable,
// and a 64-bit name hash makes accidental clashes irrelevant in practice.
func fnTmpPrefix(fn *sema.Fn) string {
	h := fnv.New64a()
	h.Write([]byte(funcName(fn)))
	return fmt.Sprintf("zx__%016x_t", h.Sum64())
}

func newGen(info *sema.Info, opts Options) *gen {
	g := &gen{info: info, w: &writer{}, opts: opts, tmpPrefix: "zx__t", counts: map[string]int{}, arrays: map[string]*types.Type{}, arrSeen: map[string]bool{}, vecs: map[string]*types.Type{}, vecSeen: map[string]bool{}, slices: map[string]*types.Type{}, sliceSeen: map[string]bool{}, maps: map[string]*types.Type{}, mapSeen: map[string]bool{}, hashSeen: map[string]bool{}, dropSeen: map[string]bool{}, externNames: map[string]bool{}}
	g.used = info.ReachedFns()
	g.lambdas = map[*ast.LambdaExpr]int{}
	for i, l := range info.ClosureOrd {
		g.lambdas[l] = i
	}
	for _, fn := range info.FnOrder {
		g.externNames[funcName(fn)] = true
	}
	return g
}

// emitPrefix emits everything that is not a user function body: preamble,
// array/drop helpers, runtime, type definitions, constants, prototypes.
func (g *gen) emitPrefix() {
	g.preamble()
	g.collectArrayTypes()
	g.collectVecTypes()
	g.collectMapTypes()
	// `keys_vec`/`values_vec` materialize a Vec of the map's key or value type,
	// which no source type mentions; collect them once the maps are known.
	g.collectMapVecTypes()
	// The `&[u8]` view that String::from_bytes/as_bytes use appears in no
	// declared type, so register it only for a program that has Strings at all
	// (any such call needs one). Gating keeps String-free programs as small as
	// before: examples/hello.zx must not grow the entire String runtime.
	if g.hasString {
		g.seedByteSlice()
	}
	g.collectDropTypes()
	// The collectors above walk maps, so the order they recorded array, slice,
	// Vec and HashMap types in is random in Go — the generated C then differed
	// between two runs of the same compiler. Sorting the orders here (after all
	// four collectors have run, before anything is emitted) makes the output
	// reproducible without changing what is emitted: every type definition's
	// dependencies are resolved by name at emission, not by list position.
	sort.Strings(g.arrayOrder)
	sort.Strings(g.sliceOrder)
	sort.Strings(g.vecOrder)
	sort.Strings(g.mapOrder)
	g.runtime()
	g.typeDefs()
	g.sliceRuntime()
	g.dropFuncs()
	// The Vec and HashMap helpers call the destructors, so they come after
	// dropFuncs has declared them.
	g.vecRuntimeProtos()
	g.vecRuntime()
	g.mapRuntime()
	g.constants()
	g.prototypes()
	g.closureRecords()
	g.closureDefs()
}

// reachableFns returns the emitted function bodies, in declaration order.
func (g *gen) reachableFns() []*sema.Fn {
	var out []*sema.Fn
	for _, fn := range g.info.FnOrder {
		if fn.Decl.Body != nil && g.used[fn] {
			out = append(out, fn)
		}
	}
	return out
}

// charRuntime emits the UTF-8 `char` printer, but only for programs that print
// one, so that trivial programs keep producing minimal C.
func (g *gen) charRuntime() {
	if !g.hasChar {
		return
	}
	g.w.line("")
	if !g.hasString {
		// The `String` runtime defines the UTF-8 encoder; when a program only
		// prints a `char` (and never uses `String`), emit it here instead.
		g.w.line("// A `char` is a Unicode scalar value, so printing it writes its UTF-8")
		g.w.line("// encoding (not just the low byte).")
		g.w.line("static int zx_utf8_encode(unsigned int c, char *out) {")
		g.w.line("    if (c < 0x80) { out[0] = (char)c; return 1; }")
		g.w.line("    if (c < 0x800) { out[0] = (char)(0xC0 | (c >> 6)); out[1] = (char)(0x80 | (c & 0x3F)); return 2; }")
		g.w.line("    if (c < 0x10000) { out[0] = (char)(0xE0 | (c >> 12)); out[1] = (char)(0x80 | ((c >> 6) & 0x3F)); out[2] = (char)(0x80 | (c & 0x3F)); return 3; }")
		g.w.line("    out[0] = (char)(0xF0 | (c >> 18)); out[1] = (char)(0x80 | ((c >> 12) & 0x3F)); out[2] = (char)(0x80 | ((c >> 6) & 0x3F)); out[3] = (char)(0x80 | (c & 0x3F)); return 4;")
		g.w.line("}")
		g.w.line("")
	}
	g.w.line("static int zx_print_char(uint32_t c) {")
	g.w.line("    char buf[4];")
	g.w.line("    int n = zx_utf8_encode(c, buf);")
	g.w.line("    return (int)fwrite(buf, 1, (size_t)n, stdout);")
	g.w.line("}")
}

func (g *gen) preamble() {
	g.w.line("// Generated by zexic from Zexi source. Do not edit.")
	g.w.line("#include <stdint.h>")
	g.w.line("#include <stdbool.h>")
	g.w.line("#include <float.h>")
	g.w.line("#include <math.h>")
	g.w.line("#include <stddef.h>")
	g.w.line("#include <stdio.h>")
	g.w.line("#include <stdlib.h>")
	g.w.line("#include <string.h>")
	g.w.line("#include <stdarg.h>")
	g.w.line("#include <unistd.h>")
	// print/println of a String or str to stdout (see printOne): the bytes are
	// written directly, with no format parsing and no strlen. It is inline, so
	// programs that never print a string carry an unused definition for free.
	g.w.line("/* print/println of a String or str: write the bytes directly. */")
	g.w.line("static inline void zx_put_bytes(const char *p, size_t n, int nl) {")
	g.w.line("    if (n) fwrite_unlocked(p, 1, n, stdout);")
	g.w.line("    if (nl) putc_unlocked('\\n', stdout);")
	g.w.line("}")
	g.w.line("")
	g.w.line("")
	g.w.line("// Overflow detection uses the compiler builtins when they exist; without")
	g.w.line("// them the checked helpers fall back to plain (wrapping) arithmetic.")
	g.w.line("#if defined(__GNUC__) || defined(__clang__)")
	g.w.line("#define ZX_OVERFLOW_BUILTINS 1")
	g.w.line("#define ZX_NORETURN __attribute__((noreturn))")
	g.w.line("#else")
	g.w.line("#define ZX_NORETURN")
	g.w.line("#endif")
	g.w.line("")
	g.w.line("// Defined only when a `char` is printed.")
	g.w.line("static int zx_print_char(uint32_t c);")
	g.w.line("")
	g.w.line("// Defined only when `eprint`/`eprintln` is used; `printf`'s stderr twin.")
	g.w.line("static void zx_eprintf(const char *fmt, ...);")
	g.w.line("")
	g.w.line("// Defined only when the program can panic at run time.")
	g.w.line("static ZX_NORETURN void zx_panicf(const char *fmt, ...);")
	g.w.line("")
	g.w.line("// Command-line arguments, captured by `main` for arg_count()/arg_at().")
	g.w.line("extern int zx_argc;")
	g.w.line("extern char **zx_argv;")
	g.w.line("static int zx_arg_count(void) { return zx_argc; }")
	g.w.line("")
}

// runtime emits helpers that the generated code may call. Each is emitted only
// when the program actually uses the corresponding feature, so trivial programs
// produce minimal C.
func (g *gen) runtime() {
	if len(g.arrayOrder) > 0 || len(g.vecOrder) > 0 || len(g.mapOrder) > 0 || len(g.sliceOrder) > 0 {
		g.hasPanic = true
		g.boundsHelper()
	}
	if g.hasString {
		// The allocator can fail, which is a panic path.
		g.hasPanic = true
		g.w.raw(zxStringRuntime)
	}
	// Which arithmetic needs checking is only known once bodies are lowered,
	// and C requires a declaration before the first use, so a debug build
	// emits the whole (tiny) family here. Unused helpers are dropped by the
	// linker's section GC.
	g.closureRuntime()
	if g.opts.DebugChecks {
		for _, ct := range intCTypes {
			for _, op := range []string{"add", "sub", "mul"} {
				g.arithHelper(op, ct)
			}
			if strings.HasPrefix(ct, "int") {
				g.arithHelper("neg", ct)
			}
		}
	}
}

// closureRuntime defines the value behind `fn(..) -> ..`: a pointer to a
// record holding the C function to run and, for a closure, the captured
// values. Named functions share a static record with a negative count, so a
// call through a value never needs a null or ownership check. Heap records are
// reference counted: copying a `fn` value retains them, dropping one releases
// them, and the last release runs the generated destructor for the captures
// before freeing the record.
func (g *gen) closureRuntime() {
	g.w.line("")
	g.w.line("// A function value is a pointer to one of these. Named functions point at a")
	g.w.line("// static record (rc = -1, never freed); a closure points at a heap record")
	g.w.line("// whose captured values follow the header. `drop` is the generated")
	g.w.line("// destructor for those captures; static records leave it NULL.")
	g.w.line("typedef struct { long rc; void *fn; void (*drop)(void *); } zx_Closure;")
	g.w.line("")
	g.w.line("// A closure record can be shared across threads (thread::spawn and the")
	g.w.line("// worker pool), so its count is updated atomically when the compiler has")
	g.w.line("// the builtins; otherwise the single-threaded fallback is used.")
	g.w.line("#if defined(__GNUC__) || defined(__clang__)")
	g.w.line("#define ZX_CLO_ADD(p, v) __atomic_add_fetch((p), (v), __ATOMIC_RELAXED)")
	g.w.line("#define ZX_CLO_SUB(p, v) __atomic_sub_fetch((p), (v), __ATOMIC_RELAXED)")
	g.w.line("#else")
	g.w.line("#define ZX_CLO_ADD(p, v) ((*(p) += (v)))")
	g.w.line("#define ZX_CLO_SUB(p, v) ((*(p) -= (v)))")
	g.w.line("#endif")
	g.w.line("")
	g.w.line("// Copying a `fn` value shares the record, so it takes another reference.")
	g.w.line("// Static records (rc < 0) and empty slots ignore the retain.")
	g.w.line("static void *zx_clo_retain(void *clo) {")
	g.w.line("    zx_Closure *c = (zx_Closure *)clo;")
	g.w.line("    if (c != NULL && c->rc > 0) ZX_CLO_ADD(&c->rc, 1);")
	g.w.line("    return clo;")
	g.w.line("}")
	g.w.line("")
	g.w.line("// The last owner releases its reference, drops the captures, and frees")
	g.w.line("// the record. Static records and empty slots need no work.")
	// GCC folds a statically known `rc = -1` argument and then reports the
	// `free` below — unreachable — as freeing a non-heap object. The guard is
	// real; silence the false positive for this function only.
	g.w.line("#if defined(__GNUC__) && !defined(__clang__)")
	g.w.line("#pragma GCC diagnostic push")
	g.w.line("#pragma GCC diagnostic ignored \"-Wfree-nonheap-object\"")
	g.w.line("#endif")
	g.w.line("static void zx_clo_release(void *clo) {")
	g.w.line("    zx_Closure *c = (zx_Closure *)clo;")
	g.w.line("    if (c == NULL) return;")
	g.w.line("    /* A static record (rc = -1) belongs to the program image, not the")
	g.w.line("       heap, and must never be freed. The guard reads the count through a")
	g.w.line("       volatile so GCC cannot fold a statically known argument to a constant")
	g.w.line("       rc, drop this branch, and then warn \"-Wfree-nonheap-object: free")
	g.w.line("       called on unallocated object\" — a false positive that used to reach")
	g.w.line("       every build passing a plain function value to a callback API. */")
	g.w.line("    if (c->rc < 0) return;")
	g.w.line("    if (*(volatile long *)&c->rc == 0) return;")
	g.w.line("    if (ZX_CLO_SUB(&c->rc, 1) == 0) {")
	g.w.line("        if (c->drop != NULL) c->drop(c);")
	g.w.line("        free(c);")
	g.w.line("    }")
	g.w.line("}")
	g.w.line("#if defined(__GNUC__) && !defined(__clang__)")
	g.w.line("#pragma GCC diagnostic pop")
	g.w.line("#endif")
	g.w.line("")
	g.w.line("static void *zx_clo_alloc(void *fn, void (*drop)(void *), size_t size) {")
	g.w.line("    zx_Closure *c = (zx_Closure *)calloc(1, size);")
	g.w.line("    if (c == NULL) {")
	g.w.line("        fputs(\"zexi: out of memory\\n\", stderr);")
	g.w.line("        exit(70);")
	g.w.line("    }")
	g.w.line("    c->rc = 1;")
	g.w.line("    c->fn = fn;")
	g.w.line("    c->drop = drop;")
	g.w.line("    return (void *)c;")
	g.w.line("}")
}

// lateRuntime emits the helpers whose need is only discovered while lowering
// bodies. Like the `char` printer, each unit that needs one gets its own
// static copy; the linker drops the copies it does not use.
func (g *gen) lateRuntime() {
	g.charRuntime()
	g.eprintRuntime()
	if g.hasPanic {
		g.panicHelper()
	}
}

// eprintRuntime defines `zx_eprintf`, the stderr twin of `printf`. `print` and
// `eprint` differ only in this sink, so the rest of the printing code does not
// need to know which stream it is writing to.
func (g *gen) eprintRuntime() {
	if !g.hasEprint {
		return
	}
	g.w.line("")
	g.w.line("// Write to stderr with the same formatting as printf (stdout's twin).")
	g.w.line("static void zx_eprintf(const char *fmt, ...) {")
	g.w.line("    va_list ap;")
	g.w.line("    fflush(stdout);")
	g.w.line("    va_start(ap, fmt);")
	g.w.line("    vfprintf(stderr, fmt, ap);")
	g.w.line("    va_end(ap);")
	g.w.line("    fflush(stderr);")
	g.w.line("}")
}

// panicHelper defines `zx_panicf`, the single exit path for every run-time
// fault. stdout is flushed first: C buffers it when it is not a terminal, so
// without this a panic would silently swallow everything the program had
// already printed.
func (g *gen) panicHelper() {
	g.w.line("")
	g.w.line("// Report a run-time fault and stop. stdout is flushed so output")
	g.w.line("// produced before the panic is not lost in the C buffer.")
	g.w.line("static ZX_NORETURN void zx_panicf(const char *fmt, ...) {")
	g.w.line("    va_list ap;")
	g.w.line("    fflush(stdout);")
	g.w.line(`    fputs("zexi panic: ", stderr);`)
	g.w.line("    va_start(ap, fmt);")
	g.w.line("    vfprintf(stderr, fmt, ap);")
	g.w.line("    va_end(ap);")
	g.w.line(`    fputc('\n', stderr);`)
	g.w.line("    fflush(stderr);")
	g.w.line("    exit(101);")
	g.w.line("}")
	g.w.line("")
}

// arithOps names the overflow-checked arithmetic helpers.
var arithOps = map[string]string{"add": "add", "sub": "subtract", "mul": "multiply"}

// arithSymbols is the C source operator, as a string, used by the wrapping
// helpers that have no builtin call.
var arithSymbols = map[string]string{"add": "+", "sub": "-", "mul": "*"}

// checkedArithName is the name of the overflow-checked helper for `op` on the
// C type `ct`.
func checkedArithName(op, ct string) string {
	return "zx_" + op + "_" + strings.ReplaceAll(ct, " ", "")
}

// intCTypes lists the C spelling of every Zexi integer type. On some platforms
// two of these are the same underlying type, which is fine: the helpers differ
// by name, and unused ones cost nothing.
var intCTypes = []string{
	"int8_t", "int16_t", "int32_t", "int64_t", "intptr_t",
	"uint8_t", "uint16_t", "uint32_t", "uint64_t", "size_t",
}

// wantCheckedArith returns the name of the checked helper for `op` on `ct`.
// Debug builds emit the whole family in the preamble, so a helper is never
// referenced before its declaration.
func (g *gen) wantCheckedArith(op, ct string) string {
	g.hasPanic = true
	return checkedArithName(op, ct)
}

// arithHelper emits one overflow-checked arithmetic helper. The check uses the
// compiler builtins when they exist and degrades to wrapping arithmetic when
// they do not, so the generated C stays portable.
func (g *gen) arithHelper(op, ct string) {
	name := checkedArithName(op, ct)
	signed := strings.HasPrefix(ct, "int")
	if op == "neg" {
		g.w.line("static inline %s %s(%s a) {", ct, name, ct)
		g.w.line("#ifdef ZX_OVERFLOW_BUILTINS")
		if signed {
			g.w.line(`    if (a == %s) zx_panicf("attempt to negate with overflow");`, cMinValue(ct))
		}
		g.w.line("#endif")
		g.w.line("    return (%s)(-a);", ct)
		g.w.line("}")
		return
	}
	// Unsigned arithmetic wraps by definition: the C standard defines it as
	// the value mod 2^n, so there is no overflow to check and a debug panic
	// would be a false alarm (the signed checker below is what guards the
	// overflow-havalanche the language promises to report in debug).
	if !signed {
		g.w.line("static inline %s %s(%s a, %s b) {", ct, name, ct, ct)
		g.w.line("    return (%s)(a %s b);", ct, arithSymbols[op])
		g.w.line("}")
		return
	}
	builtin := "__builtin_" + op + "_overflow"
	g.w.line("static inline %s %s(%s a, %s b) {", ct, name, ct, ct)
	g.w.line("#ifdef ZX_OVERFLOW_BUILTINS")
	g.w.line("    %s r;", ct)
	g.w.line(`    if (%s(a, b, &r)) zx_panicf("attempt to %s with overflow");`, builtin, arithOps[op])
	g.w.line("    return r;")
	g.w.line("#else")
	g.w.line("    return (%s)(a %s b);", ct, arithSymbols[op])
	g.w.line("#endif")
	g.w.line("}")
}

// cMinValue returns a fully defined C expression for the smallest value of the
// signed integer type ct. `(ct)1 << (bits-1)` shifts into the sign bit, which
// is undefined; complementing the largest value is not.
func cMinValue(ct string) string {
	return fmt.Sprintf("(%s)(~(%s)(((uint64_t)1 << (sizeof(%s) * 8 - 1)) - 1))", ct, ct, ct)
}

func (g *gen) boundsHelper() {
	g.w.line("// Bounds-checked array index: panics with a message instead of reading")
	g.w.line("// out of bounds. (M0-alpha: no backtrace yet.)")
	g.w.line("static inline int64_t zx_bounds(int64_t i, int64_t n) {")
	g.w.line("    if (i < 0) { i += n; }")
	g.w.line("    if (i < 0 || i >= n) {")
	g.w.line(`        zx_panicf("index %%lld out of bounds for length %%lld", (long long)i, (long long)n);`)
	g.w.line("    }")
	g.w.line("    return i;")
	g.w.line("}")
	g.w.line("")
}

// sliceRuntime emits the helpers slices share. It runs after typeDefs because
// the `String` conversions name a slice struct.
func (g *gen) sliceRuntime() {
	if len(g.sliceOrder) == 0 {
		return
	}
	g.w.line("// Bounds-check a sub-slice range, panicking on an inverted or out-of-range")
	g.w.line("// pair, and normalize negative bounds the way indexing does. An omitted")
	g.w.line("// upper bound is passed as the length.")
	g.w.line("static inline void zx_slice_check(int64_t *lo, int64_t *hi, int64_t n) {")
	g.w.line("    if (*lo < 0) { *lo += n; }")
	g.w.line("    if (*hi < 0) { *hi += n; }")
	g.w.line("    if (*lo < 0 || *hi < *lo || *hi > n) {")
	g.w.line(`        zx_panicf("slice %%lld..%%lld out of bounds for length %%lld", (long long)*lo, (long long)*hi, (long long)n);`)
	g.w.line("    }")
	g.w.line("}")
	g.w.line("")
	if g.hasString && g.slices["zx_slice_u8"] != nil {
		g.w.line(zxSliceStringRuntime)
	}
}

// zxSliceStringRuntime bridges the owning `String` and a borrowed `&[u8]`.
const zxSliceStringRuntime = `
static void zx_string_grow_bytes(zx_String *s, zx_slice_u8 v) {
    /* v may point into this string's own buffer (s.push_bytes(s.as_bytes()));
       remember its offset and re-derive it after the reserve may realloc. */
    const uint8_t *src = v.ptr;
    long off = -1;
    if (s->ptr) {
        uintptr_t base = (uintptr_t)s->ptr, here = (uintptr_t)v.ptr;
        if (here >= base && here <= base + (uintptr_t)s->len) off = (long)(here - base);
    }
    zx_string_reserve(s, v.len);
    if (off >= 0) src = (const uint8_t *)s->ptr + off;
    memmove(s->ptr + s->len, src, v.len);
    s->len += v.len;
    s->ptr[s->len] = 0;
}

static inline void zx_string_push_bytes(zx_String *s, zx_slice_u8 v) {
    if (v.len == 0) return;
    size_t len = s->len;
    if (s->cap > len + v.len) {
        memmove(s->ptr + len, v.ptr, v.len);
        s->ptr[len + v.len] = 0;
        s->len = len + v.len;
        return;
    }
    zx_string_grow_bytes(s, v);
}

static zx_slice_u8 zx_string_as_bytes(const zx_String *s) {
    zx_slice_u8 r;
    r.ptr = (uint8_t *)(s->ptr ? s->ptr : (char *)"");
    r.len = s->len;
    return r;
}

/* Copy a byte slice into a new owned String. The bytes need not be
   NUL-terminated and may contain any byte value. */
static zx_String zx_string_from_bytes(zx_slice_u8 b) {
    zx_String s;
    s.len = b.len;
    s.ptr = (char *)malloc(s.len + 1);
    if (!s.ptr) zx_panicf("out of memory");
    if (s.len) memcpy(s.ptr, b.ptr, s.len);
    s.ptr[s.len] = 0;
    s.cap = s.len + 1;
    return s;
}
`

// constCType renders a constant's type with `const` attached exactly once.
// ctype already includes `const` for `str` (whose characters are const, not
// the pointer itself), so prefixing it blindly would emit `const const`.
func constCType(t *types.Type) string {
	c := ctype(t)
	if strings.HasPrefix(c, "const ") {
		return c
	}
	return "const " + c
}

func (g *gen) constants() { // Emit in source order for stable output.
	for _, it := range g.info.File.Items {
		d, ok := it.(*ast.ConstDecl)
		if !ok {
			continue
		}
		cn, ok := g.info.Consts[d.Name]
		if !ok {
			continue
		}
		if g.split {
			// Declaration in the header, definition in the core unit.
			g.w.line("extern %s %s;", constCType(cn.Ty), cname(cn.Name))
			g.core.line("%s %s = %s;", constCType(cn.Ty), cname(cn.Name), constLiteral(cn.Val, cn.Ty))
			continue
		}
		g.w.line("static %s %s = %s;", constCType(cn.Ty), cname(cn.Name), constLiteral(cn.Val, cn.Ty))
	}
	g.w.line("")
}

// typeDefs emits C declarations for every Zexi struct and enum, in dependency
// order so that by-value fields refer to complete types. All names are
// forward-declared first, which also permits self-referential pointers.
func (g *gen) typeDefs() {
	if len(g.info.StructOrd) == 0 && len(g.info.EnumOrd) == 0 && len(g.arrayOrder) == 0 && len(g.vecOrder) == 0 && len(g.mapOrder) == 0 && len(g.sliceOrder) == 0 {
		return
	}
	for _, s := range g.info.StructOrd {
		g.w.line("typedef struct %s %s;", typeName(s.Name), typeName(s.Name))
	}
	for _, e := range g.info.EnumOrd {
		g.w.line("typedef struct %s %s;", typeName(e.Name), typeName(e.Name))
	}
	for _, name := range g.arrayOrder {
		g.w.line("typedef struct %s %s;", name, name)
	}
	// A slice is a fat pointer `(ptr, len)`; only the element pointer appears, so
	// the definition is complete as soon as nominal element types are forward
	// declared.
	for _, name := range g.sliceOrder {
		g.w.line("typedef struct { %s *ptr; size_t len; } %s;", ctype(g.slices[name].Elem), name)
	}
	// A Vec handle holds its element behind a pointer, so its definition is
	// order-independent and can precede the structs that embed it by value.
	g.vecForwardDecls()
	g.vecDefs()
	g.mapForwardDecls()
	g.mapDefs()
	g.w.line("")
	for _, name := range g.typeOrder() {
		switch {
		case g.info.Structs[name] != nil:
			g.emitStructDef(g.info.Structs[name])
		case g.info.Enums[name] != nil:
			g.emitEnumDef(g.info.Enums[name])
		case g.arrays[name] != nil:
			g.emitArrayDef(name, g.arrays[name])
		}
	}
	// Hash map slots embed their key and value by value, so they come after
	// every nominal type they can reach (a map of enums, an enum holding a
	// map, and deeper cycles through Vec all work).
	g.mapPairDefs()
	g.w.line("")
}

// emitArrayDef emits a struct wrapping a C array so that Zexi arrays are
// first-class values (assignable, returnable) rather than decaying pointers.
func (g *gen) emitArrayDef(name string, t *types.Type) {
	g.w.line("struct %s {", name)
	g.w.indent++
	if t.Len <= 0 {
		g.w.line("char e;")
	} else {
		g.w.line("%s e[%d];", ctype(t.Elem), t.Len)
	}
	g.w.indent--
	g.w.line("};")
}

// seedByteSlice registers the `&[u8]` view the String helpers take and return.
// It appears in no declared type — `String::from_bytes(&v)` and `s.as_bytes()`
// are builtins — so walking the program's types cannot find it, yet the emitted
// call names `zx_slice_u8`.
func (g *gen) seedByteSlice() {
	st := &types.Type{Kind: types.Slice, Elem: types.U8T}
	name := sliceTypeName(st)
	g.hasString = true
	if g.sliceSeen[name] {
		return
	}
	g.sliceSeen[name] = true
	g.slices[name] = st
	g.sliceOrder = append(g.sliceOrder, name)
}

// collectArrayTypes walks every type reachable from the program and records the
// array types that need a C wrapper struct.
func (g *gen) collectArrayTypes() {
	var walk func(t *types.Type)
	walk = func(t *types.Type) {
		if t == nil {
			return
		}
		switch t.Kind {
		case types.Array:
			name := arrayTypeName(t)
			if g.arrSeen[name] {
				return
			}
			g.arrSeen[name] = true
			walk(t.Elem)
			g.arrays[name] = t
			g.arrayOrder = append(g.arrayOrder, name)
		case types.Slice:
			name := sliceTypeName(t)
			if g.sliceSeen[name] {
				return
			}
			g.sliceSeen[name] = true
			walk(t.Elem)
			g.slices[name] = t
			g.sliceOrder = append(g.sliceOrder, name)
		case types.Ptr, types.Ref:
			walk(t.Elem)
		case types.StructKind:
			if t.St == nil || g.arrSeen["#"+t.St.Name] {
				return
			}
			g.arrSeen["#"+t.St.Name] = true
			for _, f := range t.St.Fields {
				walk(f.Ty)
			}
		case types.EnumKind:
			if t.En == nil || g.arrSeen["#"+t.En.Name] {
				return
			}
			g.arrSeen["#"+t.En.Name] = true
			for _, v := range t.En.Variants {
				for _, f := range v.Fields {
					walk(f.Ty)
				}
			}
		case types.Tuple:
			for _, e := range t.Elems {
				walk(e)
			}
		case types.StringKind:
			g.hasString = true
		}
	}
	for _, f := range g.info.FnOrder {
		for _, p := range f.Params {
			walk(p)
		}
		walk(f.Ret)
	}
	for _, t := range g.info.Types {
		walk(t)
	}
	for _, t := range g.info.DeclTypes {
		walk(t)
	}
	// Also walk declared structs/enums directly: an otherwise-unused type still
	// has a C definition emitted, so a `String` field must pull in its typedef
	// (and any array wrappers it needs).
	for _, s := range g.info.Structs {
		for _, f := range s.Fields {
			walk(f.Ty)
		}
	}
	for _, e := range g.info.Enums {
		for _, v := range e.Variants {
			for _, f := range v.Fields {
				walk(f.Ty)
			}
		}
	}
}

// collectDropTypes records every type that owns a heap resource and therefore
// needs a generated destructor and move helper. `String` is built into the
// runtime; structs, enums, and arrays containing one are emitted here.
func (g *gen) collectDropTypes() {
	var walk func(t *types.Type)
	walk = func(t *types.Type) {
		if t == nil || !t.NeedsDrop() {
			return
		}
		if t.Kind == types.StringKind {
			return // provided by the runtime
		}
		if t.Kind == types.VecKind {
			// The handle's own destructor is generated below; its element
			// type still needs one when it owns resources.
			walk(t.Elem)
			name := typeMangle(t)
			if g.dropSeen[name] {
				return
			}
			g.dropSeen[name] = true
			g.dropTypes = append(g.dropTypes, &dropType{name: name, t: t})
			return
		}
		if t.Kind == types.MapKind {
			// As with a Vec, the table's own destructor is generated below;
			// both element types still need one when they own resources.
			walk(t.Key)
			walk(t.Val)
			name := typeMangle(t)
			if g.dropSeen[name] {
				return
			}
			g.dropSeen[name] = true
			g.dropTypes = append(g.dropTypes, &dropType{name: name, t: t})
			return
		}
		name := typeMangle(t)
		if g.dropSeen[name] {
			return
		}
		g.dropSeen[name] = true
		g.dropTypes = append(g.dropTypes, &dropType{name: name, t: t})
		switch t.Kind {
		case types.StructKind:
			for _, f := range t.St.Fields {
				walk(f.Ty)
			}
		case types.EnumKind:
			for _, v := range t.En.Variants {
				for _, f := range v.Fields {
					walk(f.Ty)
				}
			}
		case types.Array:
			walk(t.Elem)
		}
	}
	for _, f := range g.info.FnOrder {
		for _, p := range f.Params {
			walk(p)
		}
		walk(f.Ret)
	}
	for _, l := range g.info.ClosureOrd {
		if cl := g.info.Closures[l]; cl != nil {
			for _, p := range cl.Params {
				walk(p)
			}
			walk(cl.Ret)
			for _, c := range cl.Captures {
				walk(c.Ty)
			}
		}
	}
	for _, st := range g.info.StructOrd {
		walk(&types.Type{Kind: types.StructKind, St: st})
	}
	for _, en := range g.info.EnumOrd {
		walk(&types.Type{Kind: types.EnumKind, En: en})
	}
	for _, t := range g.info.Types {
		walk(t)
	}
	for _, t := range g.info.DeclTypes {
		walk(t)
	}
	// The walk above visits maps, so the order it recorded the types in is
	// random in Go. Emitting in that order made the generated C differ between
	// two runs of the same compiler on the same input; sorting by the mangled
	// name makes the output reproducible.
	sort.Slice(g.dropTypes, func(i, j int) bool { return g.dropTypes[i].name < g.dropTypes[j].name })
}

// dropFuncs emits forward declarations and definitions for the destructor and
// move helper of every resource-owning type.
func (g *gen) dropFuncs() {
	if len(g.dropTypes) == 0 {
		return
	}
	link := "static "
	if g.split {
		// Definitions land in the core unit; every other unit sees an
		// external prototype, so cross-unit drops link correctly.
		link = ""
	}
	for _, d := range g.dropTypes {
		ct := ctype(d.t)
		g.w.line("%svoid zx_drop_%s(%s *v);", link, d.name, ct)
		g.w.line("%s%s zx_move_%s(%s *v);", link, ct, d.name, ct)
		if d.t.IsCopy() {
			g.w.line("%s%s zx_retain_%s(%s *v);", link, ct, d.name, ct)
		}
	}
	g.w.line("")
	if g.split {
		g.w, g.core = g.core, g.w
	}
	for _, d := range g.dropTypes {
		g.emitDropFunc(d)
	}
	g.w.line("")
	if g.split {
		g.w, g.core = g.core, g.w
	}
}

func (g *gen) emitDropFunc(d *dropType) {
	t := d.t
	ct := ctype(t)
	g.w.line("%svoid zx_drop_%s(%s *v) {", g.linkPrefix(), d.name, ct)
	g.w.indent++
	switch t.Kind {
	case types.StructKind:
		for _, f := range t.St.Fields {
			if f.Ty.NeedsDrop() {
				g.w.line("zx_drop_%s(&v->%s);", typeMangle(f.Ty), fieldName(f.Name))
			}
		}
	case types.EnumKind:
		g.w.line("switch (v->tag) {")
		g.w.indent++
		for _, v := range t.En.Variants {
			any := false
			for _, f := range v.Fields {
				if f.Ty.NeedsDrop() {
					any = true
				}
			}
			if !any {
				continue
			}
			g.w.line("case %d: {", v.Index)
			g.w.indent++
			for _, f := range v.Fields {
				if f.Ty.NeedsDrop() {
					g.w.line("zx_drop_%s(&v->u.v%d.%s);", typeMangle(f.Ty), v.Index, fieldName(f.Name))
				}
			}
			g.w.line("break;")
			g.w.indent--
			g.w.line("}")
		}
		g.w.indent--
		g.w.line("}")
		g.w.line("v->tag = -1;")
	case types.VecKind:
		g.w.line("if (v->ptr) {")
		g.w.indent++
		if t.Elem.NeedsDrop() {
			g.w.line("for (size_t i = 0; i < v->len; i++) {")
			g.w.indent++
			g.w.line("zx_drop_%s(&v->ptr[i]);", typeMangle(t.Elem))
			g.w.indent--
			g.w.line("}")
		}
		g.w.line("free(v->ptr);")
		g.w.line("v->ptr = NULL;")
		g.w.indent--
		g.w.line("}")
		g.w.line("v->len = 0;")
		g.w.line("v->cap = 0;")
	case types.MapKind:
		g.w.line("if (v->entries) {")
		g.w.indent++
		g.w.line("for (size_t i = 0; i < v->cap; i++) {")
		g.w.indent++
		g.w.line("if (v->ctrl[i]) {")
		g.w.indent++
		if t.Key.Kind == types.StringKind {
			g.w.line("free(v->entries[i].key.ptr);")
		} else if t.Key.NeedsDrop() {
			g.w.line("zx_drop_%s(&v->entries[i].key);", typeMangle(t.Key))
		}
		if t.Val.NeedsDrop() {
			g.w.line("zx_drop_%s(&v->entries[i].value);", typeMangle(t.Val))
		}
		g.w.indent--
		g.w.line("}")
		g.w.indent--
		g.w.line("}")
		g.w.line("free(v->entries);")
		g.w.line("v->entries = NULL;")
		g.w.line("v->ctrl = NULL;")
		g.w.indent--
		g.w.line("}")
		g.w.line("v->len = 0;")
		g.w.line("v->cap = 0;")
	case types.Array:
		if t.Len > 0 {
			g.w.line("for (int64_t i = 0; i < %d; i++) {", t.Len)
			g.w.indent++
			g.w.line("zx_drop_%s(&v->e[i]);", typeMangle(t.Elem))
			g.w.indent--
			g.w.line("}")
		}
	case types.Fn:
		// A `fn` value is Copy: it shares a reference-counted record rather
		// than owning a private buffer. Dropping it releases one reference;
		// a static record (rc < 0) ignores the release.
		g.w.line("zx_clo_release(*v);")
		g.w.line("*v = 0;")
	}
	g.w.indent--
	g.w.line("}")
	g.w.line("%s%s zx_move_%s(%s *v) { %s t = *v; memset(v, 0, sizeof *v); return t; }", g.linkPrefix(), ct, d.name, ct, ct)
	if t.IsCopy() {
		// Copy handles (`fn` values and arrays of them) do not transfer a
		// private buffer: a copy takes its own references and leaves the
		// source intact. Destructors release one reference per slot.
		g.w.write("%s%s zx_retain_%s(%s *v) { %s t = *v; ", g.linkPrefix(), ct, d.name, ct, ct)
		switch t.Kind {
		case types.Fn:
			g.w.write("zx_clo_retain(t); ")
		case types.Array:
			if t.Elem.NeedsDrop() {
				g.w.write("for (int64_t i = 0; i < %d; i++) zx_retain_%s(&t.e[i]); ", t.Len, typeMangle(t.Elem))
			}
		case types.StructKind:
			for _, f := range t.St.Fields {
				if f.Ty.NeedsDrop() {
					g.w.write("zx_retain_%s(&t.%s); ", typeMangle(f.Ty), fieldName(f.Name))
				}
			}
		}
		g.w.line("return t; }")
	}
}

// linkPrefix is the storage-class prefix for drop/move helpers (static, or
// external when emitting several translation units).
func (g *gen) linkPrefix() string {
	if g.split {
		return ""
	}
	return "static "
}

func (g *gen) emitStructDef(s *types.Struct) {
	g.w.line("struct %s {", typeName(s.Name))
	g.w.indent++
	if len(s.Fields) == 0 {
		g.w.line("char zx_empty;")
	}
	for _, f := range s.Fields {
		g.w.line("%s %s;", ctype(f.Ty), fieldName(f.Name))
	}
	g.w.indent--
	g.w.line("};")
}

// emitEnumDef emits a tagged union: an int32 tag plus a union of per-variant
// payload structs. Enums with no payload are just a tag.
func (g *gen) emitEnumDef(e *types.Enum) {
	g.w.line("struct %s {", typeName(e.Name))
	g.w.indent++
	g.w.line("int32_t tag;")
	if e.HasPayload() {
		g.w.line("union {")
		g.w.indent++
		for _, v := range e.Variants {
			if len(v.Fields) == 0 {
				continue
			}
			g.w.line("struct {")
			g.w.indent++
			for _, f := range v.Fields {
				ct := ctype(f.Ty)
				if ct == "void" {
					// A unit payload (`Ok(())`) still needs a member so the union
					// arm is well-formed; it occupies no meaningful space.
					ct = "char"
				}
				g.w.line("%s %s;", ct, fieldName(f.Name))
			}
			g.w.indent--
			g.w.line("} v%d;", v.Index)
		}
		g.w.indent--
		g.w.line("} u;")
	}
	g.w.indent--
	g.w.line("};")
}

// typeOrder returns struct and enum names sorted so by-value dependencies come
// before their dependents.
func (g *gen) typeOrder() []string {
	state := map[string]int{} // 0 unvisited, 1 visiting, 2 done
	var out []string
	var visit func(name string)
	visit = func(name string) {
		if state[name] != 0 {
			return
		}
		state[name] = 1
		for _, dep := range g.typeDeps(name) {
			visit(dep)
		}
		state[name] = 2
		out = append(out, name)
	}
	for _, s := range g.info.StructOrd {
		visit(s.Name)
	}
	for _, e := range g.info.EnumOrd {
		visit(e.Name)
	}
	for _, name := range g.arrayOrder {
		visit(name)
	}
	return out
}

// typeDeps lists struct/enum/array names that must be complete for `name`.
func (g *gen) typeDeps(name string) []string {
	var out []string
	if s, ok := g.info.Structs[name]; ok {
		for _, f := range s.Fields {
			out = append(out, valueTypeDeps(f.Ty)...)
		}
	}
	if e, ok := g.info.Enums[name]; ok {
		for _, v := range e.Variants {
			for _, f := range v.Fields {
				out = append(out, valueTypeDeps(f.Ty)...)
			}
		}
	}
	if a, ok := g.arrays[name]; ok {
		out = append(out, valueTypeDeps(a.Elem)...)
	}
	// Keep only names we actually define.
	kept := out[:0]
	for _, n := range out {
		if g.defined(n) {
			kept = append(kept, n)
		}
	}
	return kept
}

// defined reports whether a generated type name exists in this translation unit.
func (g *gen) defined(name string) bool {
	if _, ok := g.info.Structs[name]; ok {
		return true
	}
	if _, ok := g.info.Enums[name]; ok {
		return true
	}
	_, ok := g.arrays[name]
	return ok
}

// valueTypeDeps lists nominal type names that a by-value type t requires to be
// complete: the nominal type itself, or any reachable through aggregates.
func valueTypeDeps(t *types.Type) []string {
	if t == nil {
		return nil
	}
	switch t.Kind {
	case types.StructKind:
		if t.St != nil {
			return []string{t.St.Name}
		}
	case types.EnumKind:
		if t.En != nil {
			return []string{t.En.Name}
		}
	case types.Array:
		return []string{arrayTypeName(t)}
	case types.Tuple:
		var out []string
		for _, e := range t.Elems {
			out = append(out, valueTypeDeps(e)...)
		}
		return out
	}
	return nil
}

// arrayTypeName is the deterministic C name of an array wrapper struct.
func arrayTypeName(t *types.Type) string {
	return "zx_arr" + strconv.FormatInt(t.Len, 10) + "_" + typeMangle(t.Elem)
}

// sliceTypeName is the deterministic C name of a slice struct.
func sliceTypeName(t *types.Type) string {
	return "zx_slice_" + typeMangle(t.Elem)
}

// borrowIterElem reports the element type when a `for` loop iterates a shared
// borrow (`&Vec<T>` or `&[T; N]`). The binding is then `&T`, and the element
// is read in place instead of copied. A slice is already a shared borrow, so
// `for x in slice` keeps yielding elements by value.
// isSliceLike reports whether t is a slice or a reference to one. Both are
// represented by the same two-word value, so borrowing a slice is a no-op.
func isSliceLike(t *types.Type) bool {
	return t != nil && (t.Kind == types.Slice ||
		(t.Kind == types.Ref && t.Elem != nil && t.Elem.Kind == types.Slice))
}

// sliceElem returns the element type of a slice-like type.
// typeMangle renders a type as an identifier fragment for generated names.
func typeMangle(t *types.Type) string {
	if t == nil {
		return "void"
	}
	switch t.Kind {
	case types.StructKind:
		if t.St != nil {
			return safeIdent(t.St.Name)
		}
	case types.EnumKind:
		if t.En != nil {
			return safeIdent(t.En.Name)
		}
	case types.Array:
		return arrayTypeName(t)
	case types.VecKind:
		return vecTypeName(t)
	case types.MapKind:
		return mapTypeName(t)
	case types.Ptr:
		return "p_" + typeMangle(t.Elem)
	case types.Ref:
		return "r_" + typeMangle(t.Elem)
	case types.Slice:
		return "s_" + typeMangle(t.Elem)
	case types.Tuple:
		parts := make([]string, len(t.Elems))
		for i, e := range t.Elems {
			parts[i] = typeMangle(e)
		}
		return "t_" + strings.Join(parts, "_")
	}
	return strings.Map(func(r rune) rune {
		if r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return r
		}
		return '_'
	}, t.String())
}

func (g *gen) prototypes() {
	for _, fn := range g.info.FnOrder {
		if fn.Decl.Body != nil && !fn.Extern && fn.Name != "main" {
			if !g.used[fn] {
				continue // unreachable: never emitted, never declared
			}
			g.w.line("%s%s;", g.staticPrefix(fn), fnSignature(fn))
		} else if fn.Extern {
			g.w.line("%s;", fnSignature(fn))
		}
	}
	g.w.line("")
}

// fnSignature renders a C function declarator without a body, e.g.
// `int32_t zx_add(int32_t a, int32_t b)`.
func fnSignature(fn *sema.Fn) string {
	params := make([]string, 0, len(fn.Decl.Params))
	for i, p := range fn.Decl.Params {
		pt := types.UnitT
		if i < len(fn.Params) {
			pt = fn.Params[i]
		}
		params = append(params, ctype(pt)+" "+localName(p.Name))
	}
	if fn.Variadic {
		// A variadic extern declares `...` in the C prototype; the C compiler
		// then applies the default argument promotions (f32 -> double,
		// narrow ints -> int) to the extra call arguments for free.
		params = append(params, "...")
	} else if len(params) == 0 {
		params = []string{"void"}
	}
	return fmt.Sprintf("%s %s(%s)", ctype(fn.Ret), funcName(fn), strings.Join(params, ", "))
}

func (g *gen) funcDef(fn *sema.Fn) {
	// A function whose body is written in C is emitted verbatim: the C compiler
	// sees the Zexi ABI types of the parameters in the same translation unit as
	// every caller, so it checks the body against them and inlines it freely.
	if cb := g.info.CBody[fn.Decl]; cb != nil && fn.Name != "main" {
		g.cBodyDef(fn, cb)
		return
	}
	ret := fn.Ret
	savedRet := g.ret
	g.ret = ret
	savedTmp, savedPrefix := g.tmp, g.tmpPrefix
	g.tmp, g.tmpPrefix = 0, fnTmpPrefix(fn)
	defer func() { g.ret = savedRet; g.tmp, g.tmpPrefix = savedTmp, savedPrefix }()
	retC := ctype(ret)
	if fn.Name == "main" {
		ret = types.I32T // C's main returns int
		retC = "int"
	}

	// Name counters are per function, and parameter names are bound before the
	// signature is written so the two always agree.
	g.counts = map[string]int{}
	g.pushScope()
	g.openDropFrame() // function frame: parameters
	params := make([]string, 0, len(fn.Decl.Params))
	for i, p := range fn.Decl.Params {
		pt := types.UnitT
		if i < len(fn.Params) {
			pt = fn.Params[i]
		}
		cn := g.bind(p.Name)
		params = append(params, ctype(pt)+" "+cn)
		g.registerDrop(cn, pt)
	}
	if len(params) == 0 {
		params = []string{"void"}
	}
	if fn.Name == "main" {
		// C's main receives the command line; capture it for the
		// arg_count()/arg_at() builtins.
		params = []string{"int zx_argc_in", "char **zx_argv_in"}
	}

	g.w.line("%s%s %s(%s) {", g.staticPrefix(fn), retC, funcName(fn), strings.Join(params, ", "))
	g.w.indent++
	g.openDropFrame() // body frame
	if fn.Name == "main" {
		g.w.line("zx_argc = zx_argc_in; zx_argv = zx_argv_in;")
		// Piped or redirected output is written in 64 KiB blocks instead of
		// the 4 KiB default, so large outputs make fewer write calls. A
		// terminal keeps its line buffering, so prompts still appear.
		g.w.line("if (!isatty(1)) setvbuf(stdout, NULL, _IOFBF, 65536);")
	}
	g.blockStmts(fn.Decl.Body, ret)
	g.closeDropFrame()
	g.closeDropFrame()
	// Every path through the body has now run its destructors. A valued
	// function needs an implicit return here: emitting it after the closing
	// frames keeps the drops on the fall-through path, and re-emitting it on a
	// path that already returned is unreachable C, which is harmless and far
	// safer than guessing whether some branch returned.
	if ret != nil && ret.Kind != types.Unit {
		g.w.line("return %s;", zeroValue(ret))
	}
	g.w.indent--
	g.popScope()
	g.w.line("}")
	g.w.line("")
}

// cBodyDef emits a function whose body is the user's C. Parameters keep their
// Zexi names — the C body refers to them directly — and the body is written out
// exactly as it appears in the source, so preprocessor directives still start at
// column 0.
func (g *gen) cBodyDef(fn *sema.Fn, cb *ast.CBodyExpr) {
	retC := ctype(fn.Ret)
	params := make([]string, 0, len(fn.Decl.Params))
	for i, p := range fn.Decl.Params {
		pt := types.UnitT
		if i < len(fn.Params) {
			pt = fn.Params[i]
		}
		params = append(params, ctype(pt)+" "+p.Name)
	}
	if len(params) == 0 {
		params = []string{"void"}
	}
	g.w.line("%s%s %s(%s) { /* c body */", g.staticPrefix(fn), retC, funcName(fn), strings.Join(params, ", "))
	g.w.raw(cb.Body)
	if !strings.HasSuffix(cb.Body, "\n") {
		g.w.raw("\n")
	}
	if fn.Ret != nil && fn.Ret.Kind != types.Unit {
		// A C function that falls off its end has undefined behaviour; the
		// zero return is unreachable when the body returns as written.
		g.w.line("    return %s;", zeroValue(fn.Ret))
	}
	g.w.line("}")
	g.w.line("")
}

func (g *gen) staticPrefix(fn *sema.Fn) string {
	if fn.Extern || fn.Name == "main" {
		return ""
	}
	if fn.NoMangle {
		// Exported for the C bridge: external linkage under the Zexi name.
		return ""
	}
	if g.split {
		// Multi-unit output: bodies live in different translation units, so
		// user functions need external linkage. A bare `inline` definition
		// would emit no external symbol and cross-unit calls would not link,
		// so the hint is dropped rather than paired with `extern inline`.
		return ""
	}
	switch {
	case fn.InlineNever:
		return "static __attribute__((noinline)) "
	case fn.Inline:
		return "static inline "
	}
	return "static "
}

// blockStmts emits a block's statements; if the function returns a value the
// trailing expression becomes a `return`.
func (g *gen) blockStmts(b *ast.Block, ret *types.Type) {
	for _, s := range b.Stmts {
		g.stmt(s)
	}
	if b.Tail != nil {
		tt := g.info.TypeOf(b.Tail)
		wantValue := ret != nil && ret.Kind != types.Unit &&
			tt != nil && tt.Kind != types.Unit && tt.Kind != types.Never
		if wantValue {
			g.emitReturn(b.Tail)
		} else {
			g.stmtExpr(b.Tail)
		}
		return
	}
	// A body that fell off its end (and thus never reached an explicit
	// return) needs an implicit one — but only after the enclosing
	// destructors have run, so the implicit exit says nothing here: the
	// caller emits it once the closing frames are done.
}

func (g *gen) stmt(s ast.Stmt) {
	switch st := s.(type) {
	case *ast.LetStmt:
		g.letStmt(st)
	case *ast.DeferStmt:
		// Register the expression on the innermost scope frame; it is
		// emitted when that frame exits (see emitFrameExit).
		if len(g.dropFrames) > 0 {
			f := g.dropFrames[len(g.dropFrames)-1]
			f.defers = append(f.defers, st.X)
		} else {
			g.discard(st.X)
		}
	case *ast.ExprStmt:
		g.stmtExpr(st.X)
	default:
		g.w.line("/* unsupported statement */")
	}
}

func (g *gen) letStmt(st *ast.LetStmt) {
	ty := g.info.DeclTypes[st]
	if ty == nil {
		ty = g.info.TypeOf(st.Val)
	}
	if ty != nil && ty.Kind == types.Never {
		// `let x = if c { return .. } else { .. };` never binds a value.
		if st.Val != nil {
			g.discard(st.Val)
		}
		return
	}
	name := ""
	switch p := st.Pat.(type) {
	case *ast.BindPat:
		name = g.bind(p.Name)
	case *ast.WildcardPat:
		name = "_"
	}
	if name == "" || name == "_" {
		if st.Val != nil {
			g.discard(st.Val)
		}
		return
	}
	ct := ctype(ty)
	if st.Val != nil {
		// A `let` binding keeps any borrow it produces in this scope, so a
		// temporary behind `as_str`/`as_bytes` is materialized and dropped at
		// scope exit rather than leaked (see borrowOutlives).
		g.w.line("%s %s = %s;", ct, name, g.coerce(st.Val, ty))
	} else {
		// Zero-initialize so the end-of-scope destructor is safe.
		g.w.line("%s %s = %s;", ct, name, zeroValue(ty))
	}
	g.registerDrop(name, ty)
}

func (g *gen) stmtExpr(e ast.Expr) {
	switch x := e.(type) {
	case *ast.IfExpr:
		g.ifStmt(x)
	case *ast.LoopExpr:
		g.loopStmt(x)
	case *ast.JumpExpr:
		g.jumpStmt(x)
	case *ast.MatchExpr:
		g.matchStmt(x)
	case *ast.Block:
		g.w.line("{")
		g.w.indent++
		g.openDropFrame()
		g.blockStmts(x, nil)
		g.closeDropFrame()
		g.w.indent--
		g.w.line("}")
	default:
		g.discard(e)
	}
}

// discard evaluates e for its side effects. If the result is a temporary that
// owns a heap resource (e.g. an ignored `String` return value), it is freed.
func (g *gen) discard(e ast.Expr) {
	if t := g.info.TypeOf(e); t != nil && t.NeedsDrop() && !isLvalue(e) {
		tm := g.tmpName()
		g.w.line("%s %s = %s;", ctype(t), tm, g.value(e))
		g.w.line("zx_drop_%s(&%s);", typeMangle(t), tm)
		return
	}
	if v := g.value(e); v != "" {
		g.w.line("%s;", v)
	}
}

func (g *gen) ifStmt(x *ast.IfExpr) {
	g.w.write("if (%s) {\n", g.value(x.Cond))
	g.w.indent++
	g.openDropFrame()
	g.blockStmts(x.Then, nil)
	g.closeDropFrame()
	g.w.indent--
	cur := x
	for cur.Else != nil {
		if elif, ok := cur.Else.(*ast.IfExpr); ok {
			g.w.write("} else if (%s) {\n", g.condValue(elif.Cond))
			g.w.indent++
			g.openDropFrame()
			g.blockStmts(elif.Then, nil)
			g.closeDropFrame()
			g.w.indent--
			cur = elif
			continue
		}
		g.w.write("} else {\n")
		g.w.indent++
		if blk, ok := cur.Else.(*ast.Block); ok {
			g.openDropFrame()
			g.blockStmts(blk, nil)
			g.closeDropFrame()
		} else {
			g.stmtExpr(cur.Else)
		}
		g.w.indent--
		g.w.write("}\n")
		return
	}
	g.w.write("}\n")
}

func (g *gen) loopStmt(x *ast.LoopExpr) string {
	switch x.Kind {
	case token.KindLoop:
		res := g.loopResult(x)
		g.openLoop(res)
		g.w.line("for (;;) {")
		g.w.indent++
		g.blockStmts(x.Body, nil)
		l := g.closeLoop()
		g.endLoopBody(l)
		g.w.indent--
		g.w.line("}")
		g.endLoopBreak(l)
		return res
	case token.KindWhile, token.KindUntil:
		cond := g.condValue(x.Cond)
		if x.Kind == token.KindUntil {
			cond = "!(" + cond + ")"
		}
		res := g.loopResult(x)
		g.openLoop(res)
		g.w.line("while (%s) {", cond)
		g.w.indent++
		// A `while i < s.len()` condition proves `s[i]` in range at the top
		// of the body; `until` negates it, so it proves nothing.
		pushed := false
		if x.Kind == token.KindWhile {
			pushed = g.pushWhileBoundsFact(x.Cond)
		}
		g.blockStmts(x.Body, nil)
		if pushed {
			g.popBoundsFact()
		}
		l := g.closeLoop()
		g.endLoopBody(l)
		g.w.indent--
		g.w.line("}")
		g.endLoopBreak(l)
		return res
	case token.KindFor:
		return g.forStmt(x)
	}
	return ""
}

// loopValue emits a loop in value position: `loop { ... break v; }` evaluates to
// the `break` value, in the same way a block evaluates to its tail.
func (g *gen) loopValue(x *ast.LoopExpr) string {
	sub := &writer{indent: g.w.indent + 1}
	save := g.w
	g.w = sub
	g.subExpr++
	res := g.loopStmt(x)
	g.subExpr--
	g.w = save
	if res == "" {
		return "({ " + sub.b.String() + " 0; })"
	}
	sub.line("%s;", res)
	return "({ " + sub.b.String() + " })"
}

func (g *gen) forStmt(x *ast.LoopExpr) string {
	rng, ok := x.Iter.(*ast.BinExpr)
	if !ok || (rng.Op != token.KindDotDot && rng.Op != token.KindDotDotEq) {
		return g.forArray(x)
	}
	lt := g.info.TypeOf(rng.L)
	op := "<"
	if rng.Op == token.KindDotDotEq {
		op = "<="
	}
	// Evaluate both bounds once, before the loop, so a bound that is a call is
	// not re-run on every iteration.
	lo := g.tmpName()
	hi := g.tmpName()
	g.w.line("%s %s = %s;", ctype(lt), lo, g.value(rng.L))
	g.w.line("%s %s = %s;", ctype(lt), hi, g.value(rng.R))
	g.pushScope()
	// Bind the loop variable exactly once. Binding a placeholder first would
	// both burn a unique suffix and shadow an outer loop variable of the same
	// name in this scope, so references to the outer variable inside a nested
	// loop would resolve to a C name that is never declared.
	name := g.bindLoopVar(x.Pat)
	g.w.line("for (%s %s = %s; %s %s %s; %s++) {", ctype(lt), name, lo, name, op, hi, name)
	g.w.indent++
	g.pushBoundsFact(rng, name)
	res := g.loopResult(x)
	g.openLoop(res)
	g.blockStmts(x.Body, nil)
	l := g.closeLoop()
	g.endLoopBody(l)
	g.popBoundsFact()
	g.w.indent--
	g.w.line("}")
	g.endLoopBreak(l)
	g.popScope()
	return res
}

// forArray lowers `for x in arr`: the array is evaluated once into a temporary,
// then each element (a `Copy` value, enforced by sema) is bound in turn. A
// shared borrow (`for x in &arr`) instead binds `&T` to the live element.
func (g *gen) forArray(x *ast.LoopExpr) string {
	it := g.info.TypeOf(x.Iter)
	if elem := types.BorrowIterElem(it); elem != nil && it.Elem.Kind == types.Array {
		return g.forBorrowedArray(x, it, elem)
	}
	if base := types.Deref(it); base != nil && base.Kind == types.VecKind {
		return g.vecForLoop(x)
	}
	if isSliceLike(it) {
		return g.forSlice(x, it)
	}
	if it == nil || it.Kind != types.Array {
		return "" // sema already diagnosed a non-array iterable
	}
	arr := g.tmpName()
	g.w.line("%s %s = %s;", ctype(it), arr, g.value(x.Iter))
	g.pushScope()
	// See forStmt: bind the element name exactly once.
	name := g.bindLoopVar(x.Pat)
	// The iteration counter is a compiler temporary (`zx__tN`), so a user
	// local named `i` in the body cannot shadow it.
	ctr := g.tmpName()
	g.w.line("for (size_t %s = 0; %s < %d; %s++) {", ctr, ctr, it.Len, ctr)
	g.w.indent++
	g.w.line("%s %s = %s.e[%s];", ctype(it.Elem), name, arr, ctr)
	res := g.loopResult(x)
	g.openLoop(res)
	g.blockStmts(x.Body, nil)
	l := g.closeLoop()
	g.endLoopBody(l)
	g.w.indent--
	g.w.line("}")
	g.endLoopBreak(l)
	g.popScope()
	return res
}

// forSlice lowers `for x in slice`: the slice value is bound once and indexed
// by a compiler temporary, so each iteration yields an element by value.
func (g *gen) forSlice(x *ast.LoopExpr, it *types.Type) string {
	s := g.tmpName()
	g.w.line("%s %s = %s;", ctype(it), s, g.value(x.Iter))
	g.pushScope()
	name := g.bindLoopVar(x.Pat)
	ctr := g.tmpName()
	g.w.line("for (size_t %s = 0; %s < %s.len; %s++) {", ctr, ctr, s, ctr)
	g.w.indent++
	g.w.line("%s %s = %s.ptr[%s];", ctype(types.SliceElem(it)), name, s, ctr)
	res := g.loopResult(x)
	g.openLoop(res)
	g.blockStmts(x.Body, nil)
	l := g.closeLoop()
	g.endLoopBody(l)
	g.w.indent--
	g.w.line("}")
	g.endLoopBreak(l)
	g.popScope()
	return res
}

// forBorrowedArray lowers `for x in &arr`: the borrow is bound once and each
// iteration binds a pointer to the live element, so no element is copied.
func (g *gen) forBorrowedArray(x *ast.LoopExpr, it, elem *types.Type) string {
	arr := g.tmpName()
	g.w.line("%s %s = %s;", ctype(it), arr, g.value(x.Iter))
	g.pushScope()
	name := g.bindLoopVar(x.Pat)
	ctr := g.tmpName()
	g.w.line("for (size_t %s = 0; %s < %d; %s++) {", ctr, ctr, it.Elem.Len, ctr)
	g.w.indent++
	g.w.line("%s %s = &(%s)->e[%s];", ctype(types.RefTo(elem, false)), name, arr, ctr)
	res := g.loopResult(x)
	g.openLoop(res)
	g.blockStmts(x.Body, nil)
	l := g.closeLoop()
	g.endLoopBody(l)
	g.w.indent--
	g.w.line("}")
	g.endLoopBreak(l)
	g.popScope()
	return res
}

func (g *gen) jumpStmt(x *ast.JumpExpr) {
	switch x.Kind {
	case token.KindReturn:
		g.emitReturn(x.Val)
	case token.KindBreak:
		res := ""
		if len(g.loopLabels) > 0 {
			res = g.loopLabels[len(g.loopLabels)-1].result
		}
		if x.Val != nil && res != "" {
			// Move the value out before the body's destructors run, so a break
			// value that is itself a body local is not freed first. A temporary
			// the value borrows from is hoisted into the body and freed by the
			// destructors that follow.
			g.w.line("%s = %s;", res, g.scopedValue(x.Val, g.info.TypeOf(x.Val)))
		} else if x.Val != nil {
			g.w.line("%s;", g.value(x.Val))
		}
		if len(g.loopFrames) > 0 {
			g.emitDropsFrom(g.loopFrames[len(g.loopFrames)-1])
		}
		g.w.line("%s", g.loopJump("break", "brk"))
	case token.KindContinue:
		if len(g.loopFrames) > 0 {
			g.emitDropsFrom(g.loopFrames[len(g.loopFrames)-1])
		}
		g.w.line("%s", g.loopJump("continue", "cont"))
	}
}

// loopJump renders a `break`/`continue`. When a compiler-generated construct
// (a `match` lowered to a switch or do-while) sits between the jump and its
// loop, a bare `break`/`continue` would target the wrong construct, so jump to
// the loop's label instead.
func (g *gen) loopJump(kw, which string) string {
	if g.trapDepth == 0 || len(g.loopLabels) == 0 {
		return kw + ";"
	}
	l := &g.loopLabels[len(g.loopLabels)-1]
	if which == "brk" {
		l.brkUsed = true
		return "goto " + l.brk + ";"
	}
	l.contUsed = true
	return "goto " + l.cont + ";"
}

// --- function values and closures ------------------------------------------

// closureRecords emits, for every function used as a value, an adapter with the
// closure calling convention plus the static record a value points at. The
// adapter only drops the environment argument, so a named function can be
// stored in the same `fn(..)` slot as a closure.
func (g *gen) closureRecords() {
	fns := make([]*sema.Fn, 0, len(g.info.FnValues))
	seen := map[*sema.Fn]bool{}
	add := func(fn *sema.Fn) {
		if fn == nil || seen[fn] || fn.Name == "main" || fn.Decl == nil {
			return
		}
		seen[fn] = true
		fns = append(fns, fn)
	}
	// Every reachable function gets a record, because a bare function name is
	// a value wherever the type checker expects a `fn(..)`; unreferenced
	// records are dropped by the linker's section GC.
	for _, fn := range g.info.FnOrder {
		if g.used[fn] {
			add(fn)
		}
	}
	for _, fn := range g.info.FnValues {
		add(fn)
	}
	sort.Slice(fns, func(i, j int) bool { return funcName(fns[i]) < funcName(fns[j]) })
	for _, fn := range fns {
		base := "zx_ad_" + funcName(fn)
		ret := ctype(fn.Ret)
		params := []string{"void *zx_envp"}
		args := make([]string, len(fn.Params))
		for i, p := range fn.Params {
			params = append(params, ctype(p)+" zx_p"+strconv.Itoa(i))
			args[i] = "zx_p" + strconv.Itoa(i)
		}
		sig := strings.Join(params, ", ")
		call := funcName(fn) + "(" + strings.Join(args, ", ") + ")"
		g.w.line("// Adapter and record that let `%s` be stored in a `fn(..)` value.", fn.Name)
		g.w.line("static %s %s(%s) {", ret, base, sig)
		g.w.line("    (void)zx_envp;")
		if fn.Ret == nil || fn.Ret.Kind == types.Unit {
			g.w.line("    %s;", call)
			g.w.line("    return;")
		} else {
			g.w.line("    return %s;", call)
		}
		g.w.line("}")
		g.w.line("static zx_Closure zx_rec_%s = { -1, (void *)%s, NULL };", funcName(fn), base)
		g.w.line("")
	}
}

// closureDefs emits every lambda as a lifted C function plus the constructor
// that allocates its environment.
func (g *gen) closureDefs() {
	for i, l := range g.info.ClosureOrd {
		cl := g.info.Closures[l]
		if cl == nil {
			continue
		}
		env := "zx_env_" + strconv.Itoa(i)
		impl := "zx_lam_" + strconv.Itoa(i)
		mk := "zx_mk_" + strconv.Itoa(i)

		g.w.line("// Closure #%d: takes %d parameter(s), captures %d value(s).", i, len(cl.Params), len(cl.Captures))
		// The environment starts with the full zx_Closure header, so the
		// captures must be laid out after `drop`, not after `fn`.
		g.w.line("typedef struct { long rc; void *fn; void (*drop)(void *); %s } %s;", g.envFields(cl), env)
		params := []string{"void *zx_envp"}
		for j, p := range cl.Params {
			params = append(params, ctype(p)+" zx_p"+strconv.Itoa(j))
		}
		g.w.line("static %s %s(%s);", ctype(cl.Ret), impl, strings.Join(params, ", "))
		if len(cl.Captures) > 0 {
			caps := make([]string, len(cl.Captures))
			for j, c := range cl.Captures {
				caps[j] = ctype(c.Ty) + " zx_c" + strconv.Itoa(j)
			}
			g.w.line("static void *%s(%s);", mk, strings.Join(caps, ", "))
			// The environment owns its captures: the last release runs their
			// drop glue before the record is freed.
			g.w.line("static void zx_clo_drop_%d(void *zx_envp);", i)
		} else {
			g.w.line("static zx_Closure %s = { -1, (void *)%s, NULL };", env+"_rec", impl)
		}
		g.w.line("")
	}

	for i, l := range g.info.ClosureOrd {
		cl := g.info.Closures[l]
		if cl == nil {
			continue
		}
		env := "zx_env_" + strconv.Itoa(i)
		impl := "zx_lam_" + strconv.Itoa(i)
		mk := "zx_mk_" + strconv.Itoa(i)
		g.w.line("static %s %s(void *zx_envp%s) {", ctype(cl.Ret), impl, g.lambdaParamDecls(cl))
		g.w.indent++
		g.w.line("%s *zx_env = (%s *)zx_envp;", env, env)
		g.w.line("(void)zx_env;")
		g.lambdaBody(l, cl)
		g.w.indent--
		g.w.line("}")
		g.w.line("")

		if len(cl.Captures) == 0 {
			continue
		}
		caps := make([]string, len(cl.Captures))
		for j, c := range cl.Captures {
			caps[j] = ctype(c.Ty) + " zx_c" + strconv.Itoa(j)
		}
		// Drop the captures in reverse creation order, like any other
		// aggregate's destructor. Each captured field has an owner: owning
		// values were moved in, `fn` values were retained.
		g.w.line("static void zx_clo_drop_%d(void *zx_envp) {", i)
		g.w.indent++
		g.w.line("%s *zx_env = (%s *)zx_envp;", env, env)
		g.w.line("(void)zx_env;")
		for j := len(cl.Captures) - 1; j >= 0; j-- {
			c := cl.Captures[j]
			if c.Ty != nil && c.Ty.NeedsDrop() {
				g.w.line("zx_drop_%s(&zx_env->%s);", typeMangle(c.Ty), fieldName(c.Name))
			}
		}
		g.w.indent--
		g.w.line("}")
		g.w.line("")
		g.w.line("static void *%s(%s) {", mk, strings.Join(caps, ", "))
		g.w.indent++
		g.w.line("%s *e = (%s *)zx_clo_alloc((void *)%s, zx_clo_drop_%d, sizeof(%s));", env, env, impl, i, env)
		for j, c := range cl.Captures {
			g.w.line("e->%s = zx_c%d;", fieldName(c.Name), j)
		}
		g.w.line("return (void *)e;")
		g.w.indent--
		g.w.line("}")
		g.w.line("")
	}
}

// envFields is the captured-value part of a closure's environment struct.
func (g *gen) envFields(cl *sema.Closure) string {
	if len(cl.Captures) == 0 {
		return ""
	}
	parts := make([]string, len(cl.Captures))
	for i, c := range cl.Captures {
		parts[i] = ctype(c.Ty) + " " + fieldName(c.Name) + ";"
	}
	return strings.Join(parts, " ")
}

// lambdaParamDecls renders the trailing parameters of a lifted closure.
func (g *gen) lambdaParamDecls(cl *sema.Closure) string {
	if len(cl.Params) == 0 {
		return ""
	}
	parts := make([]string, len(cl.Params))
	for i, p := range cl.Params {
		parts[i] = ", " + ctype(p) + " zx_p" + strconv.Itoa(i)
	}
	return strings.Join(parts, "")
}

// lambdaBody emits a closure's body with its parameters bound as locals and
// each captured name bound to the environment slot it lives in.
func (g *gen) lambdaBody(l *ast.LambdaExpr, cl *sema.Closure) {
	savedRet := g.ret
	g.ret = cl.Ret
	defer func() { g.ret = savedRet }()
	g.counts = map[string]int{}
	g.pushScope()
	g.openDropFrame()
	for i, p := range l.Params {
		cn := "zx_p" + strconv.Itoa(i)
		g.scopes[len(g.scopes)-1][p.Name] = cn
		if i < len(cl.Params) {
			g.registerDrop(cn, cl.Params[i])
		}
	}
	g.pushScope()
	for _, c := range cl.Captures {
		g.counts[c.Name]++
		g.scopes[len(g.scopes)-1][c.Name] = "zx_env->" + fieldName(c.Name)
	}
	// A closure body is its own function: `break`/`continue` cannot reach the
	// loops around the closure literal.
	savedLoops, savedLabels := g.loopFrames, g.loopLabels
	savedTrap := g.trapDepth
	g.loopFrames, g.loopLabels, g.trapDepth = nil, nil, 0

	g.openDropFrame()
	if blk, ok := l.Body.(*ast.Block); ok {
		g.blockStmts(blk, cl.Ret)
	} else if cl.Ret != nil && cl.Ret.Kind != types.Unit {
		// The body's captured places live in the environment. Moving out of
		// one must clear its slot, or the environment's drop frees a buffer
		// the caller already owns (and a `fn` result must take a reference).
		if mayBorrow(cl.Ret, map[any]bool{}) {
			// Dropping a parameter or temporary first could leave the result
			// dangling, so they are not dropped here (they leak).
			g.w.line("return %s;", g.consume(l.Body))
		} else {
			// Drop the parameters and temporaries before returning.
			g.emitReturn(l.Body)
		}
	} else {
		g.w.line("%s;", g.value(l.Body))
	}
	g.closeDropFrame()
	g.closeDropFrame()
	// The frame drops have run on the fall-through path. Like funcDef, emit
	// the implicit return here so a block body without a final expression is
	// well-defined C (the drop calls above are idempotent).
	if cl.Ret != nil && cl.Ret.Kind != types.Unit {
		g.w.line("return %s;", zeroValue(cl.Ret))
	}

	g.loopFrames, g.loopLabels, g.trapDepth = savedLoops, savedLabels, savedTrap
	g.popScope()
	g.popScope()
}

// lambdaValue is the expression that builds a closure value: a shared static
// record when nothing is captured, otherwise a fresh environment.
func (g *gen) lambdaValue(x *ast.LambdaExpr) string {
	i, ok := g.lambdas[x]
	if !ok {
		return "0 /* unknown closure */"
	}
	cl := g.info.Closures[x]
	if cl == nil || len(cl.Captures) == 0 {
		return "(void *)&zx_env_" + strconv.Itoa(i) + "_rec"
	}
	args := make([]string, len(cl.Captures))
	for j, c := range cl.Captures {
		v := g.identValue(c.Name, x.Sp)
		if c.Ty != nil && c.Ty.NeedsDrop() {
			if c.Ty.Kind == types.Fn {
				// `fn` is Copy: the environment shares the record, so take
				// another reference. Both owners release it on drop.
				args[j] = "zx_clo_retain(" + v + ")"
			} else {
				// Owning captures were moved into the environment: clear the
				// source so its scope-exit drop cannot free the same resource.
				args[j] = "zx_move_" + typeMangle(c.Ty) + "(&" + v + ")"
			}
		} else {
			args[j] = v
		}
	}
	return "zx_mk_" + strconv.Itoa(i) + "(" + strings.Join(args, ", ") + ")"
}

// --- expressions ----------------------------------------------------------

const (
	maxInt64 = int64(1<<63 - 1)
	minInt64 = -maxInt64 - 1
)

// constInt folds an integer constant expression far enough to compare a loop
// bound with an array length. Anything it cannot prove returns false, which
// only means the bounds check stays.
func (g *gen) constInt(e ast.Expr) (int64, bool) {
	switch x := e.(type) {
	case *ast.LiteralExpr:
		if x.Kind != token.KindInteger {
			return 0, false
		}
		return parseIntLiteral(x.Text)
	case *ast.IdentExpr:
		return g.constIntName(x.Name)
	case *ast.PathExpr:
		if len(x.Segments) == 1 {
			return g.constIntName(x.Segments[0])
		}
	case *ast.UnExpr:
		if x.Op == token.KindMinus {
			if v, ok := g.constInt(x.X); ok && v != minInt64 {
				return -v, true
			}
		}
	case *ast.CastExpr:
		return g.constInt(x.X)
	case *ast.BinExpr:
		a, ok := g.constInt(x.L)
		if !ok {
			return 0, false
		}
		b, ok := g.constInt(x.R)
		if !ok {
			return 0, false
		}
		switch x.Op {
		case token.KindPlus:
			if (b > 0 && a > maxInt64-b) || (b < 0 && a < minInt64-b) {
				return 0, false
			}
			return a + b, true
		case token.KindMinus:
			if (b < 0 && a > maxInt64+b) || (b > 0 && a < minInt64+b) {
				return 0, false
			}
			return a - b, true
		case token.KindStar:
			c := a * b
			if a != 0 && c/a != b {
				return 0, false
			}
			return c, true
		}
	case *ast.MethodCallExpr:
		if x.Name == "len" && len(x.Args) == 0 {
			return g.constArrayLen(x.Recv)
		}
	case *ast.CallExpr:
		if id, ok := x.Callee.(*ast.IdentExpr); ok && id.Name == "len" && len(x.Args) == 1 {
			return g.constArrayLen(x.Args[0])
		}
	}
	return 0, false
}

func (g *gen) constIntName(name string) (int64, bool) {
	cn := g.info.Consts[name]
	if cn == nil || cn.Val.Ty == nil || !cn.Val.Ty.Kind.IsInt() {
		return 0, false
	}
	if cn.Val.Ty.Kind.IsSigned() {
		return cn.Val.Int, true
	}
	if cn.Val.Uint > uint64(maxInt64) {
		return 0, false
	}
	return int64(cn.Val.Uint), true
}

func (g *gen) constArrayLen(e ast.Expr) (int64, bool) {
	t := g.info.TypeOf(e)
	if t == nil {
		return 0, false
	}
	if t.Kind == types.Array {
		return t.Len, true
	}
	if (t.Kind == types.Ref || t.Kind == types.Ptr) && t.Elem != nil && t.Elem.Kind == types.Array {
		return t.Elem.Len, true
	}
	return 0, false
}

// parseIntLiteral parses a Zexi integer literal (decimal, 0x, 0o, 0b, with
// optional underscores).
func parseIntLiteral(text string) (int64, bool) {
	s := strings.ReplaceAll(text, "_", "")
	base := 10
	if len(s) > 2 && s[0] == '0' {
		switch s[1] {
		case 'x', 'X':
			base, s = 16, s[2:]
		case 'o', 'O':
			base, s = 8, s[2:]
		case 'b', 'B':
			base, s = 2, s[2:]
		}
	}
	if v, err := strconv.ParseInt(s, base, 64); err == nil {
		return v, true
	}
	if v, err := strconv.ParseUint(s, base, 64); err == nil && v <= uint64(maxInt64) {
		return int64(v), true
	}
	return 0, false
}

// value emits e as a C expression. Compound expressions that contain
// statements are wrapped in a GNU statement expression, `({ ... })`.
func (g *gen) value(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.LiteralExpr:
		return g.literal(x)

	case *ast.LambdaExpr:
		return g.lambdaValue(x)

	case *ast.IdentExpr:
		if fn := g.info.FnValues[x]; fn != nil {
			return "(void *)&zx_rec_" + funcName(fn)
		}
		if ctor := g.info.Ctors[x]; ctor != nil {
			return g.enumConstruct(ctor, nil)
		}
		return g.identValue(x.Name, x.Sp)

	case *ast.PathExpr:
		if len(x.Segments) == 1 {
			return g.identValue(x.Segments[0], x.Sp)
		}
		if ctor := g.info.Ctors[x]; ctor != nil {
			return g.enumConstruct(ctor, nil)
		}
		return "0 /* unresolved path */"

	case *ast.UnExpr:
		switch x.Op {
		case token.KindMinus:
			if lit, ok := x.X.(*ast.LiteralExpr); ok && lit.Kind == token.KindInteger {
				if macro, ok := intMinMacro(lit.Text); ok {
					// `-9223372036854775808` is not a valid C constant; the
					// <stdint.h> macro is.
					return macro
				}
			}
			if g.opts.DebugChecks {
				// -INT_MIN overflows; the checked helper reports it instead of
				// silently producing the same negative value.
				if t := g.info.TypeOf(x); t != nil && t.Kind.IsInt() && t.Kind.IsSigned() {
					return "(" + g.wantCheckedArith("neg", ctype(t)) + "(" + g.value(x.X) + "))"
				}
			}
			value := "(-" + g.value(x.X) + ")"
			// C promotes i8/i16 and u8/u16 to int before negating. Restore
			// the Zexi expression type so release-mode arithmetic wraps at
			// its declared width even when the result is used directly.
			if t := g.info.TypeOf(x); t != nil && t.Kind.IsNumeric() {
				return "((" + ctype(t) + ")" + value + ")"
			}
			return value
		case token.KindBang:
			return "(!" + g.value(x.X) + ")"
		case token.KindStar:
			if t := g.info.TypeOf(x); isSliceLike(t) {
				return g.value(x.X)
			}
			return "(*" + g.value(x.X) + ")"
		case token.KindAmp:
			if x.Mut {
				// An exclusive borrow can write the local, so any proven range
				// for it (or for the slice it names) no longer holds.
				g.killBoundsFact(x.X)
			}
			if t := g.info.TypeOf(x); t != nil && t.Kind == types.Ref && isSliceLike(t) {
				return g.value(x.X)
			}
			return "(&" + g.value(x.X) + ")"
		}
		return "0"

	case *ast.BinExpr:
		return g.binValue(x)

	case *ast.AssignExpr:
		return g.assignValue(x)

	case *ast.CastExpr:
		return g.castValue(x)

	case *ast.CallExpr:
		return g.callValue(x)

	case *ast.InterpStrExpr:
		return g.interpStrValue(x)

	case *ast.IfExpr:
		return g.ifValue(x)

	case *ast.Block:
		return g.blockValue(x)

	case *ast.TupleExpr:
		if len(x.Elems) == 0 {
			return "(void)0"
		}
		return "0"

	case *ast.FieldExpr:
		return g.fieldValue(x)

	case *ast.MethodCallExpr:
		return g.methodCallValue(x)

	case *ast.StructLitExpr:
		return g.structLitValue(x)

	case *ast.ArrayLitExpr:
		return g.arrayLitValue(x)

	case *ast.IndexExpr:
		return g.indexValue(x)

	case *ast.SliceExpr:
		if t := g.info.TypeOf(x); isSliceLike(t) {
			return g.sliceRangeValue(x)
		}
		return g.sliceValue(x)

	case *ast.MatchExpr:
		return g.matchValue(x)

	case *ast.TryExpr:
		if m := g.info.TryMatches[x]; m != nil {
			return g.matchValue(m)
		}
		return "0 /* unsupported try */"

	case *ast.LoopExpr:
		return g.loopValue(x)

	case *ast.JumpExpr:
		// A jump used in value position only occurs in a diverging tail; emit
		// it as a statement expression so it type-checks.
		sub := &writer{indent: g.w.indent + 1}
		save := g.w
		g.w = sub
		g.subExpr++
		g.jumpStmt(x)
		g.subExpr--
		g.w = save
		return "({ " + sub.b.String() + " 0; })"

	default:
		return "0 /* unsupported expression */"
	}
}

// castValue lowers `expr as T`. An integer-to-integer or integer-to-float cast
// is a plain C conversion; a float-to-integer cast is checked first, because C
// leaves it undefined when the truncated value does not fit (including for NaN
// and infinity). `floatToIntCast` turns that corner into the same panic the
// other run-time checks use.
func (g *gen) castValue(x *ast.CastExpr) string {
	dst := g.info.TypeOf(x)
	src := g.info.TypeOf(x.X)
	raw := g.value(x.X)
	if src != nil && dst != nil {
		switch {
		case src.Kind.IsFloat() && (dst.Kind.IsInt() || dst.Kind == types.Char):
			return g.floatToIntCast(dst, raw)
		case src.Kind == types.F64 && dst.Kind == types.F32:
			return g.floatToFloatCast(raw)
		}
	}
	return "((" + ctype(dst) + ")(" + raw + "))"
}

// floatToIntCast guards a float-to-integer conversion with the exact range in
// which C's truncating conversion is defined. The bounds are exclusive: the
// truncated integral part must land in [min, max], so a signed cast accepts
// values strictly above min-1 and strictly below max+1, and an unsigned cast
// accepts values strictly above -1 and strictly below 2^width. NaN and the
// infinities fail every comparison and panic like any other out-of-range value.
func (g *gen) floatToIntCast(dst *types.Type, raw string) string {
	lo, hi, ok := dst.Kind.FloatCastBounds()
	if !ok {
		return "((" + ctype(dst) + ")(" + raw + "))"
	}
	g.hasPanic = true
	ct := ctype(dst)
	v := g.tmpName()
	return fmt.Sprintf("({ double %s = (double)(%s); if (!(%s > %s && %s < %s)) zx_panicf(\"attempt to cast a float out of range\"); (%s)%s; })",
		v, raw, v, lo, v, hi, ct, v)
}

// floatToFloatCast guards a narrowing f64-to-f32 cast. C leaves the conversion
// undefined for a finite value outside float's range; infinities and NaN are
// representable in f32 and pass through unchanged.
func (g *gen) floatToFloatCast(raw string) string {
	g.hasPanic = true
	v := g.tmpName()
	return fmt.Sprintf("({ double %s = (double)(%s); if (isfinite(%s) && (%s > FLT_MAX || %s < -FLT_MAX)) zx_panicf(\"attempt to cast a float out of range\"); (float)%s; })",
		v, raw, v, v, v, v)
}

// isStrType reports whether t is the borrowed `str` or the owning `String`.
func isStrType(t *types.Type) bool {
	return t != nil && (t.Kind == types.Str || t.Kind == types.StringKind)
}

// withStrArgs evaluates each argument as a C `const char *`, binding temporary
// `String` operands to locals so their buffers outlive the generated call, then
// dropping those temporaries. `str` operands and `String` places are passed
// through directly (`String` places by address). When retType is "", the call is
// emitted as a statement (its value is discarded); otherwise its result is
// returned from a GNU statement expression.
func (g *gen) withStrArgs(args []ast.Expr, retType string, stringify bool, call func(ps []string) string) string {
	ps := make([]string, len(args))
	var decls, drops []string
	for i, e := range args {
		t := g.info.TypeOf(e)
		if t != nil && t.Kind == types.StringKind {
			if !isLvalue(e) {
				tm := g.tmpName()
				decls = append(decls, "zx_String "+tm+" = "+g.value(e)+";")
				ps[i] = "zx_string_as_str(&" + tm + ")"
				drops = append(drops, "zx_drop_String(&"+tm+");")
				continue
			}
			ps[i] = "zx_string_as_str(&" + g.value(e) + ")"
			continue
		}
		if stringify && isTextable(t) {
			// A number, `bool`, or `char` is rendered into a local buffer so it
			// can be concatenated. The buffer outlives the call because the
			// whole expression is one statement expression.
			buf := g.tmpName()
			decls = append(decls, g.textDecl(buf, e))
			ps[i] = buf
			continue
		}
		ps[i] = g.value(e)
	}
	if len(decls) == 0 {
		return call(ps)
	}
	var b strings.Builder
	b.WriteString("({ ")
	for _, d := range decls {
		b.WriteString(d + " ")
	}
	r := ""
	var head strings.Builder
	for _, d := range decls {
		head.WriteString(d + " ")
	}
	if retType != "" {
		r = g.tmpName()
		head.WriteString(retType + " " + r + " = " + call(ps) + "; ")
	} else {
		head.WriteString(call(ps) + "; ")
	}
	for _, d := range drops {
		head.WriteString(d + " ")
	}
	if r != "" {
		head.WriteString(r + "; })")
	} else {
		head.WriteString("(void)0; })")
	}
	return "({ " + head.String()
}

// callWithDrops wraps `call` so that `drops` run after it, before its value is
// used. retType is the C type used to hold the result, or "" for none.
func (g *gen) callWithDrops(call, retType string, drops []string) string {
	if retType == "" {
		var b strings.Builder
		b.WriteString("({ " + call + "; ")
		for _, d := range drops {
			b.WriteString(d + " ")
		}
		b.WriteString("(void)0; })")
		return b.String()
	}
	r := g.tmpName()
	var b strings.Builder
	b.WriteString("({ " + retType + " " + r + " = " + call + "; ")
	for _, d := range drops {
		b.WriteString(d + " ")
	}
	b.WriteString(r + "; })")
	return b.String()
}

// isTextable reports whether t can be rendered as text for `"s" + value`.
func isTextable(t *types.Type) bool {
	if t == nil {
		return false
	}
	return t.Kind.IsNumeric() || t.Kind == types.Bool || t.Kind == types.Char
}

// textDecl declares a local text buffer holding the rendering of e, for use as
// a `str` argument.
func (g *gen) textDecl(buf string, e ast.Expr) string {
	t := g.info.TypeOf(e)
	v := g.value(e)
	if t != nil && t.Kind == types.Char {
		g.hasChar = true // emits the UTF-8 encoder
		return fmt.Sprintf("char %s[8]; %s[zx_utf8_encode((uint32_t)(%s), %s)] = 0;", buf, buf, v, buf)
	}
	format, cast := printFormat(t)
	return fmt.Sprintf(`char %s[32]; snprintf(%s, sizeof %s, "%s", %s);`, buf, buf, buf, format, cast(v))
}

// withArgs emits a call, coercing each argument whose parameter type is `str`
// from an owning `String`. Temporary `String` arguments are bound to locals
// inside a statement expression so their buffers outlive the call and are then
// freed. When retType is "", the call is emitted as a statement.
// stabilizeArgs pins the evaluation point of every argument when one of them
// moves an owned value out of a place. C leaves argument order unspecified, so
// `take(p.name.clone(), p)` could move `p` first and hand the callee a cleared
// string; the same shape appears in `m.insert(st.name.clone(), st)`. When any
// argument emits a move, all of them are bound to temporaries in source order,
// the call reads those, and the temporaries that were moved out are cleared
// afterwards — a by-value pass transfers ownership, so clearing is what keeps
// the destructor a no-op rather than a double free.
func (g *gen) stabilizeArgs(ps []string, ts []*types.Type) (decls, call, clears []string, ok bool) {
	if len(ps) < 2 {
		return nil, ps, nil, false
	}
	moves := false
	for _, p := range ps {
		if strings.Contains(p, "zx_move_") {
			moves = true
			break
		}
	}
	if !moves {
		return nil, ps, nil, false
	}
	call = make([]string, len(ps))
	for i, p := range ps {
		tm := g.tmpName()
		decls = append(decls, ctype(ts[i])+" "+tm+" = "+p+";")
		call[i] = tm
		if strings.Contains(p, "zx_move_") {
			clears = append(clears, "memset(&"+tm+", 0, sizeof("+tm+"));")
		}
	}
	return decls, call, clears, true
}

func (g *gen) withArgs(args []ast.Expr, wants []*types.Type, retType string, call func(ps []string) string, variadic bool) string {
	ps := make([]string, len(args))
	var decls, drops []string
	for i, e := range args {
		wantStr := i < len(wants) && wants[i] != nil && wants[i].Kind == types.Str
		t := g.info.TypeOf(e)
		if wantStr && t != nil && t.Kind == types.StringKind {
			if !isLvalue(e) {
				tm := g.tmpName()
				decls = append(decls, "zx_String "+tm+" = "+g.value(e)+";")
				ps[i] = "zx_string_as_str(&" + tm + ")"
				drops = append(drops, "zx_drop_String(&"+tm+");")
				continue
			}
			ps[i] = "zx_string_as_str(&" + g.value(e) + ")"
			continue
		}
		if variadic && i >= len(wants) && t != nil && t.Kind == types.StringKind {
			if !isLvalue(e) {
				tm := g.tmpName()
				decls = append(decls, "zx_String "+tm+" = "+g.value(e)+";")
				ps[i] = "zx_string_as_str(&" + tm + ")"
				drops = append(drops, "zx_drop_String(&"+tm+");")
				continue
			}
			ps[i] = "zx_string_as_str(&" + g.value(e) + ")"
			continue
		}
		var want2 *types.Type
		if i < len(wants) {
			want2 = wants[i]
		}
		beforePre, beforePost := len(g.argPre), len(g.argPost)
		g.inCallArgs++
		ps[i] = g.coerce(e, want2)
		g.inCallArgs--
		// An argument may have bound a temporary (a computed `String` behind
		// `cstr`): its declaration joins the prelude and its free the postlude,
		// in argument order.
		decls = append(decls, g.argPre[beforePre:]...)
		drops = append(drops, g.argPost[beforePost:]...)
		g.argPre, g.argPost = g.argPre[:beforePre], g.argPost[:beforePost]
	}
	gts := make([]*types.Type, len(args))
	for i, e := range args {
		gts[i] = g.info.TypeOf(e)
	}
	var clears []string
	if sdecls, sps, sclears, ok := g.stabilizeArgs(ps, gts); ok {
		decls = append(decls, sdecls...)
		clears = sclears
		ps = sps
	}
	if len(decls) == 0 && len(drops) == 0 {
		return call(ps)
	}
	var b strings.Builder
	b.WriteString("({ ")
	for _, d := range decls {
		b.WriteString(d + " ")
	}
	if retType != "" {
		r := g.tmpName()
		b.WriteString(retType + " " + r + " = " + call(ps) + "; ")
		for _, d := range drops {
			b.WriteString(d + " ")
		}
		for _, d := range clears {
			b.WriteString(d + " ")
		}
		b.WriteString(r + "; })")
		return b.String()
	}
	b.WriteString(call(ps) + "; ")
	for _, d := range drops {
		b.WriteString(d + " ")
	}
	for _, d := range clears {
		b.WriteString(d + " ")
	}
	b.WriteString("(void)0; })")
	return b.String()
}

// exprStmtType returns the C type used to capture an expression's value when it
// must be wrapped in a statement expression, or "" when it yields no value.
func (g *gen) exprStmtType(x ast.Expr) string {
	t := g.info.TypeOf(x)
	if t == nil || t.Kind == types.Unit || t.Kind == types.Never {
		return ""
	}
	return ctype(t)
}

func (g *gen) binValue(x *ast.BinExpr) string {
	if x.Op == token.KindDotDot || x.Op == token.KindDotDotEq {
		return "0 /* range outside of for */"
	}
	// String concatenation: `+` with a `str`/`String` operand allocates a fresh
	// `String`. Operands are borrowed (their bytes copied), so temporaries are
	// freed only after the result is built. A number, `bool`, or `char` on the
	// other side is rendered as text first.
	if x.Op == token.KindPlus && (isStrType(g.info.TypeOf(x.L)) || isStrType(g.info.TypeOf(x.R))) {
		return g.withStrArgs([]ast.Expr{x.L, x.R}, "zx_String", true, func(ps []string) string {
			return "zx_string_concat(" + ps[0] + ", " + ps[1] + ")"
		})
	}
	// A comparison that reads through a borrow: `n > 7` where `n: &i64`, or
	// `s == "b"` where `s: &String`. The checker peeled the reference for its
	// type check, so the dereference belongs here.
	if isComparisonOp(x.Op) && (g.borrowsValue(x.L) || g.borrowsValue(x.R)) {
		l, r := g.cmpOperand(x.L), g.cmpOperand(x.R)
		if isStrType(g.peelRef(x.L)) && isStrType(g.peelRef(x.R)) {
			return "(strcmp(" + l + ", " + r + ") " + x.Op.String() + " 0)"
		}
		return "(" + l + " " + x.Op.String() + " " + r + ")"
	}
	// String comparison compares bytes, not pointers, for any mix of `str` and
	// `String`. Ordering follows strcmp's byte order, which is the same order
	// Rust's Ord gives str.
	if isStrType(g.info.TypeOf(x.L)) && isStrType(g.info.TypeOf(x.R)) {
		switch x.Op {
		case token.KindEqEq, token.KindBangEq, token.KindLt, token.KindLe, token.KindGt, token.KindGe:
			return g.withStrArgs([]ast.Expr{x.L, x.R}, "bool", false, func(ps []string) string {
				return "(strcmp(" + ps[0] + ", " + ps[1] + ") " + x.Op.String() + " 0)"
			})
		}
	}
	if x.Op == token.KindShl || x.Op == token.KindShr {
		return g.shiftValue(x)
	}
	if g.checkedInt(x) {
		return g.checkedBinOp(x)
	}
	if x.Op == token.KindAmpAmp || x.Op == token.KindPipePipe {
		// C skips the right side when the left decides the result.
		return "(" + g.value(x.L) + " " + x.Op.String() + " " + g.condValue(x.R) + ")"
	}
	value := "(" + g.value(x.L) + " " + x.Op.String() + " " + g.value(x.R) + ")"
	// C integer promotions otherwise leave narrow results as int, changing
	// overflow and subsequent operations when no assignment forces a cast.
	// The cast also preserves f32 rounding at every typed expression boundary.
	if t := g.info.TypeOf(x); t != nil && t.Kind.IsNumeric() {
		return "((" + ctype(t) + ")" + value + ")"
	}
	return value
}

// shiftValue lowers `a << b` / `a >> b` into C that is never undefined.
//
// C makes a shift undefined when the count is negative or not less than the
// width, and a signed left shift is undefined when it overflows. The checker
// rejects a constant count that is out of range; a run-time count is checked
// here and panics. The value side is then computed so that no signed overflow
// can occur: a left shift runs in the unsigned domain, and a signed right shift
// is spelled out as an arithmetic shift rather than relying on the
// implementation-defined behaviour of `>>` on a negative value.
func (g *gen) shiftValue(x *ast.BinExpr) string {
	t := g.info.TypeOf(x)
	ct := ctype(t)
	left := x.Op == token.KindShl
	a, b, res := g.tmpName(), g.tmpName(), g.tmpName()
	g.hasPanic = true
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s %s = %s; %s %s = %s; ", ct, a, g.value(x.L), ct, b, g.value(x.R))
	sb.WriteString(g.shiftCheck(t, b, left))
	fmt.Fprintf(&sb, "%s %s = %s; %s;", ct, res, g.shiftExpr(t, a, b, left), res)
	return "({ " + sb.String() + " })"
}

// shiftCheck emits the count test shared by the binary and compound shift
// forms: a count that is negative or at least the value's width is undefined in
// C, so it panics instead. `sizeof` keeps the bound right for `isize`/`usize` on
// a 32-bit target.
func (g *gen) shiftCheck(t *types.Type, b string, left bool) string {
	ct := ctype(t)
	dir := "right"
	if left {
		dir = "left"
	}
	if t.Kind.IsSigned() {
		return fmt.Sprintf("if (%s < 0 || %s >= (int)(sizeof(%s) * 8)) zx_panicf(\"attempt to shift %s with overflow\"); ",
			b, b, ct, dir)
	}
	return fmt.Sprintf("if (%s >= (int)(sizeof(%s) * 8)) zx_panicf(\"attempt to shift %s with overflow\"); ",
		b, ct, dir)
}

// shiftExpr computes `a << b` or `a >> b` without relying on C's undefined or
// implementation-defined corners. A left shift runs in the unsigned domain (so
// the result wraps at the type's width rather than overflowing a signed value),
// and a signed right shift is spelled out as an arithmetic shift instead of
// depending on the implementation's `>>`.
func (g *gen) shiftExpr(t *types.Type, a, b string, left bool) string {
	ct := ctype(t)
	switch {
	case left:
		return fmt.Sprintf("(%s)((%s)%s << %s)", ct, unsignedCT(t), a, b)
	case t.Kind.IsSigned():
		// Arithmetic shift through an unsigned 64-bit intermediate, then
		// truncate: the result is the same as the target's usual `>>` but
		// does not depend on it.
		return fmt.Sprintf("(%s)(((int64_t)%s < 0) ? (uint64_t)(~((~(uint64_t)(int64_t)%s) >> %s)) : ((uint64_t)(int64_t)%s >> %s))",
			ct, a, a, b, a, b)
	default:
		return fmt.Sprintf("(%s)(%s >> %s)", ct, a, b)
	}
}

// unsignedCT returns the unsigned C type with the same width as t, which is the
// domain a signed shift is computed in.
func unsignedCT(t *types.Type) string {
	switch t.Kind {
	case types.I8, types.U8:
		return "uint8_t"
	case types.I16, types.U16:
		return "uint16_t"
	case types.I32, types.U32:
		return "uint32_t"
	case types.I64, types.U64:
		return "uint64_t"
	case types.Isize, types.Usize:
		return "uintptr_t"
	}
	return ctype(t)
}

// checkedInt reports whether `x` is an integer operation that needs a run-time
// check: division and modulo by zero always do, and `+ - *` do in a debug
// build.
func (g *gen) checkedInt(x *ast.BinExpr) bool {
	switch x.Op {
	case token.KindSlash, token.KindPercent:
		t := g.info.TypeOf(x)
		return t != nil && t.Kind.IsInt()
	case token.KindPlus, token.KindMinus, token.KindStar:
		if !g.opts.DebugChecks {
			return false
		}
		t := g.info.TypeOf(x)
		return t != nil && t.Kind.IsInt()
	}
	return false
}

// checkedBinOp lowers a checked integer operation to a single statement
// expression: both operands are evaluated exactly once, in order, and the fault
// panics instead of trapping or wrapping silently.
func (g *gen) checkedBinOp(x *ast.BinExpr) string {
	g.hasPanic = true
	t := g.info.TypeOf(x)
	ct := ctype(t)
	// Operand statements (a nested match, say) are emitted to the enclosing
	// writer first; only the checks stay inside the statement expression.
	lv, rv := g.value(x.L), g.value(x.R)
	a, b, r := g.tmpName(), g.tmpName(), g.tmpName()
	var b2 strings.Builder
	fmt.Fprintf(&b2, "%s %s = %s; %s %s = %s; ", ct, a, lv, ct, b, rv)
	fmt.Fprintf(&b2, "%s %s; ", ct, r)
	if x.Op == token.KindSlash || x.Op == token.KindPercent {
		b2.WriteString(g.checkedDivMod(x.Op, t, a, b, r))
	} else {
		op := map[token.Kind]string{token.KindPlus: "add", token.KindMinus: "sub", token.KindStar: "mul"}[x.Op]
		fmt.Fprintf(&b2, "%s = %s(%s, %s); ", r, g.wantCheckedArith(op, ct), a, b)
	}
	fmt.Fprintf(&b2, "%s;", r)
	return "({ " + b2.String() + " })"
}

// checkedDivMod emits the zero-divisor and signed-overflow checks and stores the
// quotient or remainder in r. a and b are already-evaluated operands of type t.
func (g *gen) checkedDivMod(op token.Kind, t *types.Type, a, b, r string) string {
	g.hasPanic = true
	ct := ctype(t)
	var sb strings.Builder
	// A zero divisor traps on every target, so this check is not optional:
	// without it the process dies on SIGFPE with no message and takes the
	// buffered output with it.
	what := "divide"
	if op == token.KindPercent {
		what = "calculate the remainder of a division"
	}
	fmt.Fprintf(&sb, "if (%s == 0) zx_panicf(\"attempt to %s by zero\"); ", b, what)
	switch {
	case op == token.KindSlash && t.Kind.IsSigned():
		// x86 also traps on INT_MIN / -1, even under -fwrapv, so handle a
		// divisor of -1 without the divide instruction.
		fmt.Fprintf(&sb, "if (%s == (%s)(-1)) { if (%s == %s) zx_panicf(\"attempt to divide with overflow\"); %s = (%s)(-%s); } else %s = (%s)(%s / %s); ",
			b, ct, a, cMinValue(ct), r, ct, a, r, ct, a, b)
	case op == token.KindPercent && t.Kind.IsSigned():
		// The remainder of any value by -1 is zero; skipping the divide
		// also avoids the INT_MIN % -1 trap.
		fmt.Fprintf(&sb, "%s = (%s == (%s)(-1)) ? (%s)0 : (%s)(%s %% %s); ", r, b, ct, ct, ct, a, b)
	default:
		opStr := "/"
		if op == token.KindPercent {
			opStr = "%"
		}
		fmt.Fprintf(&sb, "%s = (%s)(%s %s %s); ", r, ct, a, opStr, b)
	}
	return sb.String()
}

// shiftAssign lowers `lhs <<= rhs` and `lhs >>= rhs` through the same runtime
// count check as the binary forms. The left-hand place is bound once through a
// pointer, so a subscript with a side effect is evaluated exactly once, and the
// expression's value is the assigned result (like every compound assignment).
func (g *gen) shiftAssign(x *ast.AssignExpr, t *types.Type) string {
	g.hasPanic = true
	ct := ctype(t)
	left := x.Op == token.KindShlEq
	p, b, r := g.tmpName(), g.tmpName(), g.tmpName()
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s *%s = &(%s); %s %s = %s; ", ct, p, g.value(x.Lhs), ct, b, g.value(x.Rhs))
	sb.WriteString(g.shiftCheck(t, b, left))
	fmt.Fprintf(&sb, "%s %s = %s; *%s = %s; %s; })", ct, r, g.shiftExpr(t, "(*"+p+")", b, left), p, r, r)
	return "({ " + sb.String()
}

// checkedCompoundDiv lowers `lhs /= rhs` and `lhs %= rhs` for integers through
// the same run-time checks as the binary forms. The left-hand place is bound
// once through a pointer, so a subscript with a side effect is evaluated
// exactly once.
func (g *gen) checkedCompoundDiv(x *ast.AssignExpr, t *types.Type) string {
	g.hasPanic = true
	ct := ctype(t)
	op := token.KindSlash
	if x.Op == token.KindPercentEq {
		op = token.KindPercent
	}
	p, a, b, r := g.tmpName(), g.tmpName(), g.tmpName(), g.tmpName()
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s *%s = &(%s); %s %s = *%s; %s %s = %s; %s %s; ",
		ct, p, g.value(x.Lhs), ct, a, p, ct, b, g.value(x.Rhs), ct, r)
	sb.WriteString(g.checkedDivMod(op, t, a, b, r))
	fmt.Fprintf(&sb, " *%s = %s; })", p, r)
	return "({ " + sb.String()
}

func (g *gen) ifValue(x *ast.IfExpr) string {
	t := g.info.TypeOf(x)
	if t == nil || t.Kind == types.Unit || t.Kind == types.Never {
		// Not a value; evaluate for effect.
		sub := &writer{indent: g.w.indent + 1}
		save := g.w
		g.w = sub
		g.subExpr++
		g.ifStmt(x)
		g.subExpr--
		g.w = save
		return "({ " + sub.b.String() + " 0; })"
	}
	if x.Else == nil {
		return "0"
	}
	tmp := g.tmpName()
	sub := &writer{indent: g.w.indent + 1}
	sub.line("%s %s;", ctype(t), tmp)
	// A branch that diverges (`return`, `break`, `panic`) produces no value: its
	// statement expression ends in `(void)0`, so assigning it to `tmp` would be
	// "void value not ignored". Emit it as a plain statement instead.
	thenDiverges := diverges(g.info.TypeOf(x.Then))
	sub.line("if (%s) {", g.value(x.Cond))
	sub.indent++
	if thenDiverges {
		sub.line("%s;", g.branchValue(x.Then))
	} else {
		sub.line("%s = %s;", tmp, g.branchValue(x.Then))
	}
	sub.indent--
	var elseV string
	elseDiverges := false
	if blk, ok := x.Else.(*ast.Block); ok {
		elseV = g.branchValue(blk)
		elseDiverges = diverges(g.info.TypeOf(blk))
	} else {
		elseV = g.value(x.Else)
		elseDiverges = diverges(g.info.TypeOf(x.Else))
	}
	sub.line("} else {")
	sub.indent++
	if elseDiverges {
		sub.line("%s;", elseV)
	} else {
		sub.line("%s = %s;", tmp, elseV)
	}
	sub.indent--
	sub.line("}")
	sub.line("%s;", tmp)
	return "({ " + sub.b.String() + " })"
}

// diverges reports whether a branch type never produces a value.
func diverges(t *types.Type) bool {
	return t != nil && (t.Kind == types.Never || t.Kind == types.Invalid)
}

// branchValue emits a block's value: statements followed by the tail as a
// value, wrapped as a statement expression.
func (g *gen) branchValue(b *ast.Block) string {
	if len(b.Stmts) == 0 && b.Tail != nil {
		// Consume, like blockValue does: a resource-owning place used as
		// a branch value must move, or both the place and the branch
		// result would own (and drop) the same buffer.
		return g.consume(b.Tail)
	}
	return g.blockValue(b)
}

func (g *gen) blockValue(b *ast.Block) string {
	sub := &writer{indent: g.w.indent + 1}
	save := g.w
	g.w = sub
	g.subExpr++
	g.pushScope()
	g.openDropFrame()
	for _, s := range b.Stmts {
		g.stmt(s)
	}
	final := "(void)0"
	if b.Tail != nil {
		t := g.info.TypeOf(b.Tail)
		if t != nil && t.Kind != types.Unit && t.Kind != types.Never {
			// Materialize before the scope's destructors run: the tail may read
			// locals that the drops would otherwise free first.
			tm := g.tmpName()
			g.w.line("%s %s = %s;", ctype(t), tm, g.consume(b.Tail))
			final = tm
		} else {
			final = g.value(b.Tail)
		}
	}
	g.closeDropFrame()
	g.popScope()
	sub.line("%s;", final)
	g.subExpr--
	g.w = save
	return "({ " + sub.b.String() + " })"
}

func (g *gen) identValue(name string, _ token.Span) string {
	if cn, ok := g.lookupLocal(name); ok {
		return cn
	}
	if _, ok := g.info.Consts[name]; ok {
		return cname(name)
	}
	if fn, ok := g.info.Fns[name]; ok {
		// A bare function name in value position is the shared record that
		// carries its closure calling convention.
		return "(void *)&zx_rec_" + funcName(fn)
	}
	return "0 /* unresolved " + name + " */"
}

// isCalleePlace reports whether a callee expression can be repeated without
// side effects (a local or a repeated field/index chain over locals).
func isCalleePlace(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.IdentExpr:
		return true
	case *ast.FieldExpr:
		return isCalleePlace(x.Recv)
	case *ast.IndexExpr:
		return isCalleePlace(x.Recv)
	case *ast.UnExpr:
		return x.Op == token.KindStar && isCalleePlace(x.X)
	}
	return false
}

func (g *gen) callValue(x *ast.CallExpr) string {
	if p, ok := x.Callee.(*ast.PathExpr); ok && len(p.Segments) == 2 && p.Segments[0] == "String" {
		return g.stringCtorValue(x, p.Segments[1])
	}
	if p, ok := x.Callee.(*ast.PathExpr); ok && len(p.Segments) == 2 && p.Segments[0] == "Vec" {
		return g.vecCtorValue(x, p.Segments[1])
	}
	if p, ok := x.Callee.(*ast.PathExpr); ok && len(p.Segments) == 2 && p.Segments[0] == "HashMap" {
		return g.mapCtorValue(x, p.Segments[1])
	}
	// Calling a function value (a local, parameter, or field) needs an
	// explicit function-pointer cast: the value itself has C type `void *`.
	if ft := g.info.Indirect[x]; ft != nil {
		params := make([]string, len(ft.Params))
		for i, p := range ft.Params {
			params[i] = ctype(p)
		}
		sig := ctype(ft.Ret) + " (*)(void *"
		if len(params) > 0 {
			sig += ", " + strings.Join(params, ", ")
		}
		sig += ")"
		calleeIsPlace := isCalleePlace(x.Callee)
		callee := ""
		if calleeIsPlace {
			callee = g.value(x.Callee)
		}
		// A callee that is not a plain name is evaluated once into a temporary,
		// so `f()(x)` and `handlers[i](req)` cannot run the sub-expression twice.
		// The temporary owns a reference, released after the call.
		once := callee
		if !calleeIsPlace {
			once = g.tmpName()
		}
		return g.withArgs(x.Args, ft.Params, g.exprStmtType(x), func(ps []string) string {
			args := append([]string{"(void *)" + once}, ps...)
			call := "((" + sig + ")(((zx_Closure *)" + once + ")->fn))(" + strings.Join(args, ", ") + ")"
			if calleeIsPlace {
				return call
			}
			bound := "void *" + once + " = " + g.coerce(x.Callee, ft) + "; "
			drop := "zx_drop_" + typeMangle(ft) + "(&" + once + "); "
			retC := ctype(ft.Ret)
			if retC == "void" {
				return "({ " + bound + call + "; " + drop + "})"
			}
			res := g.tmpName()
			return "({ " + bound + retC + " " + res + " = " + call + "; " + drop + res + "; })"
		}, false)
	}
	if ctor := g.info.Ctors[x]; ctor != nil {
		return g.enumConstruct(ctor, x.Args)
	}
	if st := g.info.TupleCtors[x]; st != nil {
		// `Pair(1, 2)`: a compound literal in field order.
		if len(st.Fields) == 0 {
			return "((" + typeName(st.Name) + "){ 0 })"
		}
		var parts []string
		for i, f := range st.Fields {
			s := zeroValue(f.Ty)
			if i < len(x.Args) {
				s = g.consume(x.Args[i])
			}
			parts = append(parts, "."+fieldName(f.Name)+" = "+s)
		}
		return "((" + typeName(st.Name) + "){ " + strings.Join(parts, ", ") + " })"
	}
	if fn := g.info.Resolved[x]; fn != nil {
		return g.withArgs(x.Args, fn.Params, g.exprStmtType(x), func(ps []string) string {
			return funcName(fn) + "(" + strings.Join(ps, ", ") + ")"
		}, fn.Variadic)
	}
	name := ""
	switch c := x.Callee.(type) {
	case *ast.IdentExpr:
		name = c.Name
	case *ast.PathExpr:
		if len(c.Segments) == 1 {
			name = c.Segments[0]
		}
	}
	if name == "print" || name == "println" || name == "eprint" || name == "eprintln" {
		return g.printfCall(x, name)
	}
	if name == "panic" {
		return g.panicCall(x)
	}
	if name == "len" {
		return g.lenValue(x)
	}
	if name == "await" {
		if len(x.Args) != 1 {
			return "0"
		}
		return "zxa_await((int64_t)(" + g.value(x.Args[0]) + "))"
	}
	if name == "sizeof" || name == "size_of" || name == "alignof" || name == "align_of" {
		t := g.info.Types[x.Callee]
		if t == nil {
			return "0"
		}
		ct := ctype(t)
		if name == "alignof" || name == "align_of" {
			return "(size_t)_Alignof(" + ct + ")"
		}
		return "(size_t)sizeof(" + ct + ")"
	}
	if name == "cstr" {
		return g.cstrValue(x)
	}
	if name == "from_cstr" {
		if len(x.Args) != 1 {
			return "0"
		}
		// Copy the C string into an owning zx_String.
		return "zx_string_from((const char *)(" + g.value(x.Args[0]) + "))"
	}
	if name == "arg_count" {
		return "zx_arg_count()"
	}
	if name == "project_dir" {
		return "zx_string_from(" + cQuote(g.opts.ProjectDir) + ")"
	}
	if name == "arg_at" {
		if len(x.Args) != 1 {
			return "zx_string_from(\"\")"
		}
		return "zx_arg_at((int)(" + g.value(x.Args[0]) + "))"
	}
	fn, ok := g.info.Fns[name]
	if !ok {
		return "0 /* call to unknown function */"
	}
	return g.withArgs(x.Args, fn.Params, g.exprStmtType(x), func(ps []string) string {
		return funcName(fn) + "(" + strings.Join(ps, ", ") + ")"
	}, fn.Variadic)
}

// cQuote renders s as a C string literal.
func cQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"':
			b.WriteString("\\\"")
		case '\\':
			b.WriteString("\\\\")
		case '\n':
			b.WriteString("\\n")
		default:
			if c < 32 || c > 126 {
				fmt.Fprintf(&b, "\\%03o", c)
				continue
			}
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// stringCtorValue emits the builtin `String` constructors.
func (g *gen) stringCtorValue(x *ast.CallExpr, name string) string {
	var wants []*types.Type
	switch name {
	case "from":
		wants = []*types.Type{types.StrT}
	case "from_bytes":
		// A byte slice parameter, so `String::from_bytes(&v)` accepts a
		// `Vec<u8>` through the usual `&Vec<T>` -> `&[T]` coercion.
		wants = []*types.Type{{Kind: types.Ref, Elem: &types.Type{Kind: types.Slice, Elem: types.U8T}}}
	}
	return g.withArgs(x.Args, wants, "zx_String", func(ps []string) string {
		return "zx_string_" + name + "(" + strings.Join(ps, ", ") + ")"
	}, false)
}

// panicCall emits the builtin `panic(msg)`: report and stop through the one exit
// path every run-time fault uses, so stdout is flushed and the exit status is
// uniform. Its type is `never`, which is why an arm body can be a panic.
func (g *gen) panicCall(x *ast.CallExpr) string {
	g.hasPanic = true
	if len(x.Args) == 0 {
		return `zx_panicf("panic")`
	}
	t := g.info.TypeOf(x.Args[0])
	if t != nil && t.Kind == types.StringKind {
		if isLvalue(x.Args[0]) {
			return `zx_panicf("%s", zx_string_as_str(&` + g.value(x.Args[0]) + `))`
		}
		// A temporary owner: bind it so its buffer outlives the call, and let
		// the panic exit without dropping it (the process is ending).
		tm := g.tmpName()
		return `({ zx_String ` + tm + ` = ` + g.value(x.Args[0]) + `; zx_panicf("%s", zx_string_as_str(&` + tm + `)); })`
	}
	format, cast := printFormat(t)
	return `zx_panicf("` + format + `", ` + cast(g.value(x.Args[0])) + `)`
}

func (g *gen) printfCall(x *ast.CallExpr, name string) string {
	nl := ""
	if name == "println" || name == "eprintln" {
		nl = `\n`
	}
	// `print` writes to stdout, `eprint` to stderr. The only difference is the
	// sink function, so everything below is shared: `printOne` and
	// `printFormat` take the sink to emit against.
	sink := "printf"
	if name == "eprint" || name == "eprintln" {
		sink = "zx_eprintf"
		g.hasEprint = true
	}
	if len(x.Args) == 0 {
		return fmt.Sprintf(`%s("%s")`, sink, nl)
	}
	if format, ok := formatLiteralC(x.Args); ok {
		return g.printFormat(x.Args[1:], format, nl, sink)
	}
	if len(x.Args) == 1 {
		return g.printOne(x.Args[0], nl, sink)
	}
	// Several values are printed separated by a single space.
	parts := make([]string, 0, len(x.Args)+1)
	for i, arg := range x.Args {
		if i > 0 {
			parts = append(parts, sink+`(" ")`)
		}
		parts = append(parts, g.printOne(arg, "", sink))
	}
	if nl != "" {
		parts = append(parts, fmt.Sprintf(`%s("%s")`, sink, nl))
	}
	return "({ " + strings.Join(parts, "; ") + "; (void)0; })"
}

// formatLiteralC returns the decoded format string when a call's first
// argument is a string literal containing at least one `{}` placeholder.
func formatLiteralC(args []ast.Expr) (string, bool) {
	if len(args) == 0 {
		return "", false
	}
	lit, ok := args[0].(*ast.LiteralExpr)
	if !ok {
		return "", false
	}
	switch lit.Kind {
	case token.KindString:
		decoded, ok := sema.DecodeString(lit.Text)
		if !ok {
			return "", false
		}
		return decoded, strings.Contains(decoded, "{}")
	case token.KindRawString:
		return lit.Text, strings.Contains(lit.Text, "{}")
	}
	return "", false
}

// splitFormat splits a format string on `{}` into alternating text and
// placeholder segments. The result has one more element than there are
// placeholders, so segment i is followed by argument i.
func splitFormat(format string) []string {
	var segs []string
	rest := format
	for {
		i := strings.Index(rest, "{}")
		if i < 0 {
			segs = append(segs, rest)
			return segs
		}
		segs = append(segs, rest[:i])
		rest = rest[i+2:]
	}
}

// printFormat prints a `{}`-formatted string: literal segments are emitted
// with `%s`, and each placeholder is printed with the same per-type lowering
// `printOne` uses, so `String`, `char`, and numeric values all work.
func (g *gen) printFormat(args []ast.Expr, format, nl, sink string) string {
	segs := splitFormat(format)
	parts := make([]string, 0, len(segs)*2+1)
	for i, seg := range segs {
		if seg != "" {
			parts = append(parts, sink+`("%s", `+cString(seg)+`)`)
		}
		if i < len(args) {
			parts = append(parts, g.printOne(args[i], "", sink))
		}
	}
	if nl != "" {
		parts = append(parts, fmt.Sprintf(`%s("%s")`, sink, nl))
	}
	return "({ " + strings.Join(parts, "; ") + "; (void)0; })"
}

// printOne emits the printing of a single value, optionally followed by `nl`.
func (g *gen) printOne(arg ast.Expr, nl, sink string) string {
	t := g.info.TypeOf(arg)
	if t != nil && t.Kind == types.Ref && t.Elem != nil {
		// `println(s)` where `s: &T` prints the value behind the borrow.
		inner := t.Elem
		v := g.value(arg)
		if inner.Kind == types.StringKind {
			return fmt.Sprintf(`%s("%%s%s", zx_string_as_str(%s))`, sink, nl, v)
		}
		if inner.Kind == types.Char {
			g.hasChar = true
			if nl == "" {
				return fmt.Sprintf(`zx_print_char(*%s)`, v)
			}
			return fmt.Sprintf(`({ zx_print_char(*%s); %s("%s"); })`, v, sink, nl)
		}
		format, cast := printFormat(inner)
		return fmt.Sprintf(`%s("%s%s", %s)`, sink, format, nl, cast("(*"+v+")"))
	}
	if t != nil && t.Kind == types.StringKind {
		if sink == "printf" {
			nlInt := "0"
			if nl != "" {
				nlInt = "1"
			}
			if isLvalue(arg) {
				return fmt.Sprintf(`({ zx_String *zx_pp = &%s; zx_put_bytes(zx_pp->ptr, zx_pp->len, %s); })`, g.value(arg), nlInt)
			}
			tm := g.tmpName()
			return fmt.Sprintf(`({ zx_String %s = %s; zx_put_bytes(%s.ptr, %s.len, %s); zx_drop_String(&%s); })`,
				tm, g.value(arg), tm, tm, nlInt, tm)
		}
		if isLvalue(arg) {
			return fmt.Sprintf(`%s("%%s%s", zx_string_as_str(&%s))`, sink, nl, g.value(arg))
		}
		// A temporary owner is released as soon as it has been printed.
		tm := g.tmpName()
		return fmt.Sprintf(`({ zx_String %s = %s; %s("%%s%s", zx_string_as_str(&%s)); zx_drop_String(&%s); (void)0; })`,
			tm, g.value(arg), sink, nl, tm, tm)
	}
	if t != nil && t.Kind == types.Str {
		nlInt := "0"
		if nl != "" {
			nlInt = "1"
		}
		// `s.as_str()` on a String place: write the String's bytes directly,
		// which avoids strlen and the format parser.
		if mc, ok := arg.(*ast.MethodCallExpr); ok && mc.Name == "as_str" && sink == "printf" && isLvalue(mc.Recv) {
			if rt := g.info.TypeOf(mc.Recv); rt != nil && rt.Kind == types.StringKind {
				return fmt.Sprintf(`({ zx_String *zx_pp = &%s; zx_put_bytes(zx_pp->ptr, zx_pp->len, %s); })`, g.value(mc.Recv), nlInt)
			}
		}
		// A print position fully consumes the borrowed view, so a `String`
		// temporary behind `as_str()` can be bound and dropped right here
		// instead of being leaked for the rest of the program.
		if mc, ok := arg.(*ast.MethodCallExpr); ok && mc.Name == "as_str" && !isLvalue(mc.Recv) {
			if rt := g.info.TypeOf(mc.Recv); rt != nil && rt.Kind == types.StringKind {
				tm := g.tmpName()
				return fmt.Sprintf(`({ zx_String %s = %s; %s("%%s%s", zx_string_as_str(&%s)); zx_drop_String(&%s); (void)0; })`,
					tm, g.value(mc.Recv), sink, nl, tm, tm)
			}
		}
	}
	v := g.value(arg)
	if t != nil && t.Kind == types.Str && sink == "printf" {
		nlInt := "0"
		if nl != "" {
			nlInt = "1"
		}
		return fmt.Sprintf(`({ const char *zx_sp = %s; zx_put_bytes(zx_sp, strlen(zx_sp), %s); })`, v, nlInt)
	}
	if t != nil && t.Kind == types.Char {
		// A `char` is a Unicode scalar value, not a byte: encode it as UTF-8
		// rather than printing the low byte with `%c`.
		g.hasChar = true
		if nl == "" {
			return fmt.Sprintf(`zx_print_char(%s)`, v)
		}
		return fmt.Sprintf(`({ zx_print_char(%s); %s("%s"); })`, v, sink, nl)
	}
	format, cast := printFormat(t)
	return fmt.Sprintf(`%s("%s%s", %s)`, sink, format, nl, cast(v))
}

// borrowsValue reports whether e has a reference type, i.e. a comparison has to
// read through it.
func (g *gen) borrowsValue(e ast.Expr) bool {
	t := g.info.TypeOf(e)
	return t != nil && t.Kind == types.Ref && t.Elem != nil
}

// peelRef returns the type behind a reference, or t itself.
func (g *gen) peelRef(e ast.Expr) *types.Type {
	t := g.info.TypeOf(e)
	if t != nil && t.Kind == types.Ref && t.Elem != nil {
		return t.Elem
	}
	return t
}

// cmpOperand renders a comparison operand, dereferencing a borrow so the
// comparison is over the value that was borrowed.
func (g *gen) cmpOperand(e ast.Expr) string {
	v := g.value(e)
	t := g.info.TypeOf(e)
	if t == nil || t.Kind != types.Ref || t.Elem == nil {
		return v
	}
	if t.Elem.Kind == types.StringKind {
		return "zx_string_as_str(" + v + ")"
	}
	return "(*" + v + ")"
}

func isComparisonOp(op token.Kind) bool {
	switch op {
	case token.KindEqEq, token.KindBangEq, token.KindLt, token.KindLe, token.KindGt, token.KindGe:
		return true
	}
	return false
}

func printFormat(t *types.Type) (format string, cast func(string) string) {
	if t == nil {
		return "%p", func(v string) string { return "(void *)" + v }
	}
	switch {
	case t.Kind == types.Str:
		return "%s", func(v string) string { return v }
	case t.Kind == types.Char:
		return "%c", func(v string) string { return "(int)(" + v + ")" }
	case t.Kind == types.Bool:
		return "%s", func(v string) string { return "(" + v + ` ? "true" : "false")` }
	case t.Kind.IsFloat():
		return "%g", func(v string) string { return "(double)(" + v + ")" }
	case t.Kind.IsUnsigned():
		return "%llu", func(v string) string { return "(unsigned long long)(" + v + ")" }
	case t.Kind.IsInt():
		return "%lld", func(v string) string { return "(long long)(" + v + ")" }
	default:
		return "%p", func(v string) string { return "(void *)" + v }
	}
}

// fieldValue emits a field access, auto-dereferencing a reference or pointer
// receiver so that `p.x` and `r.x` (where `r: &Point`) both work.
func (g *gen) fieldValue(x *ast.FieldExpr) string {
	rt := g.info.TypeOf(x.Recv)
	if rt != nil && (rt.Kind == types.Ref || rt.Kind == types.Ptr) {
		return "(" + g.value(x.Recv) + ")->" + fieldName(x.Field)
	}
	if rt != nil && rt.NeedsDrop() && !isLvalue(x.Recv) {
		// The receiver is an owning temporary (e.g. `vec.remove(i).value`).
		// Bind it so its remaining fields are destroyed, and move the
		// projected field out first so the temporary's drop cannot free it
		// twice. `zx_move` zeroes the source field, which keeps that drop
		// safe (all drop glue here is idempotent).
		tm := g.tmpName()
		ft := g.info.TypeOf(x)
		get := tm + "." + fieldName(x.Field)
		if ft != nil && ft.NeedsDrop() {
			get = "zx_move_" + typeMangle(ft) + "(&" + get + ")"
		}
		return "({ " + ctype(rt) + " " + tm + " = " + g.value(x.Recv) + "; " +
			ctype(ft) + " zx__f = " + get + "; zx_drop_" + typeMangle(rt) + "(&" + tm + "); zx__f; })"
	}
	return "(" + g.value(x.Recv) + ")." + fieldName(x.Field)
}

// methodCallValue emits a resolved method call, passing the receiver by value
// or by address according to the method's `self` parameter.
func (g *gen) methodCallValue(x *ast.MethodCallExpr) string {
	// Builtin `Option`/`Result` methods: the tag tests compare the discriminant,
	// the extractors are the `match` sema desugared them to.
	if variant, ok := g.info.PreludeTag[x]; ok {
		return g.preludeTagValue(x, variant)
	}
	if m := g.info.PreludeMatches[x]; m != nil {
		return g.matchValue(m)
	}
	if base := types.Deref(g.info.TypeOf(x.Recv)); base != nil && base.Kind == types.StringKind {
		return g.stringMethodCall(x)
	}
	if base := types.Deref(g.info.TypeOf(x.Recv)); base != nil && base.Kind == types.VecKind {
		return g.vecMethodCall(x)
	}
	if base := types.Deref(g.info.TypeOf(x.Recv)); base != nil && base.Kind == types.MapKind {
		return g.mapMethodCall(x)
	}
	// `arr.len()` / `slice.len()` / `s.len()` mirror the builtin `len`.
	if x.Name == "len" && len(x.Args) == 0 {
		rt := g.info.TypeOf(x.Recv)
		if base := types.Deref(rt); base != nil {
			if base.Kind == types.Array {
				return strconv.FormatInt(base.Len, 10)
			}
			if base.Kind == types.Str {
				return "strlen(" + g.value(x.Recv) + ")"
			}
			if base.Kind == types.Slice {
				s := g.tmpName()
				return "({ " + ctype(rt) + " " + s + " = " + g.value(x.Recv) + "; " + s + ".len; })"
			}
		}
	}
	// `str::as_bytes()` borrows the C string as a byte slice.
	if x.Name == "as_bytes" && len(x.Args) == 0 {
		if base := types.Deref(g.info.TypeOf(x.Recv)); base != nil && base.Kind == types.Str {
			tm := g.tmpName()
			return "({ const char *" + tm + " = " + g.value(x.Recv) + "; (zx_slice_u8){ (uint8_t *)" + tm + ", strlen(" + tm + ") }; })"
		}
	}
	m := g.info.Resolved[x]
	if m == nil {
		return "0 /* unresolved method */"
	}
	var wants []*types.Type
	if m.Self != nil && len(m.Params) > 0 {
		wants = m.Params[1:]
	} else {
		wants = m.Params
	}
	rt := g.info.TypeOf(x.Recv)
	return g.withArgs(x.Args, wants, g.exprStmtType(x), func(ps []string) string {
		var args []string
		if m.Self != nil {
			isPtr := rt != nil && (rt.Kind == types.Ref || rt.Kind == types.Ptr)
			if m.Self.ByRef {
				switch {
				case isPtr:
					args = append(args, g.value(x.Recv))
				case isLvalue(x.Recv):
					args = append(args, "(&"+g.value(x.Recv)+")")
				default:
					// A temporary receiver: bind it to a local so its address
					// can be taken.
					args = append(args, "(&"+g.materialize(x.Recv)+")")
				}
			} else {
				if isPtr {
					if t := g.info.TypeOf(x.Recv); t != nil && t.Elem != nil && t.Elem.NeedsDrop() {
						args = append(args, "zx_move_"+typeMangle(t.Elem)+"("+g.value(x.Recv)+")")
					} else {
						args = append(args, "(*"+g.value(x.Recv)+")")
					}
				} else {
					args = append(args, g.consume(x.Recv))
				}
			}
		}
		args = append(args, ps...)
		return funcName(m) + "(" + strings.Join(args, ", ") + ")"
	}, m.Variadic)
}

// preludeTagValue emits an `is_ok`/`is_err`/`is_some`/`is_none` call as a
// comparison against the variant's tag. It reads through the receiver, so a
// `&self`-shaped call never moves the value.
func (g *gen) preludeTagValue(x *ast.MethodCallExpr, variant string) string {
	rt := g.info.TypeOf(x.Recv)
	base := types.Deref(rt)
	if base == nil || base.En == nil {
		return "0"
	}
	v, ok := base.En.Variant(variant)
	if !ok {
		return "0"
	}
	if rt != nil && (rt.Kind == types.Ref || rt.Kind == types.Ptr) {
		return "(" + g.value(x.Recv) + "->tag == " + strconv.Itoa(v.Index) + ")"
	}
	recv := g.value(x.Recv)
	if rt != nil && rt.NeedsDrop() && !isLvalue(x.Recv) {
		// The receiver is an owning temporary (`make().is_none()`). Reading
		// its tag borrows it, but it still has to be destroyed afterwards or
		// a `Some(String)` payload leaks.
		tm := g.tmpName()
		res := g.tmpName()
		return "({ " + ctype(rt) + " " + tm + " = " + recv + "; bool " + res + " = (" + tm + ".tag == " + strconv.Itoa(v.Index) + "); zx_drop_" + typeMangle(rt) + "(&" + tm + "); " + res + "; })"
	}
	return "(" + recv + ".tag == " + strconv.Itoa(v.Index) + ")"
}

// stringMethodCall emits a builtin `String` method. Borrowing a place passes its
// address (so `&mut self` methods observe the original); a temporary receiver is
// materialized inside a statement expression.
// stringMethodCName maps a builtin `String` method to its C helper. Only
// `push_int`/`push_uint`/`push_float` differ from the obvious name: they take
// an `i64`/`usize`/`f64` and append its decimal text in place.
var stringMethodCName = map[string]string{
	"push_int":   "zx_string_push_i64",
	"push_uint":  "zx_string_push_u64",
	"push_float": "zx_string_push_f64",
}

func (g *gen) stringMethodCall(x *ast.MethodCallExpr) string {
	fn := "zx_string_" + x.Name
	if cname, ok := stringMethodCName[x.Name]; ok {
		fn = cname
	}

	// Coerce `String` arguments passed to `str` parameters, binding temporaries
	// so their buffers outlive the call.
	wants := sema.StringMethodParams(x.Name)
	variadic := sema.StringMethodVariadic(x.Name)
	var specs, decls, drops []string
	for i, a := range x.Args {
		var want *types.Type
		if i < len(wants) {
			want = wants[i]
		} else if variadic && len(wants) > 0 {
			// An extra argument of a variadic method takes the tail type.
			want = wants[len(wants)-1]
		}
		wantStr := want != nil && want.Kind == types.Str
		t := g.info.TypeOf(a)
		if wantStr && t != nil && t.Kind == types.StringKind {
			if !isLvalue(a) {
				tm := g.tmpName()
				decls = append(decls, "zx_String "+tm+" = "+g.value(a)+";")
				specs = append(specs, "zx_string_as_str(&"+tm+")")
				drops = append(drops, "zx_drop_String(&"+tm+");")
				continue
			}
			specs = append(specs, "zx_string_as_str(&"+g.value(a)+")")
			continue
		}
		if want != nil && want.Kind == types.Ref && want.Elem != nil && want.Elem.Kind == types.Slice {
			specs = append(specs, g.coerce(a, want))
		} else {
			// A `String` method only borrows its arguments; never move one.
			specs = append(specs, g.value(a))
		}
	}
	var restB strings.Builder
	for _, s := range specs {
		restB.WriteString(", ")
		restB.WriteString(s)
	}
	rest := restB.String()

	rt := g.info.TypeOf(x)
	recv := g.info.TypeOf(x.Recv)
	recvIsPtr := recv != nil && (recv.Kind == types.Ref || recv.Kind == types.Ptr)

	var core string
	if variadic && len(specs) > 1 {
		// A variadic `String` method (`push_str`) chains one call per
		// argument: `s.push_str("a", "b")` emits two zx_string_push_str calls.
		// For place-expression and pointer receivers we can pass the address
		// directly (same as the non-variadic path); only non-place receivers
		// need a temporary to avoid re-evaluating a side-effecting expression.
		var recvArg, prologue, epilogue string
		if recvIsPtr {
			recvArg = g.value(x.Recv)
			prologue = ""
			epilogue = ""
		} else if isLvalue(x.Recv) {
			recvArg = "(&" + g.value(x.Recv) + ")"
			prologue = ""
			epilogue = ""
		} else {
			t := g.tmpName()
			recvArg = "(&" + t + ")"
			prologue = "zx_String " + t + " = " + g.value(x.Recv) + "; "
			epilogue = "zx_drop_String(&" + t + "); "
		}
		var calls strings.Builder
		for _, s := range specs {
			calls.WriteString(fn + "(" + recvArg + ", " + s + "); ")
		}
		core = "({ " + prologue + calls.String() + epilogue + "(void)0; })"
	} else {
		switch {
		case recvIsPtr:
			// A `&String` / `*String` receiver is already a pointer to the String.
			core = fn + "(" + g.value(x.Recv) + rest + ")"
		case isLvalue(x.Recv):
			core = fn + "(&" + g.value(x.Recv) + rest + ")"
		default:
			t := g.tmpName()
			call := fn + "(&" + t + rest + ")"
			// Each branch evaluates the receiver once: emitting it also
			// hoists its own temporaries.
			bind := func() string { return "zx_String " + t + " = " + g.value(x.Recv) + "; " }
			switch {
			case rt == nil || rt.Kind == types.Unit || rt.Kind == types.Never:
				core = "({ " + bind() + call + "; zx_drop_String(&" + t + "); (void)0; })"
			case x.Name == "as_str" || x.Name == "as_bytes":
				// The result borrows the temporary's buffer, so the buffer must
				// outlive the enclosing statement. In statement position the
				// receiver is hoisted to a real local whose destructor is
				// registered on the enclosing scope; inside a value-position
				// statement expression (a match/if arm) the local could not
				// outlive it, so the receiver stays bound inside the
				// expression, as before. Print positions are handled in
				// printOne, which binds and drops the temporary directly.
				switch {
				case g.subExpr == 0 && g.borrowOutlives == 0:
					tm := g.materialize(x.Recv)
					core = fn + "(&" + tm + rest + ")"
				case g.subExpr == 0 && g.freeTemps:
					// The result cannot keep the borrow (`return
					// f(make().as_str())` yielding a count): declare the
					// temporary now, fill it where the expression evaluates
					// it and drop it at scope exit.
					tm := g.tmpName()
					g.w.line("zx_String %s = {0};", tm)
					g.registerDrop(tm, g.info.TypeOf(x.Recv))
					core = "({ " + tm + " = " + g.consume(x.Recv) + "; " + fn + "(&" + tm + rest + "); })"
				default:
					core = "({ " + bind() + call + "; })"
				}
			default:
				r := g.tmpName()
				core = "({ " + bind() + ctype(rt) + " " + r + " = " + call + "; zx_drop_String(&" + t + "); " + r + "; })"
			}
		}
	}

	if len(decls) == 0 {
		return core
	}
	var b strings.Builder
	b.WriteString("({ ")
	for _, d := range decls {
		b.WriteString(d + " ")
	}
	if rt == nil || rt.Kind == types.Unit || rt.Kind == types.Never {
		b.WriteString(core + "; ")
		for _, d := range drops {
			b.WriteString(d + " ")
		}
		b.WriteString("(void)0; })")
		return b.String()
	}
	r := g.tmpName()
	b.WriteString(ctype(rt) + " " + r + " = " + core + "; ")
	for _, d := range drops {
		b.WriteString(d + " ")
	}
	b.WriteString(r + "; })")
	return b.String()
}

// structLitValue emits a C compound literal, using designated initializers so
// field order in source does not matter.
func (g *gen) structLitValue(x *ast.StructLitExpr) string {
	if len(x.Path) == 2 {
		if ctor := g.info.Ctors[x]; ctor != nil {
			return g.enumStructValue(ctor, x.Fields)
		}
		return "0 /* unknown variant */"
	}
	if len(x.Path) != 1 {
		return "0 /* invalid struct literal */"
	}
	// A generic struct's literal is an instantiation, so prefer the checked
	// type of the expression over the (field-less) template declaration.
	var st *types.Struct
	if t := g.info.TypeOf(x); t != nil && t.Kind == types.StructKind && t.St != nil {
		st = t.St
	} else if s, ok := g.info.Structs[x.Path[0]]; ok {
		st = s
	}
	if st == nil {
		return "0 /* unknown struct */"
	}
	inits := map[string]ast.Expr{}
	for _, fi := range x.Fields {
		inits[fi.Name] = fi.Val
	}
	if len(st.Fields) == 0 {
		return "((" + typeName(st.Name) + "){ 0 })"
	}
	var parts []string
	for _, f := range st.Fields {
		v, ok := inits[f.Name]
		if !ok {
			continue
		}
		parts = append(parts, fmt.Sprintf(".%s = %s", fieldName(f.Name), g.coerce(v, f.Ty)))
	}
	return "((" + typeName(st.Name) + "){ " + strings.Join(parts, ", ") + " })"
}

// enumStructValue emits a struct-variant construction using designated fields.
func (g *gen) enumStructValue(ctor *sema.Ctor, fields []ast.FieldInit) string {
	en, v := ctor.Enum, ctor.Variant
	tag := strconv.Itoa(v.Index)
	if len(v.Fields) == 0 {
		return "((" + typeName(en.Name) + "){ .tag = " + tag + " })"
	}
	inits := map[string]ast.Expr{}
	for _, fi := range fields {
		inits[fi.Name] = fi.Val
	}
	var parts []string
	for _, f := range v.Fields {
		e, ok := inits[f.Name]
		if !ok {
			continue
		}
		parts = append(parts, "."+fieldName(f.Name)+" = "+g.coerce(e, f.Ty))
	}
	return "((" + typeName(en.Name) + "){ .tag = " + tag +
		", .u.v" + tag + " = { " + strings.Join(parts, ", ") + " } })"
}

// enumConstruct emits a tagged-union value for an enum variant.
func (g *gen) enumConstruct(ctor *sema.Ctor, args []ast.Expr) string {
	en, v := ctor.Enum, ctor.Variant
	tag := strconv.Itoa(v.Index)
	if len(v.Fields) == 0 {
		return "((" + typeName(en.Name) + "){ .tag = " + tag + " })"
	}
	var inits []string
	for i, f := range v.Fields {
		unit := f.Ty == nil || f.Ty.Kind == types.Unit || f.Ty.Kind == types.Never
		s := zeroValue(f.Ty)
		if i < len(args) {
			s = g.coerce(args[i], f.Ty)
		}
		if unit {
			// The union member is a placeholder `char`; a unit payload has no
			// value to copy into it.
			s = "0"
		}
		inits = append(inits, "."+fieldName(f.Name)+" = "+s)
	}
	return "((" + typeName(en.Name) + "){ .tag = " + tag +
		", .u.v" + tag + " = { " + strings.Join(inits, ", ") + " } })"
}

// arrayLitValue emits a compound literal for an array wrapper struct.
func (g *gen) arrayLitValue(x *ast.ArrayLitExpr) string {
	t := g.info.TypeOf(x)
	if t == nil || t.Kind != types.Array {
		return "0 /* invalid array literal */"
	}
	name := arrayTypeName(t)
	if t.Len <= 0 {
		return "((" + name + "){ 0 })"
	}
	if x.Repeat {
		if !t.Elem.NeedsDrop() {
			v := g.value(x.Value)
			parts := make([]string, t.Len)
			for i := range parts {
				parts[i] = v
			}
			return "((" + name + "){ .e = { " + strings.Join(parts, ", ") + " } })"
		}
		// Each slot is a distinct owner, so bind the repeated value once and
		// retain it per slot. Otherwise the array's drop would release the
		// same closure reference N times.
		tm, res := g.tmpName(), g.tmpName()
		parts := make([]string, t.Len)
		for i := range parts {
			parts[i] = "zx_retain_" + typeMangle(t.Elem) + "(&" + tm + ")"
		}
		return "({ " + ctype(t.Elem) + " " + tm + " = " + g.consume(x.Value) + "; " +
			ctype(t) + " " + res + " = ((" + name + "){ .e = { " + strings.Join(parts, ", ") + " } }); " +
			"zx_drop_" + typeMangle(t.Elem) + "(&" + tm + "); " + res + "; })"
	}
	var vals []string
	for _, e := range x.Elems {
		vals = append(vals, g.consume(e))
	}
	return "((" + name + "){ .e = { " + strings.Join(vals, ", ") + " } })"
}

// ownedIndexTemp lowers `expr[i]` where expr is an owning rvalue container.
// The container is bound once, the element is moved out when it owns a
// resource (or copied otherwise), and the container is destroyed before the
// element is yielded: the element and the remaining slots are each freed once.
func (g *gen) ownedIndexTemp(rt, et *types.Type, recv string, acc func(tm string) string) string {
	tm, res := g.tmpName(), g.tmpName()
	elem := acc(tm)
	get := elem
	if et != nil && et.NeedsDrop() {
		get = "zx_move_" + typeMangle(et) + "(&" + elem + ")"
	}
	return "({ " + ctype(rt) + " " + tm + " = " + recv + "; " + ctype(et) + " " + res + " = " + get +
		"; zx_drop_" + typeMangle(rt) + "(&" + tm + "); " + res + "; })"
}

// indexValue emits a bounds-checked array index. A conservative subset of
// checks is elided: when the index is a loop variable whose `for i in 0..hi`
// range is known and the receiver is a fixed-length array of at least `hi`
// elements, or a shared slice whose length is that very bound, the check
// cannot fail and is left out. Everything else is still checked.
func (g *gen) indexValue(x *ast.IndexExpr) string {
	rt := g.info.TypeOf(x.Recv)
	recv := g.value(x.Recv)
	idx := g.value(x.Index)
	if rt != nil && rt.Kind == types.Array {
		inRange := g.indexInRange(x.Index, rt, "")
		g.noteBounds(inRange)
		acc := func(tm string) string {
			if inRange {
				return "(" + tm + ").e[" + idx + "]"
			}
			return "(" + tm + ").e[zx_bounds(" + idx + ", " + strconv.FormatInt(rt.Len, 10) + ")]"
		}
		if rt.NeedsDrop() && !isLvalue(x.Recv) {
			// The array is an owning temporary: move the element out, then
			// destroy the array so the remaining slots are freed once.
			return g.ownedIndexTemp(rt, rt.Elem, recv, acc)
		}
		return acc(recv)
	}
	// Indexing a reference to a fixed array reads through the pointer, so a
	// buffer filled by C is readable (and writable) from Zexi.
	if rt != nil && (rt.Kind == types.Ref || rt.Kind == types.Ptr) && rt.Elem != nil && rt.Elem.Kind == types.Array {
		if g.indexInRange(x.Index, rt, "") {
			g.noteBounds(true)
			return "(" + recv + ")->e[" + idx + "]"
		}
		g.noteBounds(false)
		return "(" + recv + ")->e[zx_bounds(" + idx + ", " + strconv.FormatInt(rt.Elem.Len, 10) + ")]"
	}
	if base := types.Deref(rt); base != nil && base.Kind == types.VecKind {
		g.noteBounds(false)
		vec := g.derefReceiver(recv, x.Recv)
		if rt.NeedsDrop() && !isLvalue(x.Recv) {
			// An owning Vec temporary: same as the array case above.
			return g.ownedIndexTemp(rt, base.Elem, vec, func(tm string) string {
				return tm + ".ptr[zx_bounds((int64_t)(" + idx + "), (int64_t)" + tm + ".len)]"
			})
		}
		return vecIndex("("+vec+")", idx)
	}
	if isSliceLike(rt) {
		if isLvalue(x.Recv) {
			// Keep the element expression an lvalue so `buf[i] = v` and
			// `&buf[i]` work. A place receiver has no side effects, so reading
			// it twice costs nothing observable.
			if g.indexInRange(x.Index, rt, recv) {
				g.noteBounds(true)
				return "(" + recv + ").ptr[" + idx + "]"
			}
			g.noteBounds(false)
			return "(" + recv + ").ptr[zx_bounds(" + idx + ", (int64_t)(" + recv + ").len)]"
		}
		// Bind the slice once: its receiver may have side effects.
		g.noteBounds(false)
		s := g.tmpName()
		return "({ " + ctype(rt) + " " + s + " = " + recv + "; " + s +
			".ptr[zx_bounds(" + idx + ", (int64_t)" + s + ".len)]; })"
	}
	return "(" + recv + ")[" + idx + "]"
}

// noteBounds records one index site for --report-bounds.
func (g *gen) noteBounds(elided bool) {
	if g.opts.Bounds == nil {
		return
	}
	if elided {
		g.opts.Bounds.Elided++
	} else {
		g.opts.Bounds.Checked++
	}
}

// indexInRange reports whether `idx` is a loop variable whose proven range
// covers the fixed array (recvLen > 0) or the shared slice whose C expression
// is recvC. `idx` may be wrapped in integer casts (`i as usize`).
func (g *gen) indexInRange(idx ast.Expr, recvTy *types.Type, recvC string) bool {
	base := idx
	for {
		c, ok := base.(*ast.CastExpr)
		if !ok {
			break
		}
		base = c.X
	}
	id, ok := base.(*ast.IdentExpr)
	if !ok {
		return false
	}
	cvar, ok := g.lookupLocal(id.Name)
	if !ok {
		return false
	}
	for i := len(g.boundsFacts) - 1; i >= 0; i-- {
		f := &g.boundsFacts[i]
		if f.dead || f.cvar != cvar || (f.hi <= 0 && f.sliceC == "") {
			continue
		}
		switch {
		case recvTy != nil && recvTy.Kind == types.Array:
			// A slice-length fact says nothing about this array (the slice
			// may view a different object), so only a constant range counts.
			if f.hi > 0 {
				return f.hi <= recvTy.Len
			}
		case recvTy != nil && (recvTy.Kind == types.Ref || recvTy.Kind == types.Ptr) && recvTy.Elem != nil && recvTy.Elem.Kind == types.Array:
			if f.hi > 0 {
				return f.hi <= recvTy.Elem.Len
			}
		case recvC != "" && f.sliceC != "" && f.sliceC == recvC:
			return true
		}
	}
	return false
}

// pushBoundsFact records the range proven by a `for i in lo..hi` loop. Only
// `lo == 0` is used: a nonzero lower bound would need the index check to stay
// (the fact is about the upper bound alone).
func (g *gen) pushBoundsFact(rng *ast.BinExpr, cvar string) {
	if v, ok := g.constInt(rng.L); !ok || v != 0 {
		return
	}
	f := boundsFact{cvar: cvar}
	if rng.Op == token.KindDotDotEq {
		v, ok := g.constInt(rng.R)
		if !ok || v == maxInt64 {
			return
		}
		f.hi = v + 1
	} else if v, ok := g.constInt(rng.R); ok {
		f.hi = v
	} else if recv, ok := sliceLenArg(rng.R); ok {
		// `for i in 0..s.len()` over a shared slice `s`: the bound is the
		// runtime length, so only the same local place can use it, and only
		// while it is not reassigned (assignValue kills the fact).
		id, ok := recv.(*ast.IdentExpr)
		if !ok {
			return
		}
		t := g.info.TypeOf(recv)
		if t == nil {
			return
		}
		shared := t.Kind == types.Slice ||
			(t.Kind == types.Ref && !t.Mut && t.Elem != nil && t.Elem.Kind == types.Slice)
		if !shared {
			return
		}
		c, ok := g.lookupLocal(id.Name)
		if !ok {
			return
		}
		f.sliceC = c
	} else {
		return
	}
	if f.hi == 0 && f.sliceC == "" {
		return
	}
	g.boundsFacts = append(g.boundsFacts, f)
}

func (g *gen) popBoundsFact() {
	if n := len(g.boundsFacts); n > 0 {
		g.boundsFacts = g.boundsFacts[:n-1]
	}
}

// pushWhileBoundsFact records the range proven by a `while i < s.len()`
// condition: at the top of the body `i` is below the length of `s`, so `s[i]`
// needs no check. It reports whether a fact was pushed, so the caller pops
// only then. The fact dies on the first assignment to `i` or `s`
// (killBoundsFact), which is exactly where the condition stops guaranteeing
// it until the next iteration re-checks it. `s` may be a shared slice (the
// bound is its runtime length) or a fixed array (the bound is its size).
func (g *gen) pushWhileBoundsFact(cond ast.Expr) bool {
	bin, ok := cond.(*ast.BinExpr)
	if !ok || bin.Op != token.KindLt {
		return false
	}
	id, ok := bin.L.(*ast.IdentExpr)
	if !ok {
		return false
	}
	recv, ok := sliceLenArg(bin.R)
	if !ok {
		return false
	}
	rid, ok := recv.(*ast.IdentExpr)
	if !ok {
		return false
	}
	t := g.info.TypeOf(recv)
	if t == nil {
		return false
	}
	cvar, ok := g.lookupLocal(id.Name)
	if !ok {
		return false
	}
	switch {
	case t.Kind == types.Slice ||
		(t.Kind == types.Ref && !t.Mut && t.Elem != nil && t.Elem.Kind == types.Slice):
		// A shared slice: the bound is its runtime length, so only the same
		// local place can use the fact (sliceC), and only while it is not
		// reassigned (killBoundsFact).
		c, ok := g.lookupLocal(rid.Name)
		if !ok {
			return false
		}
		g.boundsFacts = append(g.boundsFacts, boundsFact{cvar: cvar, sliceC: c})
		return true
	case t.Kind == types.Array:
		// A fixed array: the bound is its compile-time size.
		g.boundsFacts = append(g.boundsFacts, boundsFact{cvar: cvar, hi: t.Len})
		return true
	case t.Kind == types.Ref && t.Elem != nil && t.Elem.Kind == types.Array:
		g.boundsFacts = append(g.boundsFacts, boundsFact{cvar: cvar, hi: t.Elem.Len})
		return true
	}
	return false
}

// killBoundsFact invalidates any fact that mentions `lhs` after it is assigned
// (or borrowed exclusively), so a reassigned loop variable or slice never
// keeps a stale range.
func (g *gen) killBoundsFact(lhs ast.Expr) {
	id, ok := lhs.(*ast.IdentExpr)
	if !ok {
		return
	}
	c, ok := g.lookupLocal(id.Name)
	if !ok {
		return
	}
	for i := range g.boundsFacts {
		f := &g.boundsFacts[i]
		if f.cvar == c || (f.sliceC != "" && f.sliceC == c) {
			f.dead = true
		}
	}
}

// sliceLenArg returns the receiver of a length expression: `x.len()` or
// `len(x)`.
func sliceLenArg(e ast.Expr) (ast.Expr, bool) {
	if m, ok := e.(*ast.MethodCallExpr); ok && m.Name == "len" && len(m.Args) == 0 {
		return m.Recv, true
	}
	if c, ok := e.(*ast.CallExpr); ok {
		if id, ok := c.Callee.(*ast.IdentExpr); ok && id.Name == "len" && len(c.Args) == 1 {
			return c.Args[0], true
		}
	}
	return nil, false
}

// sliceValue emits a Python-style slice `s[lo:hi]` as an owning String.
func (g *gen) sliceValue(x *ast.SliceExpr) string {
	recv := g.value(x.Recv)
	rt := g.info.TypeOf(x.Recv)
	low := "0"
	if x.Low != nil {
		low = g.value(x.Low)
	}
	high := ""
	if x.High != nil {
		high = g.value(x.High)
	}
	if rt != nil && rt.Kind == types.StringKind {
		if isLvalue(x.Recv) {
			p := g.tmpName()
			r := g.tmpName()
			expr := "({ const char *" + p + " = zx_string_as_str(&(" + recv + ")); "
			if high != "" {
				expr += "zx_String " + r + " = zx_string_slice(" + p + ", " + low + ", " + high + "); "
			} else {
				expr += "zx_String " + r + " = zx_string_slice(" + p + ", " + low + ", strlen(" + p + ")); "
			}
			expr += r + "; })"
			return expr
		}
		tm := g.tmpName()
		p := g.tmpName()
		r := g.tmpName()
		expr := "({ zx_String " + tm + " = " + recv + "; const char *" + p + " = zx_string_as_str(&" + tm + "); "
		if high != "" {
			expr += "zx_String " + r + " = zx_string_slice(" + p + ", " + low + ", " + high + "); "
		} else {
			expr += "zx_String " + r + " = zx_string_slice(" + p + ", " + low + ", strlen(" + p + ")); "
		}
		expr += "zx_drop_String(&" + tm + "); " + r + "; })"
		return expr
	}
	// str (const char *)
	if isLvalue(x.Recv) {
		if high != "" {
			return "zx_string_slice(" + recv + ", " + low + ", " + high + ")"
		}
		return "zx_string_slice(" + recv + ", " + low + ", strlen(" + recv + "))"
	}
	tm := g.tmpName()
	if high != "" {
		return "({ const char *" + tm + " = " + recv + "; zx_string_slice(" + tm + ", " + low + ", " + high + "); })"
	}
	return "({ const char *" + tm + " = " + recv + "; zx_string_slice(" + tm + ", " + low + ", strlen(" + tm + ")); })"
}

// sliceRangeValue lowers `xs[lo..hi]` / `xs[lo:hi]` on an array or a slice to a
// borrowed `[T]` view without copying elements.
func (g *gen) sliceRangeValue(x *ast.SliceExpr) string {
	recv := g.value(x.Recv)
	rt := g.info.TypeOf(x.Recv)
	base := rt
	if base != nil && base.Kind == types.Ref && base.Elem != nil {
		base = base.Elem
	}
	var elem *types.Type
	if base != nil && base.Kind == types.Array {
		elem = base.Elem
	} else if isSliceLike(rt) {
		elem = types.SliceElem(rt)
	}
	if elem == nil {
		return "0"
	}
	name := sliceTypeName(&types.Type{Kind: types.Slice, Elem: elem})
	lo := "0"
	if x.Low != nil {
		lo = g.value(x.Low)
	}
	hi := ""
	if x.High != nil {
		hi = g.value(x.High)
	}
	slot := g.tmpName()
	l := g.tmpName()
	h := g.tmpName()
	var b strings.Builder
	b.WriteString("({ ")
	var n string
	if base.Kind == types.Array {
		n = strconv.FormatInt(base.Len, 10)
		if rt.Kind == types.Ref {
			// `r[lo..hi]` where `r: &[T; N]`: the receiver is already a pointer
			// to the array wrapper.
			b.WriteString(ctype(elem) + " *" + slot + " = (" + recv + ")->e; ")
		} else if isLvalue(x.Recv) {
			b.WriteString(ctype(elem) + " *" + slot + " = (" + recv + ").e; ")
		} else {
			// Bind the array value so its elements outlive the view. A
			// temporary array's buffer ends with the enclosing statement, which
			// is exactly the M0 borrow rule for every other temporary.
			b.WriteString(ctype(&types.Type{Kind: types.Array, Elem: elem, Len: base.Len}) + " " + slot + "arr = " + recv + "; ")
			b.WriteString(ctype(elem) + " *" + slot + " = " + slot + "arr.e; ")
		}
	} else {
		n = "(int64_t)" + slot + ".len"
		b.WriteString(ctype(rt) + " " + slot + " = " + recv + "; ")
	}
	b.WriteString("int64_t " + l + " = (int64_t)(" + lo + "); ")
	if hi != "" {
		b.WriteString("int64_t " + h + " = (int64_t)(" + hi + "); ")
	} else {
		b.WriteString("int64_t " + h + " = " + n + "; ")
	}
	b.WriteString("zx_slice_check(&" + l + ", &" + h + ", " + n + "); ")
	if base.Kind == types.Array {
		b.WriteString("(" + name + "){ " + slot + " + " + l + ", (size_t)(" + h + " - " + l + ") }; })")
	} else {
		b.WriteString("(" + name + "){ " + slot + ".ptr + " + l + ", (size_t)(" + h + " - " + l + ") }; })")
	}
	return b.String()
}

// cstrValue emits the C-bridge builtin `cstr(x)`: a borrowed `*u8`
// pointing at NUL-terminated text. A `str` already is a C string; a
// `String` place lends its buffer. A computed `String` temporary is
// materialized and intentionally not dropped — its buffer must outlive
// the pointer, mirroring how C code treats such hand-offs (bind the
// String to a variable first if that is not acceptable).
func (g *gen) cstrValue(x *ast.CallExpr) string {
	if len(x.Args) != 1 {
		return "0"
	}
	arg := x.Args[0]
	t := g.info.TypeOf(arg)
	if t != nil && t.Kind == types.StringKind {
		if isLvalue(arg) {
			return "((uint8_t *)zx_string_as_str(&(" + g.value(arg) + ")))"
		}
		tm := g.tmpName()
		if g.inCallArgs > 0 {
			// A computed String in a call argument: bind it in the call's
			// prelude and free it in its postlude, so the C callee sees a valid
			// buffer and nothing leaks. Freeing it inside this expression would
			// run before the call (GCC destroys statement-expression
			// temporaries at the end of the expression — ASAN caught exactly
			// that), and not freeing it leaks the String.
			g.argPre = append(g.argPre, "zx_String "+tm+" = "+g.value(arg)+";")
			g.argPost = append(g.argPost, "zx_drop_String(&"+tm+");")
			return "((uint8_t *)zx_string_as_str(&" + tm + "))"
		}
		// Not a call argument (`let p = cstr(some_temp);`): nothing here knows
		// how long the pointer must stay valid, so the buffer is deliberately
		// left allocated rather than dangling.
		return "({ zx_String " + tm + " = " + g.value(arg) +
			"; (uint8_t *)zx_string_as_str(&" + tm + "); })"
	}
	return "((uint8_t *)(" + g.value(arg) + "))"
}

// lenValue emits the builtin `len(x)`.
func (g *gen) lenValue(x *ast.CallExpr) string {
	if len(x.Args) != 1 {
		return "0"
	}
	t := g.info.TypeOf(x.Args[0])
	switch {
	case t != nil && t.Kind == types.Array:
		return strconv.FormatInt(t.Len, 10)
	case isSliceLike(t):
		s := g.tmpName()
		return "({ " + ctype(t) + " " + s + " = " + g.value(x.Args[0]) + "; " + s + ".len; })"
	case t != nil && t.Kind == types.Str:
		return "strlen(" + g.value(x.Args[0]) + ")"
	case t != nil && t.Kind == types.VecKind:
		return g.vecLenValue(x)
	case t != nil && t.Kind == types.StringKind:
		if isLvalue(x.Args[0]) {
			return "zx_string_len(&" + g.value(x.Args[0]) + ")"
		}
		tm := g.tmpName()
		return "({ zx_String " + tm + " = " + g.value(x.Args[0]) +
			"; size_t zx_n = zx_string_len(&" + tm + "); zx_drop_String(&" + tm + "); zx_n; })"
	}
	if base := types.Deref(t); base != nil && base.Kind == types.VecKind {
		return g.vecLenValue(x)
	}
	return "0"
}

// matchValue emits a `match` in expression position as a statement expression.
func (g *gen) matchValue(x *ast.MatchExpr) string {
	t := g.info.TypeOf(x)
	sub := &writer{indent: g.w.indent + 1}
	save := g.w
	g.w = sub
	g.subExpr++
	g.pushScope()
	// The match block owns a drop frame from the start: a temporary the
	// scrutinee borrows from (`match f(make().as_str()) { .. }`, which is also
	// how `?` is lowered) is hoisted into this block, so its destructor has to
	// run here too rather than outside the block, where the variable it names
	// is out of scope.
	g.openDropFrame()
	saveSub := g.subExpr
	g.subExpr = 0
	st, m, sep, owned := g.bindMatchScrutinee(x.Scrutinee, sub)
	g.subExpr = saveSub
	if owned {
		// Registered after the scrutinee's own temporaries, so the moved value
		// is released before the buffer it may point into.
		g.registerDrop(m, st)
	}
	result := ""
	if t != nil && t.Kind != types.Unit && t.Kind != types.Never {
		result = g.tmpName()
		// Initialize so a switch over a tag the C compiler cannot prove
		// exhaustive does not look like a read of an uninitialized value.
		sub.line("%s %s = %s;", ctype(t), result, zeroValue(t))
	}
	g.emitMatchArms(x, st, m, sep, result, sub)
	g.closeDropFrame()
	if result != "" {
		sub.line("%s;", result)
	}
	g.popScope()
	g.subExpr--
	g.w = save
	return "({ " + sub.b.String() + " })"
}

// exprDiverges reports whether evaluating e always leaves the current function
// or loop (its type is `never`), so a match arm cannot assign a result.
func (g *gen) exprDiverges(e ast.Expr) bool {
	t := g.info.TypeOf(e)
	return t != nil && t.Kind == types.Never
}

// matchHasGuard reports whether any arm of the match carries a guard.
func matchHasGuard(x *ast.MatchExpr) bool {
	for _, a := range x.Arms {
		if a.Guard != nil {
			return true
		}
	}
	return false
}

// matchScrutineePlan decides how a match reads its scrutinee and returns the
// element type the arms see, the initialization of the `m` binding, the
// separator used to reach its members, and whether the match owns the value.
//
// A by-value match consumes its scrutinee: the whole value moves into a local
// `m`, payloads move into the bindings, and the remaining value is dropped
// once at the match end (sep ".").
//
// A match reached through a borrow never copies the scrutinee. Instead `m`
// is a pointer to the borrowed referent, and `ref` bindings borrow its fields
// in place — an owning payload stays owned by the lender (sep "->"). When the
// scrutinee expression is not an addressable place (a slice element reached
// through a call, for instance) a discarded local is materialized for `m` to
// point at; reads still observe the borrowed buffer.
func (g *gen) matchScrutineePlan(scrutinee ast.Expr, w *writer) (*types.Type, string, string, bool) {
	orig := g.info.TypeOf(scrutinee)
	if !g.info.PlaceThroughBorrow(scrutinee) {
		// A by-value match consumes its scrutinee: owned payloads are moved
		// into the bindings, and the remaining value is dropped once at the
		// match end.
		st := orig
		if st != nil && st.NeedsDrop() {
			return st, g.consume(scrutinee), ".", true
		}
		return st, g.value(scrutinee), ".", false
	}
	// Lowered once: lowering also hoists any temporaries of the scrutinee.
	scrutVal := g.value(scrutinee)
	st := types.Deref(orig)
	if orig != nil && (orig.Kind == types.Ref || orig.Kind == types.Ptr) {
		// `&(*e)` is always an lvalue, even when `e` is a temporary.
		return st, "&(*(" + scrutVal + "))", "->", false
	}
	if isLvalue(scrutinee) {
		return st, "&(" + scrutVal + ")", "->", false
	}
	// An rvalue reached through a borrow: bind the element value to a local
	// that outlives the match and point `m` at it. The local is not dropped
	// (the lender owns the buffer), which is exactly how the old copy-based
	// lowering treated the scrutinee — but now `ref` bindings into it stay
	// valid for the whole match.
	tmp := g.tmpName()
	w.line("%s %s = %s;", ctype(st), tmp, scrutVal)
	return st, "&" + tmp, "->", false
}

// emitMatchArms lowers the arms. A `switch` is used when no arm has a guard
// or a complex (or/range) pattern; those need fall-through on guard failure
// or tests a C `switch` cannot express, so they are lowered to an if-chain
// inside a `do { } while (0)`.
func (g *gen) emitMatchArms(x *ast.MatchExpr, st *types.Type, m, sep, result string, w *writer) {
	// String matches also take the guarded path: they test with strcmp,
	// which a C `switch` cannot express.
	if matchHasGuard(x) || matchHasComplexPat(x) || (st != nil && st.Kind == types.Str) {
		g.emitGuardedArms(x, st, m, sep, result, w)
		return
	}
	g.emitSwitch(x, st, m, sep, result, w)
}

// matchHasComplexPat reports whether any arm uses an or-pattern or a range
// pattern, which a C `switch` cannot express directly.
func matchHasComplexPat(x *ast.MatchExpr) bool {
	for _, a := range x.Arms {
		switch a.Pat.(type) {
		case *ast.OrPat, *ast.RangePat:
			return true
		}
	}
	return false
}

// patCond renders the C test for a pattern against disc (the scrutinee value,
// or its `.tag` for enums), or "" when the pattern always matches.
func (g *gen) patCond(p ast.Pattern, disc string, st *types.Type) string {
	isEnum := st != nil && st.Kind == types.EnumKind
	switch pt := p.(type) {
	case *ast.WildcardPat, *ast.BindPat:
		return ""
	case *ast.PathPat:
		if v := g.info.PatVariant[pt]; v != nil && isEnum {
			return disc + " == " + strconv.Itoa(v.Index)
		}
		return ""
	case *ast.LitPat:
		if st != nil && st.Kind == types.Str {
			return "strcmp(" + disc + ", " + strPatLabel(pt) + ") == 0"
		}
		return disc + " == " + litPatLabel(pt)
	case *ast.OrPat:
		var parts []string
		for _, alt := range pt.Alts {
			c := g.patCond(alt, disc, st)
			if c == "" {
				return "" // a catch-all alternative matches everything
			}
			parts = append(parts, "("+c+")")
		}
		return strings.Join(parts, " || ")
	case *ast.RangePat:
		op := "<"
		if pt.Inclusive {
			op = "<="
		}
		return disc + " >= " + litPatLabel(pt.Lo) + " && " + disc + " " + op + " " + litPatLabel(pt.Hi)
	}
	return ""
}

// emitGuardedArms emits one block per arm. When an arm's pattern matches but its
// guard fails, control simply falls through to the next arm; when it matches and
// the guard holds, the body runs and `break` leaves the enclosing do-while(0).
func (g *gen) emitGuardedArms(x *ast.MatchExpr, st *types.Type, m, sep, result string, w *writer) {
	isEnum := st != nil && st.Kind == types.EnumKind
	disc := m
	if sep == "->" {
		// A borrowed match holds a pointer to the scrutinee: read through it.
		disc = "(*" + m + ")"
	}
	if isEnum {
		disc = m + sep + "tag"
	}
	w.line("do {")
	w.indent++
	for _, arm := range x.Arms {
		cond := g.patCond(arm.Pat, disc, st)
		w.line("{")
		w.indent++
		if cond != "" {
			w.line("if (%s) {", cond)
			w.indent++
		}
		g.pushScope()
		g.openDropFrame()
		armFrame := g.dropFrames[len(g.dropFrames)-1]
		g.pendingMoves = nil
		g.bindArm(w, arm.Pat, st, m, sep, isEnum, arm.Guard != nil)
		pend := g.pendingMoves
		g.pendingMoves = nil
		g.trapDepth++
		if arm.Guard != nil {
			w.line("if (%s) {", g.condValue(arm.Guard))
			w.indent++
		}
		// The guard passed: take ownership of any payloads copied for it.
		for _, pm := range pend {
			w.line("%s = zx_move_%s(&(%s));", pm.name, typeMangle(pm.ty), pm.expr)
			g.registerDrop(pm.name, pm.ty)
		}
		if result != "" && !g.exprDiverges(arm.Body) {
			// The arm's temporaries belong to the arm block, so they are freed
			// on the way out of it (right below) instead of leaking.
			saveW := g.w
			g.w = w
			v := g.scopedValue(arm.Body, g.info.TypeOf(arm.Body))
			g.w = saveW
			w.line("%s = %s;", result, v)
		} else {
			save := g.w
			g.w = w
			g.stmtExpr(arm.Body)
			g.w = save
		}
		// On success the arm's payload bindings are released before `break`;
		// when a guard fails they are released on the fall-through path below.
		g.emitFrameExit(armFrame)
		w.line("break;")
		if arm.Guard != nil {
			w.indent--
			w.line("}")
		}
		g.dropFrames = g.dropFrames[:len(g.dropFrames)-1]
		g.trapDepth--
		g.popScope()
		if cond != "" {
			w.indent--
			w.line("}")
		}
		w.indent--
		w.line("}")
	}
	w.indent--
	w.line("} while (0);")
}

// matchStmt emits a `match` in statement position.
func (g *gen) matchStmt(x *ast.MatchExpr) {
	g.pushScope()
	st, m, sep, owned := g.bindMatchScrutinee(x.Scrutinee, g.w)
	if owned {
		g.openDropFrame()
		g.registerDrop(m, st)
	}
	g.emitMatchArms(x, st, m, sep, "", g.w)
	if owned {
		g.closeDropFrame()
	}
	g.popScope()
}

// bindMatchScrutinee emits the match's scrutinee local and reports how the arms
// read it. A by-value match holds the consumed value (sep "."); a borrowed one
// holds a pointer to the referent (sep "->"). Both match forms share this
// declaration so they cannot lower the same scrutinee differently.
func (g *gen) bindMatchScrutinee(scrutinee ast.Expr, w *writer) (*types.Type, string, string, bool) {
	st, scrut, sep, owned := g.matchScrutineePlan(scrutinee, w)
	m := g.tmpName()
	if sep == "." {
		w.line("%s %s = %s;", ctype(st), m, scrut)
	} else {
		w.line("%s %s = %s;", ctype(&types.Type{Kind: types.Ref, Elem: st}), m, scrut)
	}
	return st, m, sep, owned
}

// emitSwitch lowers match arms to a C switch over the tag (enums) or the value
// (integers). Arm bodies are wrapped in braces so their bindings are scoped.
func (g *gen) emitSwitch(x *ast.MatchExpr, st *types.Type, m, sep, result string, w *writer) {
	isEnum := st != nil && st.Kind == types.EnumKind
	disc := m
	if sep == "->" {
		disc = "(*" + m + ")"
	}
	if isEnum {
		disc = m + sep + "tag"
	}
	w.line("switch (%s) {", disc)
	w.indent++
	for _, arm := range x.Arms {
		label, isDefault := g.armLabel(arm.Pat, isEnum)
		if isDefault {
			w.line("default: {")
		} else {
			w.line("case %s: {", label)
		}
		w.indent++
		g.pushScope()
		g.openDropFrame()
		g.bindArm(w, arm.Pat, st, m, sep, isEnum, false)
		g.trapDepth++
		if result != "" && !g.exprDiverges(arm.Body) {
			// The arm's own temporaries are freed by its drop frame, so they
			// are hoisted into the arm block rather than leaking inside the
			// expression.
			save := g.w
			g.w = w
			v := g.scopedValue(arm.Body, g.info.TypeOf(arm.Body))
			g.w = save
			w.line("%s = %s;", result, v)
		} else {
			save := g.w
			g.w = w
			g.stmtExpr(arm.Body)
			g.w = save
		}
		g.closeDropFrame()
		g.trapDepth--
		g.popScope()
		w.line("break;")
		w.indent--
		w.line("}")
	}
	w.indent--
	w.line("}")
}

// armLabel returns the C case label for a match arm, and whether it is the
// default arm.
func (g *gen) armLabel(p ast.Pattern, isEnum bool) (string, bool) {
	switch pt := p.(type) {
	case *ast.WildcardPat, *ast.BindPat:
		return "", true
	case *ast.PathPat:
		if v := g.info.PatVariant[pt]; v != nil && isEnum {
			return strconv.Itoa(v.Index), false
		}
		return "", true
	case *ast.LitPat:
		return litPatLabel(pt), false
	}
	return "", true
}

// bindArm declares the variables a pattern introduces, hoisting payload fields
// out of the tagged union into locals. sep is "." when the match owns the
// scrutinee value (m is the value itself) and "->" when the match borrows it
// (m is a pointer to the referent).
func (g *gen) bindArm(w *writer, p ast.Pattern, st *types.Type, m, sep string, isEnum, deferMove bool) {
	switch pt := p.(type) {
	case *ast.BindPat:
		if pt.Name == "_" {
			return
		}
		name := g.bind(pt.Name)
		if pt.Ref {
			place := m
			if sep == "->" {
				// `&(*m)` is `m`: a pointer to the referent, which is what a
				// `ref` binding wants, and it stays an lvalue even when it
				// was produced by a temporary.
				place = "*" + m
			}
			g.bindRef(w, pt, st, place, name)
			return
		}
		if st != nil && st.NeedsDrop() {
			if deferMove {
				// A guard may fail, so bind a shallow copy for it; ownership
				// transfers only once the guard has passed.
				w.line("%s %s = %s;", ctype(st), name, m)
				g.pendingMoves = append(g.pendingMoves, pendingMove{name: name, ty: st, expr: m})
			} else if sep == "->" {
				// A borrowed match cannot move the value out: sema rejected
				// this shape, so this binding is only reachable as an
				// unreachable-in-practice path; bind a shallow copy as the
				// old lowering did.
				w.line("%s %s = *%s;", ctype(st), name, m)
			} else {
				// The whole (consumed) scrutinee moves into the binding, so
				// the match-level destructor is left empty.
				w.line("%s %s = zx_move_%s(&%s);", ctype(st), name, typeMangle(st), m)
				g.registerDrop(name, st)
			}
			return
		}
		if sep == "->" {
			w.line("%s %s = *%s;", ctype(st), name, m)
		} else {
			w.line("%s %s = %s;", ctype(st), name, m)
		}
	case *ast.PathPat:
		v := g.info.PatVariant[pt]
		if v == nil || !isEnum || len(v.Fields) == 0 {
			return
		}
		base := m + sep + "u.v" + strconv.Itoa(v.Index)
		for i, sub := range pt.Sub {
			if i >= len(v.Fields) {
				break
			}
			f := v.Fields[i]
			g.bindPatTo(w, sub, base+"."+fieldName(f.Name), f.Ty, deferMove)
		}
		for _, fp := range pt.Fields {
			f, ok := variantFieldOf(v, fp.Name)
			if !ok {
				continue
			}
			sub := fp.Pat
			if sub == nil {
				sub = &ast.BindPat{Name: fp.Name}
			}
			g.bindPatTo(w, sub, base+"."+fieldName(f.Name), f.Ty, deferMove)
		}
	}
}

// bindPatTo recursively declares bindings for a sub-pattern.
func (g *gen) bindPatTo(w *writer, p ast.Pattern, cExpr string, ty *types.Type, deferMove bool) {
	switch pt := p.(type) {
	case *ast.BindPat:
		if pt.Name == "_" {
			return
		}
		name := g.bind(pt.Name)
		if pt.Ref {
			g.bindRef(w, pt, ty, cExpr, name)
			return
		}
		if ctype(ty) == "void" {
			// A unit payload (`Ok(u)` on a `Result<(), E>`) has no value in C;
			// the union stores it as a `char`, so bind that.
			w.line("char %s = %s;", name, cExpr)
			w.line("(void)%s;", name)
			return
		}
		if ty != nil && ty.NeedsDrop() {
			if deferMove {
				w.line("%s %s = %s;", ctype(ty), name, cExpr)
				g.pendingMoves = append(g.pendingMoves, pendingMove{name: name, ty: ty, expr: cExpr})
			} else {
				// Move the payload out of the consumed scrutinee so the match
				// destructor cannot free it a second time.
				w.line("%s %s = zx_move_%s(&(%s));", ctype(ty), name, typeMangle(ty), cExpr)
				g.registerDrop(name, ty)
			}
			return
		}
		w.line("%s %s = %s;", ctype(ty), name, cExpr)
	case *ast.PathPat:
		v := g.info.PatVariant[pt]
		if v == nil || ty == nil || ty.Kind != types.EnumKind || len(v.Fields) == 0 {
			return
		}
		base := cExpr + ".u.v" + strconv.Itoa(v.Index)
		for i, sub := range pt.Sub {
			if i >= len(v.Fields) {
				break
			}
			f := v.Fields[i]
			g.bindPatTo(w, sub, base+"."+fieldName(f.Name), f.Ty, deferMove)
		}
		for _, fp := range pt.Fields {
			f, ok := variantFieldOf(v, fp.Name)
			if !ok {
				continue
			}
			sub := fp.Pat
			if sub == nil {
				sub = &ast.BindPat{Name: fp.Name}
			}
			g.bindPatTo(w, sub, base+"."+fieldName(f.Name), f.Ty, deferMove)
		}
	}
}

// bindRef declares a `ref`/`ref mut` binding: the variable borrows the place
// the value lives in rather than copying or moving it. `place` must denote an
// lvalue derived from the match's `m` (a field path, or `m`/`*m` itself for a
// whole-value binding). The binding is never registered for a drop.
func (g *gen) bindRef(w *writer, pt *ast.BindPat, elem *types.Type, place, name string) {
	if elem == nil {
		return
	}
	if elem.Kind == types.Slice {
		// A slice is a two-word Copy view: borrowing it is a copy of the
		// view, which is exactly what a borrow would read.
		w.line("%s %s = %s;", ctype(elem), name, place)
		return
	}
	rt := types.RefTo(elem, pt.RefMut)
	w.line("%s %s = &(%s);", ctype(rt), name, place)
}

func variantFieldOf(v *types.Variant, name string) (*types.Field, bool) {
	for i := range v.Fields {
		if v.Fields[i].Name == name {
			return &v.Fields[i], true
		}
	}
	return nil, false
}

// litPatLabel renders a literal pattern as a C case label.
func litPatLabel(p *ast.LitPat) string {
	switch p.Kind {
	case token.KindInteger:
		return strings.ReplaceAll(p.Text, "_", "")
	case token.KindTrue:
		return "1"
	case token.KindFalse:
		return "0"
	case token.KindChar, token.KindByteChar:
		return strconv.FormatInt(int64(sema.DecodeCharRune(p.Text)), 10)
	}
	return "0"
}

// strPatLabel renders a string literal pattern as a C string literal.
func strPatLabel(p *ast.LitPat) string {
	if p.Kind == token.KindRawString {
		return cString(p.Text)
	}
	decoded, ok := sema.DecodeString(p.Text)
	if !ok {
		decoded = p.Text
	}
	return cString(decoded)
}

// intMinMacro maps a bare magnitude that is exactly the minimum of a signed
// type to the matching <stdint.h> macro. Writing the positive magnitude in C
// would either overflow a signed type or be silently treated as unsigned.
func intMinMacro(text string) (string, bool) {
	switch strings.ReplaceAll(text, "_", "") {
	case "9223372036854775808":
		return "INT64_MIN", true
	case "2147483648":
		return "INT32_MIN", true
	case "32768":
		return "INT16_MIN", true
	case "128":
		return "INT8_MIN", true
	}
	return "", false
}

func (g *gen) literal(x *ast.LiteralExpr) string {
	switch x.Kind {
	case token.KindInteger:
		s := strings.ReplaceAll(x.Text, "_", "")
		// C has no `0o` prefix, and `0b` is only a GNU extension: emit those
		// forms in decimal.
		if len(s) > 2 && s[0] == '0' {
			if v, err := strconv.ParseUint(s[2:], 8, 64); err == nil && (s[1] == 'o' || s[1] == 'O') {
				s = strconv.FormatUint(v, 10)
			} else if v, err := strconv.ParseUint(s[2:], 2, 64); err == nil && (s[1] == 'b' || s[1] == 'B') {
				s = strconv.FormatUint(v, 10)
			}
		}
		if t := g.info.TypeOf(x); t != nil && t.Kind.IsFloat() {
			if t.Kind == types.F32 {
				return s + ".0f"
			}
			return s + ".0"
		}
		return s
	case token.KindFloat:
		s := strings.ReplaceAll(x.Text, "_", "")
		if !strings.ContainsAny(s, ".eE") {
			s += ".0"
		}
		return s
	case token.KindString:
		decoded, ok := sema.DecodeString(x.Text)
		if !ok {
			decoded = x.Text
		}
		return cString(decoded)
	case token.KindRawString:
		// Raw strings are literal text: backslashes are not escapes.
		return cString(x.Text)
	case token.KindChar:
		r := sema.DecodeCharRune(x.Text)
		return "(uint32_t)" + strconv.FormatInt(int64(r), 10)
	case token.KindByteChar:
		r := sema.DecodeCharRune(x.Text)
		return "(uint8_t)" + strconv.FormatInt(int64(r), 10)
	case token.KindTrue:
		return "true"
	case token.KindFalse:
		return "false"
	}
	return "0"
}

// interpStrValue lowers `f"...{expr}..."` to a GNU statement expression
// that builds a fresh `String` part by part. Interpolated values are only
// read, never moved: a `String` place is borrowed through its `str` view,
// and a computed `String` is dropped after its text is copied out.
func (g *gen) interpStrValue(x *ast.InterpStrExpr) string {
	s := g.tmpName()
	var b strings.Builder
	b.WriteString("({ zx_String " + s + " = zx_string_new();")
	for _, part := range x.Parts {
		// Literal chunks are always string literals; an interpolated
		// literal (`{3.5}`, `{true}`) goes through the typed switch.
		if lit, ok := part.(*ast.LiteralExpr); ok && lit.Kind == token.KindString {
			b.WriteString(" zx_string_push_str(&" + s + ", " + g.literal(lit) + ");")
			continue
		}
		t := g.info.TypeOf(part)
		v := g.value(part)
		// A borrow is printed through the value behind it, exactly as
		// `println(r)` does: `&String` reads its `str` view, `&T` is
		// dereferenced. Interpolation never moves, so this is sound.
		nrefs := 0
		for t != nil && t.Kind == types.Ref && t.Elem != nil {
			t = t.Elem
			nrefs++
		}
		if nrefs > 0 {
			// `*` n times is the value; for `&String` the pointer itself is
			// already what `zx_string_as_str` wants.
			deref := strings.Repeat("*", nrefs)
			inner := strings.Repeat("*", nrefs-1) + v
			switch {
			case t == nil || t.Kind == types.Invalid:
				// Already diagnosed by the checker.
			case t.Kind == types.StringKind:
				b.WriteString(" zx_string_push_str(&" + s + ", zx_string_as_str(" + inner + "));")
			case t.Kind == types.Str:
				b.WriteString(" zx_string_push_str(&" + s + ", " + deref + v + ");")
			case t.Kind.IsInt() && t.Kind.IsSigned():
				b.WriteString(" zx_string_push_i64(&" + s + ", (int64_t)(" + deref + v + "));")
			case t.Kind.IsInt():
				b.WriteString(" zx_string_push_u64(&" + s + ", (uint64_t)(" + deref + v + "));")
			case t.Kind.IsFloat():
				b.WriteString(" zx_string_push_f64(&" + s + ", (double)(" + deref + v + "));")
			case t.Kind == types.Bool:
				b.WriteString(" zx_string_push_str(&" + s + ", (" + deref + v + ") ? \"true\" : \"false\");")
			case t.Kind == types.Char:
				b.WriteString(" zx_string_push(&" + s + ", (uint32_t)(" + deref + v + "));")
			}
			continue
		}
		switch {
		case t == nil || t.Kind == types.Invalid:
			// Already diagnosed by the checker.
		case t.Kind == types.Str:
			b.WriteString(" zx_string_push_str(&" + s + ", " + v + ");")
		case t.Kind == types.StringKind:
			if isLvalue(part) {
				b.WriteString(" zx_string_push_str(&" + s + ", zx_string_as_str(&(" + v + ")));")
			} else {
				tm := g.tmpName()
				b.WriteString(" { zx_String " + tm + " = " + v + "; zx_string_push_str(&" + s + ", zx_string_as_str(&" + tm + ")); zx_drop_String(&" + tm + "); }")
			}
		case t.Kind.IsInt() && t.Kind.IsSigned():
			b.WriteString(" zx_string_push_i64(&" + s + ", (int64_t)(" + v + "));")
		case t.Kind.IsInt():
			b.WriteString(" zx_string_push_u64(&" + s + ", (uint64_t)(" + v + "));")
		case t.Kind.IsFloat():
			b.WriteString(" zx_string_push_f64(&" + s + ", (double)(" + v + "));")
		case t.Kind == types.Bool:
			b.WriteString(" zx_string_push_str(&" + s + ", (" + v + ") ? \"true\" : \"false\");")
		case t.Kind == types.Char:
			b.WriteString(" zx_string_push(&" + s + ", (uint32_t)(" + v + "));")
		}
	}
	b.WriteString(" " + s + "; })")
	return b.String()
}

// --- naming ---------------------------------------------------------------

// cParams names a C body's parameters. Unlike generated locals they are not
// mangled: the body refers to them by the names the source uses, and the checker
// has already rejected anything that is not a plain C identifier.

// funcName mangles a Zexi function name into C. `main` and `extern` functions
// keep their names (the latter must, to match the C ABI); every other function
// is prefixed to avoid clashing with libc. Methods are prefixed with their
// struct name.
func funcName(fn *sema.Fn) string {
	if fn.Recv != nil {
		return "zx_" + safeIdent(fn.Recv.String()) + "_" + safeIdent(fn.Name)
	}
	if fn.Name == "main" || fn.Extern || fn.NoMangle {
		// `main`, `extern "C"` functions, and `#[no_mangle]`/`#[export]`
		// functions keep their exact Zexi name as the C symbol.
		return fn.Name
	}
	return "zx_" + safeIdent(fn.Name)
}

// typeName is the C name of a Zexi struct.
func typeName(name string) string { return "zx_" + safeIdent(name) }

// fieldName is the C name of a struct field. Tuple-struct fields (named "0",
// "1", ...) become f0, f1, ... so they are valid C identifiers.
func fieldName(name string) string {
	if name != "" && name[0] >= '0' && name[0] <= '9' {
		return "f" + name
	}
	return safeIdent(name)
}

func cname(name string) string { return "ZX_" + safeIdent(name) }

func safeIdent(name string) string {
	if name == "" {
		return "zx_anon"
	}
	// Mangle injectively: escape `_` as `_5f`, and hex-encode anything that is
	// not an identifier character. This keeps distinct Zexi names distinct in C
	// (e.g. `int` -> `z_int`, `int_` -> `int_5f`).
	var b strings.Builder
	for i := range len(name) {
		ch := name[i]
		switch {
		case ch == '_':
			b.WriteString("_5f")
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9':
			b.WriteByte(ch)
		default:
			b.WriteByte('_')
			b.WriteString(strconv.FormatInt(int64(ch), 16))
			b.WriteByte('_')
		}
	}
	s := b.String()
	if token.IsCKeyword(s) {
		s = "z_" + s
	}
	return s
}

// localName renders a parameter/local name for the *signature*; binding uses
// the same unique scheme so the two agree.
func localName(name string) string { return "zx_" + safeIdent(name) }

// bindLoopVar binds a `for` loop's pattern variable to its C name. It must be
// called exactly once per loop: binding a placeholder name first would burn a
// unique suffix *and* record that name in the loop's scope, so a reference to
// an outer loop variable of the same name would resolve to a C identifier that
// is never declared.
func (g *gen) bindLoopVar(p ast.Pattern) string {
	if bp, ok := p.(*ast.BindPat); ok {
		return g.bind(bp.Name)
	}
	// A wildcard (or any other non-binding pattern) still needs a C name for
	// the element; use a compiler temporary so it cannot collide with a user
	// binding of the same name.
	return g.tmpName()
}

func (g *gen) bind(name string) string {
	c := "zx_" + safeIdent(name)
	if g.counts[name] > 0 {
		c = fmt.Sprintf("%s_%d", c, g.counts[name])
	}
	// Never shadow a C-visible function: a local whose mangled name
	// would hide an `extern "C"` function it may call gets a suffix.
	for g.externNames[c] {
		c += "_"
	}
	g.counts[name]++
	if len(g.scopes) > 0 {
		g.scopes[len(g.scopes)-1][name] = c
	}
	return c
}

func (g *gen) lookupLocal(name string) (string, bool) {
	for i := len(g.scopes) - 1; i >= 0; i-- {
		if c, ok := g.scopes[i][name]; ok {
			return c, true
		}
	}
	return "", false
}

func (g *gen) pushScope() { g.scopes = append(g.scopes, map[string]string{}) }
func (g *gen) popScope() {
	if len(g.scopes) > 0 {
		g.scopes = g.scopes[:len(g.scopes)-1]
	}
}

// tmpName returns a fresh compiler-generated C identifier. The `__` can never
// appear in a mangled user name (safeIdent escapes every `_`), so temporaries
// cannot collide with locals.
func (g *gen) tmpName() string {
	g.tmp++
	return fmt.Sprintf("%s%d", g.tmpPrefix, g.tmp)
}

// --- drop frames ----------------------------------------------------------

func (g *gen) openDropFrame() { g.dropFrames = append(g.dropFrames, &dropFrame{}) }

// openLoop enters a loop body: it opens the body's drop frame and records jump
// labels for `break`/`continue`. `break`/`continue` inside a `match` lowered to
// a C `switch` or `do { } while (0)` would otherwise target that construct, so
// they are instead emitted as `goto` to these labels (see trapDepth).
func (g *gen) openLoop(result string) (brk, cont string) {
	g.openDropFrame()
	g.loopFrames = append(g.loopFrames, len(g.dropFrames)-1)
	brk, cont = g.tmpName(), g.tmpName()
	g.loopLabels = append(g.loopLabels, loopLabel{brk: brk, cont: cont, outerTrap: g.trapDepth, result: result})
	g.trapDepth = 0
	return brk, cont
}

// loopResult declares the storage that carries a `loop`'s `break` value and
// returns its C name, or "" when the loop produces no value. The slot lives
// outside the loop body so the value survives the body's destructors; it is
// not registered for dropping (ownership is handed to the loop expression,
// exactly like the value of a block).
func (g *gen) loopResult(x *ast.LoopExpr) string {
	t := g.info.TypeOf(x)
	if t == nil || t.Kind == types.Unit || t.Kind == types.Never {
		return ""
	}
	res := g.tmpName()
	g.w.line("%s %s = %s;", ctype(t), res, zeroValue(t))
	return res
}

// endLoopBody emits the `continue` target at the tail of a loop body. It must
// be emitted *after* closeLoop, so that a `goto` to it lands past the
// end-of-iteration destructors (which the jump ran itself). The label is
// omitted when no `continue` crossed a lowering trap, so generated C has no
// unused labels.
func (g *gen) endLoopBody(l loopLabel) {
	if l.contUsed {
		g.w.line("%s: ;", l.cont)
	}
}

// endLoopBreak emits the `break` target after the loop, if anything jumps to
// it (see endLoopBody).
func (g *gen) endLoopBreak(l loopLabel) {
	if l.brkUsed {
		g.w.line("%s: ;", l.brk)
	}
}

// closeLoop leaves a loop body and returns the label record so the caller can
// emit only the jump targets that were actually used.
func (g *gen) closeLoop() loopLabel {
	var l loopLabel
	if len(g.loopFrames) > 0 {
		g.loopFrames = g.loopFrames[:len(g.loopFrames)-1]
	}
	if len(g.loopLabels) > 0 {
		l = g.loopLabels[len(g.loopLabels)-1]
		g.trapDepth = l.outerTrap
		g.loopLabels = g.loopLabels[:len(g.loopLabels)-1]
	}
	g.closeDropFrame()
	return l
}

func (g *gen) closeDropFrame() {
	if len(g.dropFrames) == 0 {
		return
	}
	f := g.dropFrames[len(g.dropFrames)-1]
	g.emitFrameExit(f)
	g.dropFrames = g.dropFrames[:len(g.dropFrames)-1]
}

// emitFrameExit emits everything that must happen when a scope is left: its
// deferred expressions first, in reverse order of their `defer` statements
// (so they can still read the locals), then the destructors of the locals
// declared in the scope.
func (g *gen) emitFrameExit(f *dropFrame) {
	for i := len(f.defers) - 1; i >= 0; i-- {
		// Temporaries of a deferred expression get a frame of their own.
		// Registered on the innermost frame instead, their drops could be
		// emitted after an early `return`, or out of their C scope.
		g.openDropFrame()
		g.discard(f.defers[i])
		g.closeDropFrame()
	}
	g.emitDrops(f)
}

func (g *gen) emitDrops(f *dropFrame) {
	for i := len(f.vars) - 1; i >= 0; i-- {
		v := f.vars[i]
		g.w.line("zx_drop_%s(&%s);", typeMangle(v.ty), v.cname)
	}
}

// emitDropsFrom runs deferred expressions and destructors for every frame
// from the innermost down to and including frame `start`. Used on `return`,
// `break`, and `continue`. The frames keep their registrations: code emitted
// afterwards (an arm that fell through, a sibling branch) may still need
// them.
func (g *gen) emitDropsFrom(start int) {
	for i := len(g.dropFrames) - 1; i >= start; i-- {
		g.emitFrameExit(g.dropFrames[i])
	}
}

// condValue lowers a `bool` that C evaluates where no statement can be put
// before it: a loop condition (evaluated on every iteration), the right side
// of `&&`/`||` (only when the left side does not decide), an `else if`
// condition and a match guard. Temporaries it borrows from
// (`f(make().as_str())`) are bound and dropped inside the expression rather
// than hoisted before the statement.
func (g *gen) condValue(e ast.Expr) string {
	save, saveSub, saveEscape, saveFree := g.w, g.subExpr, g.borrowOutlives, g.freeTemps
	sub := &writer{indent: g.w.indent + 1}
	g.w, g.subExpr, g.borrowOutlives, g.freeTemps = sub, 0, 0, false
	g.openDropFrame()
	v := g.value(e)
	if sub.b.Len() == 0 && len(g.dropFrames[len(g.dropFrames)-1].vars) == 0 {
		g.dropFrames = g.dropFrames[:len(g.dropFrames)-1]
	} else {
		res := g.tmpName()
		sub.line("bool %s = %s;", res, v)
		g.closeDropFrame()
		sub.line("%s;", res)
		v = "({ " + sub.b.String() + " })"
	}
	g.w, g.subExpr, g.borrowOutlives, g.freeTemps = save, saveSub, saveEscape, saveFree
	return v
}

// scopedValue lowers e where its value is stored into a place that outlives the
// expression: a `match` arm's result, a `break` value, or an assignment.
//
// Temporaries e borrows from (`f(make().as_str())`) are hoisted into the
// enclosing block and dropped with it, instead of being bound inside the
// expression, where nothing could free them. That is only correct when the
// stored type cannot hold a borrow; when it can (`let s = ... as_str()`), the
// temporary stays inside the expression and leaks rather than dangle.
func (g *gen) scopedValue(e ast.Expr, want *types.Type) string {
	if mayBorrow(want, map[any]bool{}) {
		return g.consume(e)
	}
	saveSub, saveFree, saveBorrow := g.subExpr, g.freeTemps, g.borrowOutlives
	g.subExpr, g.freeTemps, g.borrowOutlives = 0, true, 0
	v := g.consume(e)
	g.subExpr, g.freeTemps, g.borrowOutlives = saveSub, saveFree, saveBorrow
	return v
}

// materialize binds an rvalue expression to a temporary in the current block so
// that its address can be taken, and schedules it for dropping at scope exit.
func (g *gen) materialize(e ast.Expr) string {
	t := g.info.TypeOf(e)
	tm := g.tmpName()
	g.w.line("%s %s = %s;", ctype(t), tm, g.consume(e))
	g.registerDrop(tm, t)
	return tm
}

func (g *gen) registerDrop(cname string, t *types.Type) {
	if t == nil || !t.NeedsDrop() || len(g.dropFrames) == 0 {
		return
	}
	f := g.dropFrames[len(g.dropFrames)-1]
	f.vars = append(f.vars, dropVar{cname: cname, ty: t})
}

// --- moves ----------------------------------------------------------------

// recvBase strips references and pointers to find the underlying nominal type.
// consume emits e in a by-value context: a resource-owning place is moved (the
// buffer transfers to the new owner and the source is left empty, so its later
// destructor is a no-op); everything else is simply evaluated. `fn` values are
// the exception: they are `Copy`, so a by-value read shares the record and
// takes another reference instead of clearing the source.
func (g *gen) consume(e ast.Expr) string {
	if t := g.info.TypeOf(e); t != nil && t.NeedsDrop() && isLvalue(e) {
		if t.Kind == types.Fn {
			// A named function in value position lowers to a static record's
			// address (an rvalue), so retain the value rather than its address.
			return "zx_clo_retain(" + g.value(e) + ")"
		}
		if t.IsCopy() {
			// Copy handles (e.g. arrays of `fn`) share counted references;
			// keep the source intact and take one reference per copy.
			return "zx_retain_" + typeMangle(t) + "(&" + g.value(e) + ")"
		}
		return "zx_move_" + typeMangle(t) + "(&" + g.value(e) + ")"
	}
	return g.value(e)
}

// coerce emits e for a context that expects `want`. The one conversion is
// unsizing: a borrow of a fixed array becomes a slice of the same elements.
// Slices are `Copy` views, so borrowing a slice value is a no-op.
func (g *gen) coerce(e ast.Expr, want *types.Type) string {
	got := g.info.TypeOf(e)
	if want != nil && want.Kind == types.Ref && want.Elem != nil && want.Elem.Kind == types.Slice {
		if got != nil && got.Kind == types.Ref && got.Elem != nil {
			switch got.Elem.Kind {
			case types.Slice:
				return g.value(e)
			case types.Array:
				if types.Equal(want.Elem.Elem, got.Elem.Elem) && (!want.Mut || got.Mut) {
					return g.unsize(e, got.Elem)
				}
			case types.VecKind:
				// `&Vec<T>` is a `&[T]`: build the slice header from the Vec's
				// `(ptr, len)`, which is the same pair a slice carries.
				if types.Equal(want.Elem.Elem, got.Elem.Elem) && (!want.Mut || got.Mut) {
					return g.vecAsSlice(e, want.Elem)
				}
			}
		}
		if got != nil && got.Kind == types.Slice && types.Equal(want.Elem, got) {
			return g.value(e)
		}
	}
	if want != nil && want.Kind == types.Slice && isSliceLike(got) {
		return g.value(e)
	}
	return g.consume(e)
}

// vecAsSlice lowers a borrow of a `Vec<T>` (`&v` / `&mut v`) to the `&[T]`
// slice header over its storage. Both layouts start `(T *ptr, size_t len, ...)`,
// so the elements need no copy and no real work happens at run time.
func (g *gen) vecAsSlice(e ast.Expr, sliceT *types.Type) string {
	name := sliceTypeName(sliceT)
	vec := g.value(e)
	if isLvalue(unwrapAmp(e)) {
		// A plain `&place` borrow: read the live header directly.
		return "((" + name + "){ .ptr = (" + vec + ")->ptr, .len = (" + vec + ")->len })"
	}
	v := g.tmpName()
	return "({ " + ctype(types.PtrTo(&types.Type{Kind: types.VecKind, Elem: sliceT.Elem})) + " " + v + " = " + vec +
		"; (" + name + "){ .ptr = " + v + "->ptr, .len = " + v + "->len }; })"
}

// unwrapAmp returns x for `&x`, and e unchanged otherwise.
func unwrapAmp(e ast.Expr) ast.Expr {
	if u, ok := e.(*ast.UnExpr); ok && u.Op == token.KindAmp {
		return u.X
	}
	return e
}

// unsize lowers a borrow of a fixed array (`&a`, `&mut a`) to the slice struct
// for `a`'s element type, without copying the elements.
func (g *gen) unsize(e ast.Expr, arr *types.Type) string {
	st := &types.Type{Kind: types.Slice, Elem: arr.Elem}
	name := sliceTypeName(st)
	n := strconv.FormatInt(arr.Len, 10)
	if u, ok := e.(*ast.UnExpr); ok && u.Op == token.KindAmp && isLvalue(u.X) {
		return "((" + name + "){ .ptr = (" + g.value(u.X) + ").e, .len = " + n + " })"
	}
	// A borrow that is not spelled `&place` (for example a function returning
	// `&[T; N]`): bind the pointer once and re-derive the element address.
	p := g.tmpName()
	return "({ " + ctype(&types.Type{Kind: types.Ptr, Elem: arr}) + " " + p + " = " + g.value(e) +
		"; (" + name + "){ .ptr = " + p + "->e, .len = " + n + " }; })"
}

// emitReturn emits a `return`, first moving the value out (so it is not dropped
// with the locals) and then running the destructors of every live local.
func (g *gen) emitReturn(val ast.Expr) {
	if val == nil {
		g.emitDropsFrom(0)
		g.w.line("return;")
		return
	}
	t := g.info.TypeOf(val)
	if t != nil && t.Kind == types.Never {
		// The expression diverges, so there is nothing to return.
		g.w.line("%s;", g.value(val))
		return
	}
	if t == nil || t.Kind == types.Unit {
		if v := g.value(val); v != "" && v != "0" {
			g.w.line("%s;", v)
		}
		g.emitDropsFrom(0)
		g.w.line("return;")
		return
	}
	// Materialize the value *before* running destructors: the expression may
	// read locals (or by-value parameters) that the drops are about to free.
	tmp := g.tmpName()
	g.w.line("%s %s = %s;", ctype(t), tmp, g.escaping(val, g.ret))
	g.emitDropsFrom(0)
	g.w.line("return %s;", tmp)
}

// escaping lowers e in a context where a borrow it produces escapes the
// function or block (a return value, an assignment). Temporaries borrowed by
// `as_str`/`as_bytes` are kept alive inside the expression there (and leak)
// rather than dropped at scope exit, which would leave the borrow dangling. A
// result that cannot hold a borrow lets them be dropped after all.
func (g *gen) escaping(e ast.Expr, want *types.Type) string {
	save := g.freeTemps
	g.freeTemps = !mayBorrow(want, map[any]bool{})
	g.borrowOutlives++
	v := g.coerce(e, want)
	g.borrowOutlives--
	g.freeTemps = save
	return v
}

// mayBorrow reports whether a value of type t can hold a borrow: a reference,
// pointer, slice, `str` or `fn`, directly or inside it.
func mayBorrow(t *types.Type, _ map[any]bool) bool {
	return t.HoldsBorrow()
}

// assignValue emits an assignment; for resource-owning targets the old value is
// dropped first, and resource-owning sources are moved.
func (g *gen) assignValue(x *ast.AssignExpr) string {
	// A loop variable (or the slice whose length bounded the loop) that is
	// written anywhere in the body invalidates the range proven at the top.
	g.killBoundsFact(x.Lhs)
	if x.Op == token.KindPlusEq {
		if lt := g.info.TypeOf(x.Lhs); lt != nil && lt.Kind == types.StringKind {
			lhs := g.value(x.Lhs)
			// Appending a number is the hot case (bench/strbuild): push its
			// decimal form directly instead of formatting into a temporary
			// buffer and pushing that.
			if rt := g.info.TypeOf(x.Rhs); rt != nil && rt.Kind.IsInt() {
				if rt.Kind.IsSigned() {
					return "zx_string_push_i64(&" + lhs + ", (int64_t)(" + g.value(x.Rhs) + "))"
				}
				return "zx_string_push_u64(&" + lhs + ", (uint64_t)(" + g.value(x.Rhs) + "))"
			}
			return g.withStrArgs([]ast.Expr{x.Rhs}, "", true, func(ps []string) string {
				return "zx_string_push_str(&" + lhs + ", " + ps[0] + ")"
			})
		}
	}
	if x.Op != token.KindEq {
		if op, ok := compoundArithOp[x.Op]; ok && g.opts.DebugChecks {
			if t := g.info.TypeOf(x.Lhs); t != nil && t.Kind.IsInt() {
				// Bind the place once through a pointer, so a subscript with a
				// side effect is still evaluated exactly once.
				lhs := g.value(x.Lhs)
				rhs := g.value(x.Rhs)
				p, res := g.tmpName(), g.tmpName()
				return fmt.Sprintf("({ %s *%s = &(%s); %s %s = %s(*%s, %s); *%s = %s; })",
					ctype(t), p, lhs, ctype(t), res, g.wantCheckedArith(op, ctype(t)), p, rhs, p, res)
			}
		}
		if x.Op == token.KindSlashEq || x.Op == token.KindPercentEq {
			if t := g.info.TypeOf(x.Lhs); t != nil && t.Kind.IsInt() {
				// Division and modulo are checked in every profile: a zero
				// divisor (and INT_MIN / -1) is undefined behaviour, not a
				// performance choice. The place is bound once through a
				// pointer, like the debug arithmetic path above.
				return g.checkedCompoundDiv(x, t)
			}
		}
		if x.Op == token.KindShlEq || x.Op == token.KindShrEq {
			if t := g.info.TypeOf(x.Lhs); t != nil && t.Kind.IsInt() {
				// A run-time shift count is checked exactly like the binary
				// form; the C operator would be undefined for an out-of-range
				// count, so `x <<= n` must not lower to `x <<= n`.
				return g.shiftAssign(x, t)
			}
		}
		return "(" + g.value(x.Lhs) + " " + x.Op.String() + " " + g.value(x.Rhs) + ")"
	}
	lt := g.info.TypeOf(x.Lhs)
	// The target may outlive the current block (a local declared outside it,
	// a field, an element), so a borrow the RHS produces must not point at a
	// temporary dropped with this block. A plain local that cannot hold a
	// borrow takes the ordinary path.
	var rhs string
	if _, local := x.Lhs.(*ast.IdentExpr); local && !mayBorrow(lt, map[any]bool{}) {
		rhs = g.coerce(x.Rhs, lt)
	} else {
		rhs = g.escaping(x.Rhs, lt)
	}
	if lt != nil && lt.NeedsDrop() && isLvalue(x.Lhs) {
		lhs := g.value(x.Lhs)
		// Materialize the RHS first: it may read the value being overwritten
		// (e.g. `s = s + "x"`), which the drop would free.
		tmp := g.tmpName()
		return "({ " + ctype(lt) + " " + tmp + " = " + rhs + "; zx_drop_" + typeMangle(lt) + "(&" + lhs + "); " + lhs + " = " + tmp + "; })"
	}
	return "(" + g.value(x.Lhs) + " = " + rhs + ")"
}

// --- types and literals ---------------------------------------------------

// compoundArithOp maps a compound assignment operator to the checked helper
// that implements its arithmetic.
var compoundArithOp = map[token.Kind]string{
	token.KindPlusEq:  "add",
	token.KindMinusEq: "sub",
	token.KindStarEq:  "mul",
}

func ctype(t *types.Type) string {
	if t == nil {
		return "void"
	}
	switch t.Kind {
	case types.Unit, types.Never, types.Invalid:
		return "void"
	case types.Bool:
		return "bool"
	case types.Char:
		return "uint32_t"
	case types.Str:
		return "const char *"
	case types.StringKind:
		return "zx_String"
	case types.VecKind:
		return vecTypeName(t)
	case types.MapKind:
		return mapTypeName(t)
	case types.I8:
		return "int8_t"
	case types.I16:
		return "int16_t"
	case types.I32:
		return "int32_t"
	case types.I64:
		return "int64_t"
	case types.Isize:
		return "intptr_t"
	case types.U8:
		return "uint8_t"
	case types.U16:
		return "uint16_t"
	case types.U32:
		return "uint32_t"
	case types.U64:
		return "uint64_t"
	case types.Usize:
		return "size_t"
	case types.F32:
		return "float"
	case types.F64:
		return "double"
	case types.Ptr:
		return ctype(t.Elem) + " *"
	case types.Ref:
		// A reference to a slice is the slice value itself: both are a
		// non-owning (ptr, len) view, and a slice is `Copy`, so the extra
		// indirection C would use for `&T` has nothing to point at.
		if t.Elem != nil && t.Elem.Kind == types.Slice {
			return sliceTypeName(t.Elem)
		}
		return ctype(t.Elem) + " *"
	case types.Array:
		return arrayTypeName(t)
	case types.Slice:
		return sliceTypeName(t)
	case types.StructKind:
		if t.St != nil {
			return typeName(t.St.Name)
		}
		return "void"
	case types.EnumKind:
		if t.En != nil {
			return typeName(t.En.Name)
		}
		return "void"
	case types.Fn:
		return "void *"
	}
	return "void"
}

func zeroValue(t *types.Type) string {
	if t == nil {
		return "0"
	}
	switch {
	case t.Kind == types.Bool:
		return "false"
	case t.Kind.IsFloat():
		return "0.0"
	case t.Kind == types.Str, t.Kind == types.Ptr:
		return "0"
	case t.Kind == types.Ref:
		if t.Elem != nil && t.Elem.Kind == types.Slice {
			return "((" + sliceTypeName(t.Elem) + "){ 0 })"
		}
		return "0"
	case t.Kind == types.Slice:
		return "((" + sliceTypeName(t) + "){ 0 })"
	case t.Kind == types.StringKind:
		return "((zx_String){ 0 })"
	case t.Kind == types.VecKind:
		return "((" + vecTypeName(t) + "){ 0 })"
	case t.Kind == types.MapKind:
		return "((" + mapTypeName(t) + "){ 0 })"
	case t.Kind == types.StructKind && t.St != nil:
		return "((" + typeName(t.St.Name) + "){ 0 })"
	case t.Kind == types.EnumKind && t.En != nil:
		return "((" + typeName(t.En.Name) + "){ 0 })"
	case t.Kind == types.Array:
		return "((" + arrayTypeName(t) + "){ 0 })"
	default:
		return "0"
	}
}

func constLiteral(v sema.ConstVal, t *types.Type) string {
	switch {
	case v.IsStr:
		s := v.Str
		if !v.Raw {
			if decoded, ok := sema.DecodeString(v.Str); ok {
				s = decoded
			}
		}
		return cString(s)
	case v.IsBool:
		if v.Bool {
			return "true"
		}
		return "false"
	case v.IsFloat:
		s := strconv.FormatFloat(v.Float, 'g', -1, 64)
		if !strings.ContainsAny(s, ".eE") {
			s += ".0"
		}
		return s
	default:
		if t != nil && t.Kind.IsUnsigned() {
			s := strconv.FormatUint(v.Uint, 10)
			if (t.Kind == types.U64 || t.Kind == types.Usize) && v.Uint > 9223372036854775807 {
				// Otherwise C treats the constant as unsigned with a warning.
				s += "ULL"
			}
			return s
		}
		if t != nil && (t.Kind == types.I64 || t.Kind == types.Isize) && v.Int == -9223372036854775808 {
			// `-9223372036854775808` is not a valid C constant.
			return "INT64_MIN"
		}
		return strconv.FormatInt(v.Int, 10)
	}
}

// cString renders a Go string as a C string literal, escaping bytes that would
// otherwise terminate or corrupt the literal.
func cString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := range len(s) {
		c := s[i]
		switch c {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if c < 0x20 || c == 0x7f {
				fmt.Fprintf(&b, `\%03o`, c)
			} else {
				b.WriteByte(c)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// zxStringRuntime is the built-in owning heap string. `String` values own a
// malloc'd buffer; the generated move helper transfers ownership and clears the
// source, and the destructor frees the buffer (nulling the fields so a second
// destructor run is a no-op). This is emitted once at the top of every program.
const zxStringRuntime = `
// --- builtin String: an owning, UTF-8 heap string -------------------------
typedef struct { char *ptr; size_t len; size_t cap; } zx_String;

/* Grow so that len + extra + 1 bytes fit, doubling the capacity so repeated
   appends are amortized O(1). The cap field is a lower bound on the
   allocation; it may be stale on a value built by a compound literal, so it is
   only trusted as a hint and never used to shrink an allocation. */
static void zx_string_reserve(zx_String *s, size_t extra) {
    if (extra >= PTRDIFF_MAX - s->len) zx_panicf("capacity overflow");
    size_t need = s->len + extra + 1;
    if (s->cap >= need) return;
    size_t nc = s->cap >= s->len ? s->cap * 2 : s->len + 1;
    if (nc < need) nc = need;
    char *np = (char *)realloc(s->ptr, nc);
    if (!np) zx_panicf("out of memory");
    s->ptr = np;
    s->cap = nc;
}

static zx_String zx_string_new(void) {
    zx_String s; s.ptr = NULL; s.len = 0; s.cap = 0; return s;
}

static zx_String zx_string_from(const char *p) {
    zx_String s;
    if (!p) p = "";
    s.len = strlen(p);
    s.ptr = (char *)malloc(s.len + 1);
    if (!s.ptr) zx_panicf("out of memory");
    memcpy(s.ptr, p, s.len + 1);
    s.cap = s.len + 1;
    return s;
}

static zx_String zx_arg_at(int i) {
    if (i < 0 || i >= zx_argc || !zx_argv) return zx_string_from("");
    return zx_string_from(zx_argv[i]);
}

static zx_String zx_string_with_capacity(size_t n) {
    if (n >= PTRDIFF_MAX) zx_panicf("capacity overflow");
    zx_String s;
    s.len = 0;
    s.ptr = (char *)malloc(n + 1);
    if (!s.ptr) zx_panicf("out of memory");
    s.ptr[0] = 0;
    s.cap = n + 1;
    return s;
}

// Concatenate two C strings into a fresh owning String (a + b). Both inputs
// are borrowed, so the caller's values remain valid.
static zx_String zx_string_concat(const char *a, const char *b) {
    size_t la = a ? strlen(a) : 0;
    size_t lb = b ? strlen(b) : 0;
    zx_String r;
    r.len = la + lb;
    r.ptr = (char *)malloc(la + lb + 1);
    if (!r.ptr) zx_panicf("out of memory");
    r.cap = la + lb + 1;
    if (la) memcpy(r.ptr, a, la);
    if (lb) memcpy(r.ptr + la, b, lb);
    r.ptr[la + lb] = 0;
    return r;
}

static size_t zx_string_len(const zx_String *s) { return s->len; }

static zx_String zx_string_slice(const char *s, int64_t lo, int64_t hi) {
    if (!s) s = "";
    int64_t n = (int64_t)strlen(s);
    if (lo < 0) lo += n;
    if (hi < 0) hi += n;
    if (lo < 0) lo = 0;
    if (hi < 0) hi = 0;
    if (lo > n) lo = n;
    if (hi > n) hi = n;
    if (hi < lo) { lo = hi; }
    size_t len = (size_t)(hi - lo);
    zx_String r;
    r.len = len;
    r.ptr = (char *)malloc(len + 1);
    if (!r.ptr) zx_panicf("out of memory");
    r.cap = len + 1;
    if (len) memcpy(r.ptr, s + lo, len);
    r.ptr[len] = 0;
    return r;
}
static bool zx_string_is_empty(const zx_String *s) { return s->len == 0; }
static const char *zx_string_as_str(const zx_String *s) { return s->ptr ? s->ptr : ""; }
/* Clear keeps the buffer, so a cleared string can be refilled for free. */
static void zx_string_clear(zx_String *s) { if (s->ptr) s->ptr[0] = 0; s->len = 0; }

static void zx_string_grow_str(zx_String *s, const char *p, size_t n) {
    /* p may point into this string's own buffer (e.g. s.push_str(s.as_str())
       or s += s); remember its offset and re-derive it after realloc, which
       may move the buffer. */
    const char *src = p;
    long off = -1;
    if (s->ptr) {
        uintptr_t base = (uintptr_t)s->ptr, here = (uintptr_t)p;
        if (here >= base && here <= base + (uintptr_t)s->len) off = (long)(here - base);
    }
    zx_string_reserve(s, n);
    if (off >= 0) src = s->ptr + off;
    /* memmove: the source may overlap the destination (self-append). */
    memmove(s->ptr + s->len, src, n + 1);
    s->len += n;
}

/* Appending is hot (interpolation, builders), so the common case where the
   buffer already has room is inline. Without a reallocation p stays valid
   even if it points into s. */
static inline void zx_string_push_str(zx_String *s, const char *p) {
    if (!p) return;
    size_t n = strlen(p), len = s->len;
    if (s->cap > len + n) {
        memmove(s->ptr + len, p, n);
        s->ptr[len + n] = 0;
        s->len = len + n;
        return;
    }
    zx_string_grow_str(s, p, n);
}

/* Append n bytes that do not point into s's own buffer. */
static inline void zx_string_push_mem(zx_String *s, const char *p, size_t n) {
    size_t len = s->len;
    if (s->cap < len + n + 1) zx_string_reserve(s, n);
    char *d = s->ptr;
    memcpy(d + len, p, n);
    d[len + n] = 0;
    s->len = len + n;
}

/* Decimal conversion without printf: the append path is hot enough that
   snprintf shows up in profiles (see bench/strbuild). */
static void zx_string_push_i64(zx_String *s, int64_t v) {
    char buf[32];
    char *end = buf + sizeof buf, *p = end;
    uint64_t u = v < 0 ? (uint64_t)0 - (uint64_t)v : (uint64_t)v;
    do { *--p = (char)('0' + (int)(u % 10)); u /= 10; } while (u != 0);
    if (v < 0) *--p = '-';
    zx_string_push_mem(s, p, (size_t)(end - p));
}
static void zx_string_push_u64(zx_String *s, uint64_t v) {
    char buf[32];
    char *end = buf + sizeof buf, *p = end;
    do { *--p = (char)('0' + (int)(v % 10)); v /= 10; } while (v != 0);
    zx_string_push_mem(s, p, (size_t)(end - p));
}
static void zx_string_push_f64(zx_String *s, double v) {
    char buf[64];
    snprintf(buf, sizeof buf, "%g", v);
    zx_string_push_str(s, buf);
}

static int zx_utf8_encode(unsigned int c, char *out) {
    if (c < 0x80) { out[0] = (char)c; return 1; }
    if (c < 0x800) { out[0] = (char)(0xC0 | (c >> 6)); out[1] = (char)(0x80 | (c & 0x3F)); return 2; }
    if (c < 0x10000) { out[0] = (char)(0xE0 | (c >> 12)); out[1] = (char)(0x80 | ((c >> 6) & 0x3F)); out[2] = (char)(0x80 | (c & 0x3F)); return 3; }
    out[0] = (char)(0xF0 | (c >> 18)); out[1] = (char)(0x80 | ((c >> 12) & 0x3F)); out[2] = (char)(0x80 | ((c >> 6) & 0x3F)); out[3] = (char)(0x80 | (c & 0x3F)); return 4;
}

static void zx_string_push_utf8(zx_String *s, uint32_t c) {
    char buf[4];
    int n = zx_utf8_encode(c, buf);
    zx_string_reserve(s, (size_t)n);
    memcpy(s->ptr + s->len, buf, (size_t)n);
    s->len += (size_t)n;
    s->ptr[s->len] = 0;
}
static inline void zx_string_push(zx_String *s, uint32_t c) {
    size_t len = s->len;
    if (c < 0x80 && s->cap > len + 1) {
        char *p = s->ptr;
        p[len] = (char)c;
        p[len + 1] = 0;
        s->len = len + 1;
        return;
    }
    zx_string_push_utf8(s, c);
}

// Append one raw byte (no UTF-8 encoding), used when copying binary or
// already-encoded data into a String (e.g. a socket read).
static inline void zx_string_push_byte(zx_String *s, uint8_t b) {
    /* A char store may alias s->len, so keep the length in a local. */
    size_t len = s->len;
    if (s->cap < len + 2) zx_string_reserve(s, 1);
    char *p = s->ptr;
    p[len] = (char)b;
    p[len + 1] = 0;
    s->len = len + 1;
}

static zx_String zx_string_clone(const zx_String *s) {
    if (s->len == 0) return zx_string_new(); /* nothing to allocate */
    zx_String r;
    r.len = s->len;
    r.ptr = (char *)malloc(r.len + 1);
    if (!r.ptr) zx_panicf("out of memory");
    r.cap = r.len + 1;
    if (s->ptr) memcpy(r.ptr, s->ptr, r.len + 1); else r.ptr[0] = 0;
    return r;
}

static int64_t zx_string_byte_at(const zx_String *s, size_t i) {
    if (i >= s->len || !s->ptr) return -1;
    return (int64_t)(unsigned char)s->ptr[i];
}

/* An empty String may have no buffer (ptr == NULL); the length checks below
   return before reading it, so it behaves like any other empty string. */
static int64_t zx_string_find(const zx_String *s, const char *needle) {
    if (!needle) return -1;
    size_t nl = strlen(needle);
    if (nl == 0) return 0;
    if (nl > s->len) return -1;
    /* Jump between first-byte candidates with memchr; a String may hold
       NULs, so strstr does not apply. */
    const char *p = s->ptr, *last = s->ptr + (s->len - nl);
    while (p <= last) {
        p = (const char *)memchr(p, (unsigned char)needle[0], (size_t)(last - p) + 1);
        if (!p) return -1;
        if (memcmp(p, needle, nl) == 0) return (int64_t)(p - s->ptr);
        p++;
    }
    return -1;
}

static bool zx_string_contains(const zx_String *s, const char *needle) {
    return zx_string_find(s, needle) >= 0;
}

static bool zx_string_starts_with(const zx_String *s, const char *prefix) {
    if (!prefix) return false;
    size_t pl = strlen(prefix);
    if (pl > s->len) return false;
    return pl == 0 || memcmp(s->ptr, prefix, pl) == 0;
}

static bool zx_string_ends_with(const zx_String *s, const char *suffix) {
    if (!suffix) return false;
    size_t sl = strlen(suffix);
    if (sl > s->len) return false;
    return sl == 0 || memcmp(s->ptr + (s->len - sl), suffix, sl) == 0;
}

static zx_String zx_string_substr(const zx_String *s, size_t start, size_t n) {
    if (start > s->len) start = s->len;
    if (n > s->len - start) n = s->len - start;
    zx_String r;
    r.len = n;
    r.ptr = (char *)malloc(n + 1);
    if (!r.ptr) zx_panicf("out of memory");
    r.cap = n + 1;
    if (n && s->ptr) memcpy(r.ptr, s->ptr + start, n);
    r.ptr[n] = 0;
    return r;
}

static zx_String zx_string_trim(const zx_String *s) {
    size_t a = 0, b = s->ptr ? s->len : 0;
    while (a < b && (unsigned char)s->ptr[a] <= ' ') a++;
    while (b > a && (unsigned char)s->ptr[b - 1] <= ' ') b--;
    zx_String r;
    r.len = b - a;
    r.ptr = (char *)malloc(r.len + 1);
    if (!r.ptr) zx_panicf("out of memory");
    r.cap = r.len + 1;
    if (r.len) memcpy(r.ptr, s->ptr + a, r.len);
    r.ptr[r.len] = 0;
    return r;
}

static int64_t zx_string_parse_i64(const zx_String *s) {
    if (!s->ptr) return 0;
    return (int64_t)strtoll(s->ptr, NULL, 10);
}

static void zx_drop_String(zx_String *s) { free(s->ptr); s->ptr = NULL; s->len = 0; s->cap = 0; }
static zx_String zx_move_String(zx_String *v) { zx_String t = *v; v->ptr = NULL; v->len = 0; v->cap = 0; return t; }
`

// isLvalue reports whether the C expression for e names storage that can be
// addressed with `&`. A slice (`s[a..b]`) is always a new value, even when its
// receiver is a place: lowering it yields a call or statement expression, so
// codegen must bind it to a temporary before taking its address.
func isLvalue(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.SliceExpr:
		return false
	case *ast.FieldExpr:
		return isLvalue(x.Recv)
	case *ast.IndexExpr:
		return isLvalue(x.Recv)
	}
	return ast.IsPlace(e)
}
