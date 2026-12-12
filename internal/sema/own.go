package sema

import (
	"strings"

	"zexi/internal/ast"
	"zexi/internal/token"
	"zexi/internal/types"
)

// This file implements Zexi's move checker: a flow-sensitive pass that rejects
// use-after-move for non-Copy values. It is deliberately conservative at
// control-flow joins (a value moved on *any* path is considered moved
// afterwards), which can over-report but never accepts a real use-after-move.
//
// Moves are tracked by *path*, not by variable: "p" and "p.inner.name" are
// separate entries in movedFields, so a struct can be dismantled field by field
// (`Pair { first: self.second, second: self.first }`) while taking the same
// field twice, or reading/moving a whole value whose field is gone, stays an
// error. A path is dead when it, a prefix of it, or a whole binding above it has
// been moved.

type moveState struct {
	val bool // moved?
	had bool // was the name tracked before this scope?
}

type mover struct {
	c     *checker
	moved map[string]bool
	// movedFields holds the *paths* that were moved out of a still-live
	// binding: "p.a", "p.inner.b". Rust needs this because a struct can be
	// dismantled field by field — `Pair { first: self.second, second: self.first }`
	// is the canonical swap — and marking the whole binding on the first field
	// read would reject it. Reading a path is an error when the path itself, or
	// any prefix of it (`p` for `p.a`), has been moved.
	movedFields map[string]bool
	frames      []map[string]moveState
	// diverged reports that the path being walked cannot reach the next
	// statement (it ended in return/break/continue). Such a path contributes
	// no state to a control-flow join: a value moved only on a path that
	// leaves the function cannot be a use-after-move after the branch.
	diverged bool
}

// checkOwnership runs the move checker over every function with a body.
func (c *checker) checkOwnership() {
	for _, fn := range c.info.FnOrder {
		if fn.Decl.Body == nil {
			continue
		}
		m := &mover{c: c, moved: map[string]bool{}, movedFields: map[string]bool{}}
		m.enter()
		for _, p := range fn.Decl.Params {
			if p.Name != "" {
				m.declare(p.Name)
			}
		}
		m.block(fn.Decl.Body)
		m.exit()
	}
}

// --- scope bookkeeping ----------------------------------------------------

func (m *mover) enter() { m.frames = append(m.frames, map[string]moveState{}) }

func (m *mover) exit() {
	f := m.frames[len(m.frames)-1]
	for name, st := range f {
		if st.had {
			m.moved[name] = st.val
		} else {
			delete(m.moved, name)
		}
	}
	m.frames = m.frames[:len(m.frames)-1]
}

func (m *mover) declare(name string) {
	if name == "" || name == "_" {
		return
	}
	f := m.frames[len(m.frames)-1]
	if _, ok := f[name]; !ok {
		val, had := m.moved[name]
		f[name] = moveState{val, had}
	}
	m.moved[name] = false
}

// moveSnapshot is the whole move state at one point: which bindings are gone,
// and which field paths were taken out of bindings that are still live. Both
// halves have to travel together through branch joins — a field moved only in
// one arm of an `if` must stay moved after the join.
type moveSnapshot struct {
	moved map[string]bool
	paths map[string]bool
}

func (m *mover) snapshot() moveSnapshot {
	return moveSnapshot{moved: cloneMap(m.moved), paths: cloneMap(m.movedFields)}
}

func (s moveSnapshot) clone() moveSnapshot {
	return moveSnapshot{moved: cloneMap(s.moved), paths: cloneMap(s.paths)}
}

func (m *mover) restore(s moveSnapshot) {
	m.moved = s.moved
	m.movedFields = s.paths
}

// union joins two paths: a value (or field) is moved if it was moved on either.
func unionMoves(a, b moveSnapshot) moveSnapshot {
	out := moveSnapshot{moved: map[string]bool{}, paths: map[string]bool{}}
	for k, v := range a.moved {
		if v {
			out.moved[k] = true
		}
	}
	for k, v := range b.moved {
		if v {
			out.moved[k] = true
		}
	}
	for k, v := range a.paths {
		if v {
			out.paths[k] = true
		}
	}
	for k, v := range b.paths {
		if v {
			out.paths[k] = true
		}
	}
	return out
}

// clearPaths forgets every field record below a binding, for when the binding
// itself is moved or re-initialized: `p` being gone makes `p.a` irrelevant.
func (m *mover) clearPaths(base string) {
	for k := range m.movedFields {
		if k == base || strings.HasPrefix(k, base+".") || strings.HasPrefix(k, base+"[") {
			delete(m.movedFields, k)
		}
	}
}

