package c

// The bounds-fact analyser decides which index checks are provably dead. A
// fact records a range that holds for an index local at the current point of
// emission; an index whose local is covered by a live fact, and whose receiver
// is at least as long as the fact's bound, is emitted without `zx_bounds`.
//
// Soundness rests on three rules:
//
//   - A fact about an index local `i` says `0 <= i < hi`. The lower bound is
//     only ever proven by a constant `lo >= 0` (a `for` range) or by the
//     unsigned type of `i` (a guard), so a negative index is never elided.
//   - A fact about a length local `s` (a shared slice, array, `&Vec` or owned
//     `Vec`) holds only until `s` or the index is written, mutably borrowed, or
//     handed to a method that may resize it. Every loop kills the facts that
//     its body may invalidate before the body is emitted, so a write that
//     happens later in the body, on a later iteration, is still seen.
//   - A cast between the index and the array position is looked through only
//     when the target type can hold every index the fact allows, so `i as u8`
//     never wraps an in-range index into an out-of-range one.
//
// Anything the analyser does not understand produces no fact, which only means
// the check stays.

import (
	"zexi/internal/ast"
	"zexi/internal/token"
	"zexi/internal/types"
)

// boundsFact records a proven range for an index local. The index is in
// `[0, hi)` while the fact is live (hasHi); when sliceC is set it is also in
// `[0, len)` of the local whose C name is sliceC.
type boundsFact struct {
	cvar   string
	hi     int64
	hasHi  bool
	sliceC string
	dead   bool
}

// pushCondFacts records the ranges a condition proves when it is true, for the
// body it guards. The caller truncates boundsFacts to its mark afterwards.
func (g *gen) pushCondFacts(cond ast.Expr) {
	g.boundsFacts = append(g.boundsFacts, g.condFacts(cond)...)
}

// condFacts collects the facts implied by `i < n` and `i <= n` conjuncts of a
// condition. `i` must be an unsigned local so that the lower bound is free.
func (g *gen) condFacts(cond ast.Expr) []boundsFact {
	bin, ok := cond.(*ast.BinExpr)
	if !ok {
		return nil
	}
	if bin.Op == token.KindAmpAmp {
		return append(g.condFacts(bin.L), g.condFacts(bin.R)...)
	}
	if bin.Op != token.KindLt && bin.Op != token.KindLe {
		return nil
	}
	id, ok := bin.L.(*ast.IdentExpr)
	if !ok {
		return nil
	}
	if t := g.info.TypeOf(bin.L); t == nil || !t.Kind.IsInt() || t.Kind.IsSigned() {
		return nil
	}
	cvar, ok := g.lookupLocal(id.Name)
	if !ok {
		return nil
	}
	if v, ok := g.constInt(bin.R); ok {
		if bin.Op == token.KindLe {
			if v == maxInt64 {
				return nil
			}
			v++
		}
		if v < 0 {
			return nil
		}
		return []boundsFact{{cvar: cvar, hi: v, hasHi: true}}
	}
	if bin.Op != token.KindLt {
		return nil
	}
	_, c, hi, hasHi, ok := g.lenFact(bin.R)
	if !ok {
		return nil
	}
	if hasHi {
		return []boundsFact{{cvar: cvar, hi: hi, hasHi: true}}
	}
	return []boundsFact{{cvar: cvar, sliceC: c}}
}

// lenFact interprets `x.len()` (or `len(x)`) over a local `x` whose length can
// bound an index. It returns the source name of `x`, its C name for runtime
// lengths, or the constant size for a fixed array.
func (g *gen) lenFact(e ast.Expr) (name, c string, hi int64, hasHi bool, ok bool) {
	recv, isLen := sliceLenArg(e)
	if !isLen {
		return "", "", 0, false, false
	}
	id, isId := recv.(*ast.IdentExpr)
	if !isId {
		return "", "", 0, false, false
	}
	t := g.info.TypeOf(recv)
	if t == nil {
		return "", "", 0, false, false
	}
	switch {
	case t.Kind == types.Array:
		return id.Name, "", t.Len, true, true
	case t.Kind == types.Ref && t.Elem != nil && t.Elem.Kind == types.Array:
		return id.Name, "", t.Elem.Len, true, true
	}
	shared := t.Kind == types.Slice || t.Kind == types.VecKind ||
		(t.Kind == types.Ref && !t.Mut && t.Elem != nil &&
			(t.Elem.Kind == types.Slice || t.Elem.Kind == types.VecKind))
	if !shared {
		return "", "", 0, false, false
	}
	cn, found := g.lookupLocal(id.Name)
	if !found {
		return "", "", 0, false, false
	}
	return id.Name, cn, 0, false, true
}

// rangeFact returns the fact a `for cvar in rng` loop proves for its body, or
// false when the body may change the length the range is bounded by. The loop
// variable itself is a fresh copy of the counter each iteration, so writes to
// it cannot reach the next iteration and are handled by killing the fact.
func (g *gen) rangeFact(rng *ast.BinExpr, cvar string, written map[string]bool) (boundsFact, bool) {
	if lo, ok := g.constInt(rng.L); !ok || lo < 0 {
		return boundsFact{}, false
	}
	f := boundsFact{cvar: cvar}
	if rng.Op == token.KindDotDotEq {
		v, ok := g.constInt(rng.R)
		if !ok || v == maxInt64 {
			return boundsFact{}, false
		}
		f.hi, f.hasHi = v+1, true
		return f, true
	}
	if v, ok := g.constInt(rng.R); ok {
		f.hi, f.hasHi = v, true
		return f, true
	}
	name, c, hi, hasHi, ok := g.lenFact(rng.R)
	if !ok || written[name] {
		return boundsFact{}, false
	}
	if hasHi {
		f.hi, f.hasHi = hi, true
	} else {
		f.sliceC = c
	}
	return f, true
}