// below reports whether path is a strict descendant of base ("p" contains
// "p.a" and "p[0]").
func below(path, base string) bool {
	return strings.HasPrefix(path, base+".") || strings.HasPrefix(path, base+"[")
}

// --- patterns -------------------------------------------------------------

func (m *mover) declarePat(p ast.Pattern) {
	switch pt := p.(type) {
	case *ast.BindPat:
		m.declare(pt.Name)
	case *ast.OrPat:
		for _, alt := range pt.Alts {
			m.declarePat(alt)
		}
	case *ast.RangePat:
		// binds nothing
	case *ast.PathPat:
		for _, sub := range pt.Sub {
			m.declarePat(sub)
		}
		for _, fp := range pt.Fields {
			if fp.Pat != nil {
				m.declarePat(fp.Pat)
			} else {
				m.declare(fp.Name)
			}
		}
	}
}

// --- statements -----------------------------------------------------------

func (m *mover) block(b *ast.Block) {
	if b == nil {
		return
	}
	m.enter()
	for _, s := range b.Stmts {
		if m.diverged {
			break // unreachable after a return/break/continue
		}
		m.stmt(s)
	}
	if b.Tail != nil && !m.diverged {
		m.consume(b.Tail)
	}
	m.exit()
}

func (m *mover) stmt(s ast.Stmt) {
	switch st := s.(type) {
	case *ast.LetStmt:
		if st.Val != nil {
			m.consume(st.Val)
		}
		m.declarePat(st.Pat)
	case *ast.ExprStmt:
		m.use(st.X)
	case *ast.DeferStmt:
		// Checked here, at the point of the `defer`: a deferred expression
		// may not use a value that gets moved before the scope exits.
		m.use(st.X)
	}
}

// --- expressions ----------------------------------------------------------