// indexInRange reports whether the index expression is a local whose live fact
// covers the receiver. recvTy is the receiver type, recvC the C name of a local
// receiver (or "" when the receiver is not a local).
func (g *gen) indexInRange(idx ast.Expr, recvTy *types.Type, recvC string) bool {
	base := idx
	var casts []*types.Type
	for {
		c, ok := base.(*ast.CastExpr)
		if !ok {
			break
		}
		casts = append(casts, g.info.TypeOf(c))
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
	arrLen := int64(-1)
	switch {
	case recvTy != nil && recvTy.Kind == types.Array:
		arrLen = recvTy.Len
	case recvTy != nil && (recvTy.Kind == types.Ref || recvTy.Kind == types.Ptr) &&
		recvTy.Elem != nil && recvTy.Elem.Kind == types.Array:
		arrLen = recvTy.Elem.Len
	}
	for i := len(g.boundsFacts) - 1; i >= 0; i-- {
		f := &g.boundsFacts[i]
		if f.dead || f.cvar != cvar {
			continue
		}
		var top int64 // the largest index value the fact allows
		switch {
		case f.hasHi:
			top = f.hi - 1
		case f.sliceC != "":
			top = maxInt64
		default:
			continue
		}
		if !castsPreserve(casts, top) {
			continue
		}
		switch {
		case arrLen >= 0:
			// A slice-length fact says nothing about an array (the slice may
			// view a different object), so only a constant range counts.
			if f.hasHi && f.hi <= arrLen {
				return true
			}
		case recvC != "" && f.sliceC == recvC:
			return true
		}
	}
	return false
}

// castsPreserve reports whether every cast target can represent every index
// value in [0, top].
func castsPreserve(casts []*types.Type, top int64) bool {
	for _, t := range casts {
		if t == nil || !intHolds(t.Kind, top) {
			return false
		}
	}
	return true
}

// intHolds reports whether the integer kind k can represent the value n >= 0.
func intHolds(k types.Kind, n int64) bool {
	switch k {
	case types.I8:
		return n <= 127
	case types.I16:
		return n <= 32767
	case types.I32:
		return n <= 2147483647
	case types.U8:
		return n <= 255
	case types.U16:
		return n <= 65535
	case types.U32:
		return n <= 4294967295
	case types.I64, types.Isize, types.U64, types.Usize:
		return true
	}
	return false
}

// writtenNames returns the source names a subtree may write: assigned locals,
// `&mut` borrows, and receivers of methods that may mutate (everything except
// the read-only `len` and `is_empty`). An element write is not a write to the
// local that holds the array or Vec, because it cannot change a length.
func writtenNames(root any) map[string]bool {
	out := map[string]bool{}
	ast.Walk(root, func(e ast.Expr) {
		var target ast.Expr
		switch x := e.(type) {
		case *ast.AssignExpr:
			target = x.Lhs
		case *ast.UnExpr:
			if x.Mut {
				target = x.X
			}
		case *ast.MethodCallExpr:
			if !readOnlyMethod(x.Name) {
				target = x.Recv
			}
		}
		if target == nil {
			return
		}
		if n := writeRoot(target); n != "" {
			out[n] = true
		}
	})
	return out
}

// readOnlyMethod names the methods that never change a receiver's length.
func readOnlyMethod(name string) bool {
	return name == "len" || name == "is_empty"
}

// writeRoot returns the local a write through e changes, or "" for an element
// write, which changes no length and no index.
func writeRoot(e ast.Expr) string {
	if _, ok := e.(*ast.IndexExpr); ok {
		return ""
	}
	return placeRoot(e)
}

// placeRoot returns the local at the root of a place expression.
func placeRoot(e ast.Expr) string {
	for {
		switch x := e.(type) {
		case *ast.IdentExpr:
			return x.Name
		case *ast.FieldExpr:
			e = x.Recv
		case *ast.IndexExpr:
			e = x.Recv
		case *ast.UnExpr:
			if x.Op != token.KindStar {
				return ""
			}
			e = x.X
		default:
			return ""
		}
	}
}

// killWrite invalidates every fact about the local that a write to e changes.
func (g *gen) killWrite(e ast.Expr) {
	if n := writeRoot(e); n != "" {
		g.killBoundsNamed(n)
	}
}

// killWritten invalidates the facts about each named local in written. A loop
// calls it before emitting its body, so that a write later in the body, seen
// again on a later iteration, cannot leave a stale fact in force.
func (g *gen) killWritten(written map[string]bool) {
	for n := range written {
		g.killBoundsNamed(n)
	}
}

// killBoundsNamed marks dead every live fact that mentions the local `name`,
// resolved in the current scope.
func (g *gen) killBoundsNamed(name string) {
	c, ok := g.lookupLocal(name)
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