// use evaluates e as a read. Moved variables used here are errors.
func (m *mover) use(e ast.Expr) {
	switch x := e.(type) {
	case nil:
		return
	case *ast.IdentExpr:
		if m.moved[x.Name] {
			m.c.errf(x.Sp, "E0382", "use of moved value `%s`", x.Name)
			m.moved[x.Name] = false // suppress cascading errors
			m.clearPaths(x.Name)
			return
		}
		// Using the value as a whole while a field of it is gone would copy the
		// dangling field, so it is the same error spelled differently.
		if m.partlyMoved(x.Name) {
			m.c.errf(x.Sp, "E0382", "use of partially moved value `%s`", x.Name)
			m.clearPaths(x.Name)
		}
	case *ast.PathExpr, *ast.LiteralExpr:
	case *ast.BinExpr:
		m.use(x.L)
		m.use(x.R)
	case *ast.UnExpr:
		m.use(x.X)
	case *ast.CastExpr:
		m.use(x.X)
	case *ast.FieldExpr:
		// Reading `p.a` after `p.a` was moved is an error; reading `p.b` after
		// `p.a` was moved is fine. When the receiver is a borrow or an index the
		// path lookup simply fails and the read stays unchecked.
		if path, ok := placePath(x); ok {
			if m.pathMoved(path) {
				m.c.errf(x.Span(), "E0382", "use of moved value `%s`", path)
				m.clearPaths(path)
				return
			}
			if m.partlyMoved(path) {
				m.c.errf(x.Span(), "E0382", "use of partially moved value `%s`", path)
				m.clearPaths(path)
				return
			}
		}
		m.useRecv(x.Recv)
	case *ast.IndexExpr:
		// Reading `v[1]` after `v[0]` was moved is legal: it names a different
		// element, so the container is read through useRecv, not used whole.
		if path, ok := placePath(x); ok {
			if m.pathMoved(path) {
				m.c.errf(x.Sp, "E0382", "use of moved value `%s`", path)
				m.clearPaths(path)
				return
			}
			if m.partlyMoved(path) {
				m.c.errf(x.Sp, "E0382", "use of partially moved value `%s`", path)
				m.clearPaths(path)
				return
			}
		}
		m.use(x.Index)
		m.useRecv(x.Recv)
	case *ast.SliceExpr:
		m.use(x.Recv)
		if x.Low != nil {
			m.use(x.Low)
		}
		if x.High != nil {
			m.use(x.High)
		}
	case *ast.ArrayLitExpr:
		if x.Repeat {
			m.use(x.Count)
		}
		if x.Value != nil {
			m.use(x.Value)
		}
		for _, el := range x.Elems {
			m.use(el)
		}
	case *ast.LambdaExpr:
		// The body can read anything the closure captured; a capture of an
		// owning value then moves that value into the environment, so the
		// enclosing function cannot use it afterwards. A `return` inside the
		// closure ends the closure's path, not the enclosing one.
		//
		// The closure's parameters and locals live in their own scope. Check
		// the body in a fresh frame and then restore the enclosing move state:
		// otherwise moving a parameter (e.g. a `fold` accumulator returned from
		// the body) would leave a same-named binding in a later closure or in
		// the enclosing function looking moved. Captures are applied explicitly
		// below, so those moves still escape into the enclosing function.
		outerDiverged := m.diverged
		outerState := m.snapshot()
		m.enter()
		for _, p := range x.Params {
			m.declare(p.Name)
		}
		m.use(x.Body)
		m.exit()
		m.restore(outerState)
		m.diverged = outerDiverged
		if cl := m.c.info.Closures[x]; cl != nil {
			for _, cap := range cl.Captures {
				// Only the closure that reads the variable moves it; the
				// enclosing ones carry a copy so they can build the inner one.
				if !cap.Direct || cap.Ty == nil || cap.Ty.IsCopy() {
					continue
				}
				if m.moved[cap.Name] {
					m.c.errf(x.Sp, "E0382", "use of moved value `%s`", cap.Name)
					continue
				}
				m.moved[cap.Name] = true
			}
		}
	case *ast.StructLitExpr:
		for _, fi := range x.Fields {
			m.use(fi.Val)
		}
	case *ast.TupleExpr:
		for _, el := range x.Elems {
			m.use(el)
		}
	case *ast.CallExpr:
		m.call(x)
	case *ast.MethodCallExpr:
		m.methodCall(x)
	case *ast.AssignExpr:
		m.assign(x)
	case *ast.IfExpr:
		m.ifExpr(x)
	case *ast.MatchExpr:
		m.matchExpr(x)
	case *ast.LoopExpr:
		m.loop(x)
	case *ast.Block:
		m.block(x)
	case *ast.JumpExpr:
		if x.Val != nil {
			m.consume(x.Val)
		}
		m.diverged = true // return/break/continue ends this path
	case *ast.TryExpr:
		// `?` consumes its operand, which the desugared match takes by value.
		m.consume(x.X)
	case *ast.InterpStrExpr:
		// Interpolation reads (borrows) its values; it never moves them.
		for _, part := range x.Parts {
			m.use(part)
		}
	case *ast.NamedArgExpr:
		m.use(x.Val)
	}
}

// useRecv reads the receiver of a field selection. It differs from use() in one
// way that matters: selecting `p.b` out of a binding whose `p.a` has been moved
// is legal, so a partly moved binding is not an error here. A binding that is
// entirely gone, or the very field being selected, still is.
func (m *mover) useRecv(e ast.Expr) {
	switch x := e.(type) {
	case *ast.IdentExpr:
		if m.moved[x.Name] {
			m.c.errf(x.Sp, "E0382", "use of moved value `%s`", x.Name)
			m.moved[x.Name] = false
			m.clearPaths(x.Name)
		}
	case *ast.FieldExpr, *ast.IndexExpr:
		// The place being read may be gone, or be missing one of its own parts;
		// its receiver (a live sibling field, the container) is what remains
		// readable.
		if path, ok := placePath(x); ok {
			if m.pathMoved(path) {
				m.c.errf(x.Span(), "E0382", "use of moved value `%s`", path)
				m.clearPaths(path)
				return
			}
			if m.partlyMoved(path) {
				m.c.errf(x.Span(), "E0382", "use of partially moved value `%s`", path)
				m.clearPaths(path)
				return
			}
		}
		switch y := x.(type) {
		case *ast.FieldExpr:
			m.useRecv(y.Recv)
		case *ast.IndexExpr:
			m.use(y.Index)
			m.useRecv(y.Recv)
		}
	default:
		m.use(e)
	}
}

// partlyMoved reports whether some — but not all — of a binding's fields have
// been taken. Moving or reading the binding afterwards would duplicate what was
// already moved, which is exactly the double free the checker exists to stop.
func (m *mover) partlyMoved(base string) bool {
	for k := range m.movedFields {
		if below(k, base) {
			return true
		}
	}
	return false
}

// placePath flattens a place expression — a chain of field selections rooted at
// a local binding — into one dotted path ("p.inner.name"). Anything else (an
// index, a call result, a dereference) has no stable name, so it reports false
// and the move is simply not tracked; the checker stays permissive rather than
// inventing an error for a place it cannot name.
func placePath(e ast.Expr) (string, bool) {
	switch x := e.(type) {
	case *ast.IdentExpr:
		return x.Name, true
	case *ast.FieldExpr:
		inner, ok := placePath(x.Recv)
		if !ok {
			return "", false
		}
		return inner + "." + x.Field, true
	case *ast.IndexExpr:
		// `parts[0]`, `parts[1]` are distinct places. A literal index is named
		// by its value; a computed one has no stable name and is not tracked.
		idx, ok := intIndex(x.Index)
		if !ok {
			return "", false
		}
		inner, ok := placePath(x.Recv)
		if !ok {
			return "", false
		}
		return inner + "[" + idx + "]", true
	}
	return "", false
}

// intIndex renders a literal index as a path component. Only an integer literal
// qualifies: a variable index would need a different path per value, and two
// different variables could name the same element.
func intIndex(e ast.Expr) (string, bool) {
	l, ok := e.(*ast.LiteralExpr)
	if !ok || l.Kind != token.KindInteger {
		return "", false
	}
	return l.Text, true
}

// pathMoved reports whether some prefix of path (including path itself) has
// been moved. Moving `p` invalidates `p.a`; moving `p.a` invalidates `p.a` but
// leaves `p.b` readable.
func (m *mover) pathMoved(path string) bool {
	if m.movedFields[path] {
		return true
	}
	for i := 0; i < len(path); i++ {
		// Only cut at separator boundaries — before a `.` or at a `[` — so `pa`
		// is never treated as a prefix of `p.a.b`.
		if (path[i] == '.' || path[i] == '[') && m.movedFields[path[:i]] {
			return true
		}
	}
	return false
}

// movePath records that path was moved out, and drops every record below it:
// once `p` is gone, whether `p.a` was taken earlier no longer matters.
func (m *mover) movePath(path string) {
	if m.movedFields == nil {
		m.movedFields = map[string]bool{}
	}
	for k := range m.movedFields {
		if k == path || below(k, path) {
			delete(m.movedFields, k)
		}
	}
	m.movedFields[path] = true
}

// consume evaluates e and moves out of it if it names a non-Copy place.
func (m *mover) consume(e ast.Expr) {
	switch x := e.(type) {
	case *ast.IdentExpr:
		t := m.c.info.TypeOf(x)
		if t != nil && !t.IsCopy() {
			if m.moved[x.Name] {
				m.c.errf(x.Sp, "E0382", "use of moved value `%s`", x.Name)
				return
			}
			if m.partlyMoved(x.Name) {
				m.c.errf(x.Sp, "E0382", "use of partially moved value `%s`", x.Name)
				m.clearPaths(x.Name)
				return
			}
			m.moved[x.Name] = true
			m.clearPaths(x.Name)
			return
		}
		m.use(e)
	case *ast.FieldExpr:
		path, named := placePath(x)
		if named && m.pathMoved(path) {
			m.c.errf(x.Sp, "E0382", "use of moved value `%s`", path)
			m.clearPaths(path)
			return
		}
		// Taking a whole field after one of its own fields was taken would put
		// that field's owner in two places at once.
		if named && m.partlyMoved(path) {
			m.c.errf(x.Sp, "E0382", "use of partially moved value `%s`", path)
			m.clearPaths(path)
			return
		}
		m.useRecv(x.Recv)
		if t := m.c.info.TypeOf(x); t != nil && !t.IsCopy() && named {
			m.movePath(path)
		}
	case *ast.IndexExpr:
		path, named := placePath(x)
		if named && m.pathMoved(path) {
			m.c.errf(x.Sp, "E0382", "use of moved value `%s`", path)
			m.clearPaths(path)
			return
		}
		if named && m.partlyMoved(path) {
			m.c.errf(x.Sp, "E0382", "use of partially moved value `%s`", path)
			m.clearPaths(path)
			return
		}
		m.use(x.Index)
		m.useRecv(x.Recv)
		if t := m.c.info.TypeOf(x); t != nil && !t.IsCopy() {
			if named {
				// `v[0]` takes one element; `v[1]` stays readable. Without a
				// literal index there is no stable path, so the container is
				// treated as moved — conservative, never wrong.
				m.movePath(path)
			} else if base, ok := x.Recv.(*ast.IdentExpr); ok {
				m.moved[base.Name] = true
			}
		}
	case *ast.SliceExpr:
		m.use(x.Recv)
		if x.Low != nil {
			m.use(x.Low)
		}
		if x.High != nil {
			m.use(x.High)
		}
	case *ast.ArrayLitExpr:
		// Each element is moved into the array, matching codegen.
		if x.Repeat {
			m.use(x.Count)
			if x.Value != nil {
				m.consume(x.Value)
			}
			return
		}
		for _, el := range x.Elems {
			m.consume(el)
		}
	case *ast.StructLitExpr:
		for _, fi := range x.Fields {
			if fi.Val != nil {
				m.consume(fi.Val)
			}
		}
	case *ast.TupleExpr:
		for _, el := range x.Elems {
			m.consume(el)
		}
	default:
		m.use(e)
	}
}

func (m *mover) call(x *ast.CallExpr) {
	// A tuple-struct construction moves each non-Copy argument into a field.
	if st := m.c.info.TupleCtors[x]; st != nil {
		for i, a := range x.Args {
			if i < len(st.Fields) && !st.Fields[i].Ty.IsCopy() {
				m.consume(a)
			} else {
				m.use(a)
			}
		}
		return
	}
	fn := m.c.info.Resolved[x]
	for i, a := range x.Args {
		if fn != nil && i < len(fn.Params) && !fn.Params[i].IsCopy() {
			m.consume(a)
		} else {
			m.use(a)
		}
	}
}

// builtinMoves checks a call to a method the compiler implements rather than
// the library (`Vec::push`, `HashMap::insert`, ...). Those never resolve to a
// declaration, so there is no signature to read ownership from; without this
// the mover treated their arguments as reads and `v.push(s); println(s)` handed
// codegen a String it had already moved out. It reports whether the call was a
// builtin it handled.
func (m *mover) builtinMoves(x *ast.MethodCallExpr) bool {
	recv := types.Deref(m.c.info.TypeOf(x.Recv))
	if recv == nil {
		return false
	}
	switch recv.Kind {
	case types.VecKind:
		if _, ok := vecMethods[x.Name]; !ok {
			return false
		}
		m.use(x.Recv)
		switch x.Name {
		case "push":
			if len(x.Args) == 1 {
				m.consume(x.Args[0])
			}
		case "insert":
			if len(x.Args) == 2 {
				m.use(x.Args[0])
				m.consume(x.Args[1])
			}
		case "fold":
			// The initial accumulator moves in; the rest are reads.
			if len(x.Args) > 0 {
				m.consume(x.Args[0])
			}
			for _, a := range x.Args[1:] {
				m.use(a)
			}
		default:
			// A lookup, an index or a closure receives the element by
			// reference or copies it, so nothing is moved.
			for _, a := range x.Args {
				m.use(a)
			}
		}
		return true
	case types.MapKind:
		if _, ok := mapMethods[x.Name]; !ok {
			return false
		}
		m.use(x.Recv)
		switch x.Name {
		case "insert":
			if len(x.Args) == 2 {
				m.consume(x.Args[0])
				m.consume(x.Args[1])
			}
		case "remove", "get":
			// `remove` hands the key to the table; the returned payload is a
			// fresh value, so the key is the only argument that moves.
			if len(x.Args) == 1 {
				m.consume(x.Args[0])
			}
		default:
			for _, a := range x.Args {
				m.use(a)
			}
		}
		return true
	}
	return false
}

func (m *mover) methodCall(x *ast.MethodCallExpr) {
	// `Option`/`Result` extractors are desugared to a `match` that takes the
	// receiver by value, so they move it; the tag tests (`is_ok`, `is_some`)
	// only read the discriminant. Without this, `v.unwrap()` could be written
	// twice and both results would own the same payload.
	if _, tagTest := m.c.info.PreludeTag[x]; tagTest {
		m.use(x.Recv)
		for _, a := range x.Args {
			m.use(a)
		}
		return
	}
	if _, extract := m.c.info.PreludeMatches[x]; extract {
		m.consume(x.Recv)
		for _, a := range x.Args {
			m.consume(a)
		}
		return
	}
	fn := m.c.info.Resolved[x]
	if fn == nil && m.builtinMoves(x) {
		return
	}
	if fn != nil && fn.Self != nil && !fn.Self.ByRef {
		m.consume(x.Recv) // by-value receiver: moves
	} else {
		m.use(x.Recv) // `&self` / `&mut self`, or unresolved
	}
	for i, a := range x.Args {
		pi := i
		if fn != nil && fn.Self != nil {
			pi = i + 1
		}
		if fn != nil && pi < len(fn.Params) && !fn.Params[pi].IsCopy() {
			m.consume(a)
		} else {
			m.use(a)
		}
	}
}

func (m *mover) assign(x *ast.AssignExpr) {
	if x.Op != token.KindEq {
		// Read-modify-write: both sides are read.
		m.use(x.Lhs)
		m.use(x.Rhs)
		return
	}
	m.consume(x.Rhs)
	switch l := x.Lhs.(type) {
	case *ast.IdentExpr:
		m.moved[l.Name] = false // reinitialized
		m.clearPaths(l.Name)    // and so are its fields
	case *ast.FieldExpr:
		// The receiver must still be readable, but the field being written can
		// itself have been moved out: `p.a = v` reinitializes `p.a`, so it is a
		// legal repair, not a use of the moved field.
		if path, ok := placePath(l); ok {
			// Writing the field replaces whatever was inside it, so records for
			// fields below it no longer describe the value.
			m.clearPaths(path)
		}
		m.useRecv(l.Recv)
	case *ast.IndexExpr:
		m.use(l.Recv)
		m.use(l.Index)
	case *ast.SliceExpr:
		m.use(l.Recv)
		if l.Low != nil {
			m.use(l.Low)
		}
		if l.High != nil {
			m.use(l.High)
		}
	default:
		m.use(x.Lhs)
	}
}

func (m *mover) ifExpr(x *ast.IfExpr) {
	m.use(x.Cond)
	before := m.snapshot()

	m.restore(before.clone())
	m.diverged = false
	m.block(x.Then)
	thenDiverged := m.diverged
	thenState := m.snapshot()

	elseState := before
	elseDiverged := false
	if x.Else != nil {
		m.restore(before.clone())
		m.diverged = false
		m.use(x.Else)
		elseDiverged = m.diverged
		elseState = m.snapshot()
	}
	// A branch that returns/breaks leaves the enclosing path, so its moves
	// are not part of the join: only paths that continue can carry them on.
	if thenDiverged {
		thenState = before.clone()
	}
	if elseDiverged {
		elseState = before.clone()
	}
	m.restore(unionMoves(thenState, elseState))
	m.diverged = thenDiverged && x.Else != nil && elseDiverged
}

func (m *mover) matchExpr(x *ast.MatchExpr) {
	// A match takes its scrutinee by value only when it owns heap resources
	// (mirroring codegen): otherwise it is merely read, so a no-payload enum
	// can be matched again, and matching a field does not move its container.
	if t := m.c.info.TypeOf(x.Scrutinee); t != nil && t.NeedsDrop() && !m.c.info.PlaceThroughBorrow(x.Scrutinee) {
		m.consume(x.Scrutinee)
	} else {
		m.use(x.Scrutinee)
	}
	before := m.snapshot()
	result := before
	for _, arm := range x.Arms {
		m.restore(before.clone())
		m.diverged = false
		m.enter()
		m.declarePat(arm.Pat)
		if arm.Guard != nil {
			m.use(arm.Guard)
		}
		m.use(arm.Body)
		if !m.diverged { // an arm that returns carries no state onward
			result = unionMoves(result, m.snapshot())
		}
		m.exit()
	}
	m.restore(result)
	m.diverged = false
}

func (m *mover) loop(x *ast.LoopExpr) {
	// `break`/`continue` end the iteration, not the enclosing path, so the
	// body is walked with divergence cleared and the flag is restored after.
	outerDiverged := m.diverged
	m.diverged = false
	defer func() { m.diverged = outerDiverged }()
	before := m.snapshot()
	switch x.Kind {
	case token.KindFor:
		m.use(x.Iter)
		before = m.snapshot()
		m.enter()
		m.declarePat(x.Pat)
		m.block(x.Body)
		after := m.snapshot()
		m.exit()
		m.restore(unionMoves(before, after))
	default:
		if x.Cond != nil {
			m.use(x.Cond)
			before = m.snapshot()
		}
		m.block(x.Body)
		after := m.snapshot()
		m.restore(unionMoves(before, after))
	}
}

func cloneMap(s map[string]bool) map[string]bool {
	cp := make(map[string]bool, len(s))
	for k, v := range s {
		cp[k] = v
	}
	return cp
}
