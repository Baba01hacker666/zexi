package sema

import (
	"slices"
	"zexi/internal/ast"
	"zexi/internal/token"
	"zexi/internal/types"
)

// This file implements the borrow checker. It is the second half of the memory
// model: the move checker in own.go answers "is this value still here?", and
// this pass answers "is the value this reference points at still here?".
//
// The rules are lexical and intra-function, and they are deliberately
// conservative: a program that passes may still misuse a reference in ways the
// pass cannot see (the reference is stored in a container, handed to a
// function that keeps it, or created inside a closure body), but the everyday
// mistakes are rejected:
//
//   E0515  returning a reference to a local (or to a local's field or element)
//   E0597  storing a reference in a place that outlives what it borrows
//   E0499  mutating a value while a reference derived from it is still used
//
// A "loan" is one reference and the value it points at. Its owner is the local
// whose storage the reference points into; its holder is the binding the
// reference is stored in, if any. Loans are collected during a source-order
// walk of the body and judged afterwards, so a holder that is read for the last
// time before the mutation happened is not a conflict (a small slice of the
// non-lexical lifetimes Rust infers).

// borrowBinding is one local binding in the walk.
type borrowBinding struct {
	name string
	sp   token.Span
	// chain is the stack of blocks that enclose the declaration, outermost
	// first. A binding is alive only while the walk is inside a block it
	// encloses, which is what isPrefix tests.
	chain []int
	// loops are the loops the declaration sits in. A loop that contains the
	// declaration runs it afresh each time, so a read of this binding cannot
	// repeat across that loop's iterations.
	loops []int
	off   token.Pos
	// t is the binding's type, when the walk knows it. A binding that only
	// holds a borrow (`Option<&T>`, a struct with a reference field) is not a
	// borrow itself, but its value still points somewhere.
	t *types.Type
	// param marks a function parameter. A parameter's storage is the caller's
	// (or a copy of it), and without lifetime annotations a borrow of one
	// cannot be told apart from a borrow of something the caller owns, so
	// parameters are not treated as owners here; see checkBorrows.
	param bool
	// borrow is set when the binding's own type is a reference or pointer: such
	// a binding borrows rather than owns, so what it points at is roots.
	borrow bool
	roots  map[*borrowBinding]bool
	// reads records where the binding is read, so a loan that is never read
	// again can be considered dead.
	reads []borrowRead
}

// borrowRead is one read of a binding: its source offset and the loops that
// enclose it. A read is repeated on every iteration of the innermost loop, so a
// mutation inside the same loop may come before it in source order and still
// happen after it at run time.
type borrowRead struct {
	off   token.Pos
	loops []int
	chain []int
}

// borrowPlace is a place expression's base: the binding that owns the storage.
type borrowLoan struct {
	owner *borrowBinding
	// holder is the binding the reference was stored in, or nil when it was
	// stored somewhere this pass does not follow (a field, an element, a
	// return, a global).
	holder *borrowBinding
	sp     token.Span // where the reference is made
	off    token.Pos
}

// borrowMutation is one place that is written to.
type borrowMutation struct {
	b     *borrowBinding
	sp    token.Span
	off   token.Pos
	loops []int
	chain []int
}

// borrowReturn is one `return`, with the values its operand borrows from.
type borrowReturn struct {
	roots map[*borrowBinding]bool
	value ast.Expr
}

type borrowChecker struct {
	c     *checker
	fn    *Fn
	scope []map[string]*borrowBinding
	// chain is the current block stack and nextBlock hands out block ids.
	chain     []int
	nextBlock int
	nextLoop  int
	loops     []int
	// loopScopes holds the block chain of each enclosing loop body, so a
	// `break` can tell whether its value borrows something the loop owns.
	loopScopes [][]int
	// deferDepth counts enclosing `defer` bodies: their expression runs at
	// scope exit, so a read there is later than any read in the block.
	deferDepth int

	loans     []borrowLoan
	mutations []borrowMutation
	returns   []borrowReturn
}

// checkBorrows runs the borrow checker over every function with a body.
func (c *checker) checkBorrows() {
	for _, fn := range c.info.FnOrder {
		if fn.Decl.Body == nil || c.info.CBody[fn.Decl] != nil {
			continue
		}
		b := &borrowChecker{c: c, fn: fn}
		b.enter()
		for i, p := range fn.Decl.Params {
			if p.Name == "" || p.Name == "_" {
				continue
			}
			var t *types.Type
			if i < len(fn.Params) {
				t = fn.Params[i]
			}
			binding := b.declare(p.Name, p.Sp, t)
			binding.param = true
			if p.Self && t != nil && (t.Kind == types.Ref || t.Kind == types.Ptr) {
				binding.borrow = true
			}
		}
		// The body's tail is the function's return value, so it is judged by
		// the return rule rather than by the block rule.
		b.enter()
		for _, st := range fn.Decl.Body.Stmts {
			b.stmt(st)
		}
		if tail := fn.Decl.Body.Tail; tail != nil {
			b.expr(tail)
			b.returns = append(b.returns, borrowReturn{roots: b.rootsOf(tail), value: tail})
		}
		b.exit()
		b.report()
	}
}

// --- scopes ---------------------------------------------------------------

func (b *borrowChecker) enter() { b.scope = append(b.scope, map[string]*borrowBinding{}) }

func (b *borrowChecker) exit() { b.scope = b.scope[:len(b.scope)-1] }

func (b *borrowChecker) lookup(name string) *borrowBinding {
	for i := len(b.scope) - 1; i >= 0; i-- {
		if bind, ok := b.scope[i][name]; ok {
			return bind
		}
	}
	return nil
}

// declare registers a new binding in the innermost scope. t is the binding's
// declared type, if known.
func (b *borrowChecker) declare(name string, sp token.Span, t *types.Type) *borrowBinding {
	bind := &borrowBinding{
		name:   name,
		sp:     sp,
		chain:  append([]int(nil), b.chain...),
		loops:  append([]int(nil), b.loops...),
		off:    sp.Start,
		t:      t,
		borrow: t != nil && (t.Kind == types.Ref || t.Kind == types.Ptr),
	}
	if name == "_" {
		return bind
	}
	b.scope[len(b.scope)-1][name] = bind
	return bind
}

// typeOf returns the inferred type of an expression.
func (b *borrowChecker) typeOf(e ast.Expr) *types.Type {
	if e == nil {
		return nil
	}
	return b.c.info.Types[e]
}

// holdsBorrow reports whether e's value can carry a reference. An expression
// with no inferred type (already diagnosed) is not followed: guessing there
// would only pile noise onto a real error.
func (b *borrowChecker) holdsBorrow(e ast.Expr) bool {
	t := b.typeOf(e)
	return t != nil && t.HoldsReference()
}

// --- reading and writing --------------------------------------------------

// read records that a binding is read at the current position.
func (b *borrowChecker) read(ident *ast.IdentExpr) {
	bind := b.lookup(ident.Name)
	if bind == nil {
		return
	}
	bind.reads = append(bind.reads, borrowRead{
		off:   b.deferPos(ident.Sp.Start),
		loops: append([]int(nil), b.loops...),
		chain: append([]int(nil), b.chain...),
	})
}

// deferPos pushes a read to the end of the function when it happens inside a
// `defer` body, whose expression runs when the scope exits.
func (b *borrowChecker) deferPos(off token.Pos) token.Pos {
	if b.deferDepth > 0 {
		return token.Pos(1 << 30)
	}
	return off
}

// mutate records a write to the storage of the local that e names, if any.
func (b *borrowChecker) mutate(e ast.Expr, sp token.Span) {
	b.mutateAt(e, sp, sp.Start)
}

// mutateAt records a mutation of e reported at sp and ordered at off. A method
// call mutates its receiver only after its arguments are evaluated, so its off
// is the end of the call: an argument that reads the receiver's borrow (two-
// phase borrows, `m.insert(k, *r + 1)` with `r` from `m`) is not a conflict.
func (b *borrowChecker) mutateAt(e ast.Expr, sp token.Span, off token.Pos) {
	bind := b.placeRoot(e)
	if bind == nil {
		return
	}
	if b.passesThroughBorrow(e) {
		// Writing through a reference mutates the referent, which is the
		// reference's whole purpose; the lender's own borrow check covers it.
		return
	}
	b.mutations = append(b.mutations, borrowMutation{
		b:     bind,
		sp:    sp,
		off:   off,
		loops: append([]int(nil), b.loops...),
		chain: append([]int(nil), b.chain...),
	})
}

// placeRoot returns the binding whose storage a place expression names, or nil
// when the place is not rooted in a local (a temporary, a global, an element of
// a temporary).
func (b *borrowChecker) placeRoot(e ast.Expr) *borrowBinding {
	switch x := e.(type) {
	case *ast.IdentExpr:
		return b.lookup(x.Name)
	case *ast.FieldExpr:
		return b.placeRoot(x.Recv)
	case *ast.IndexExpr:
		return b.placeRoot(x.Recv)
	case *ast.SliceExpr:
		return b.placeRoot(x.Recv)
	case *ast.UnExpr:
		if x.Op == token.KindStar {
			return b.placeRoot(x.X)
		}
		if x.Op == token.KindAmp {
			return b.placeRoot(x.X)
		}
	case *ast.CastExpr:
		return b.placeRoot(x.X)
	}
	return nil
}

// passesThroughBorrow reports whether reaching e's place goes through a
// reference or pointer: `m.push(x)` where `m: &mut Vec<T>` writes through the
// borrow instead of into a local of this function.
func (b *borrowChecker) passesThroughBorrow(e ast.Expr) bool {
	for {
		switch x := e.(type) {
		case *ast.IdentExpr:
			if bind := b.lookup(x.Name); bind != nil && bind.borrow {
				return true
			}
			return false
		case *ast.FieldExpr:
			e = x.Recv
		case *ast.IndexExpr:
			e = x.Recv
		case *ast.SliceExpr:
			e = x.Recv
		case *ast.UnExpr:
			if x.Op == token.KindStar {
				return true
			}
			e = x.X
		case *ast.CastExpr:
			e = x.X
		default:
			return false
		}
	}
}

// --- origins --------------------------------------------------------------

// rootsOf returns the locals an expression's value borrows from. An empty set
// means "no known local owner": the value either owns its storage, or it
// borrows from something this pass does not track (a parameter's referent, a
// temporary, another function's state).
func (b *borrowChecker) rootsOf(e ast.Expr) map[*borrowBinding]bool {
	if e == nil || !b.holdsBorrow(e) {
		return nil
	}
	switch x := e.(type) {
	case *ast.IdentExpr:
		bind := b.lookup(x.Name)
		if bind == nil || bind.t == nil || !bind.t.HoldsReference() {
			return nil
		}
		// A value is never its own origin: `r` borrows what `r`'s value
		// borrows. An untracked origin (a parameter's referent, a local taken
		// from a call whose result could come from anywhere) is unknown.
		return bind.roots
	case *ast.PathExpr, *ast.LiteralExpr, *ast.InterpStrExpr, *ast.LambdaExpr:
		return nil
	case *ast.UnExpr:
		if x.Op == token.KindAmp {
			return b.placeRoots(x.X)
		}
		return b.rootsOf(x.X)
	case *ast.FieldExpr:
		return b.rootsOf(x.Recv)
	case *ast.IndexExpr:
		return b.rootsOf(x.Recv)
	case *ast.SliceExpr:
		return b.rootsOf(x.Recv)
	case *ast.CastExpr:
		return b.rootsOf(x.X)
	case *ast.TryExpr:
		return b.rootsOf(x.X)
	case *ast.BinExpr:
		return unionRoots(b.rootsOf(x.L), b.rootsOf(x.R))
	case *ast.AssignExpr:
		return b.rootsOf(x.Rhs)
	case *ast.ArrayLitExpr:
		out := map[*borrowBinding]bool{}
		for _, el := range x.Elems {
			out = unionRoots(out, b.rootsOf(el))
		}
		return unionRoots(out, b.rootsOf(x.Value))
	case *ast.StructLitExpr:
		out := map[*borrowBinding]bool{}
		for _, f := range x.Fields {
			out = unionRoots(out, b.rootsOf(f.Val))
		}
		return out
	case *ast.Block:
		return b.rootsOf(x.Tail)
	case *ast.IfExpr:
		out := b.rootsOf(x.Then.Tail)
		if blk, ok := x.Else.(*ast.Block); ok {
			out = unionRoots(out, b.rootsOf(blk.Tail))
		} else if x.Else != nil {
			out = unionRoots(out, b.rootsOf(x.Else))
		}
		return out
	case *ast.MatchExpr:
		var out map[*borrowBinding]bool
		for _, arm := range x.Arms {
			out = unionRoots(out, b.rootsOf(arm.Body))
		}
		return out
	case *ast.CallExpr:
		return b.callRoots(nil, x.Args)
	case *ast.MethodCallExpr:
		// A method that returns a borrow returns one into its receiver's
		// storage, or into an argument it was handed. With a `&self` receiver
		// the elision rule makes the result borrow from `self` alone, and a
		// builtin method (`map.get(key)`) does the same, so only a user method
		// without `self` may borrow from its arguments.
		recv := b.origin(x.Recv)
		fn := b.c.info.Resolved[ast.Expr(x)]
		if fn == nil || (fn.Self != nil && fn.Self.ByRef) {
			return recv
		}
		return b.callRoots(recv, x.Args)
	}
	return nil
}

// callRoots gives the owners a call's result may borrow from. Without
// lifetime annotations the result could come from any borrowed argument, and
// the body of the callee is not consulted, so every candidate is kept: a later
// mutation of any of them while the result is still used is an error. That can
// reject a valid program whose result really borrows from only one argument;
// the sound choice is still the one that keeps the loan.
func (b *borrowChecker) callRoots(seed map[*borrowBinding]bool, args []ast.Expr) map[*borrowBinding]bool {
	out := seed
	for _, a := range args {
		if !b.passesBorrow(a) {
			continue
		}
		out = unionRoots(out, b.origin(a))
	}
	return out
}

// passesBorrow reports whether an argument hands a borrow to the callee: an
// explicit `&place`, or a value that is itself a reference or a `str`. A value
// passed by value is copied, so the callee's parameter cannot point back into
// the caller's storage.
func (b *borrowChecker) passesBorrow(e ast.Expr) bool {
	if u, ok := e.(*ast.UnExpr); ok && u.Op == token.KindAmp {
		return true
	}
	t := b.typeOf(e)
	if t == nil {
		return false
	}
	switch t.Kind {
	case types.Ref, types.Ptr, types.Str:
		return true
	}
	return false
}

// origin is everything an expression could be borrowing from: the storage of a
// place (`&v`, `v.field`), or whatever a value's own borrows point at.
func (b *borrowChecker) origin(e ast.Expr) map[*borrowBinding]bool {
	return unionRoots(b.rootsOf(e), b.placeRoots(e))
}

// placeRoots returns the owner of the storage a place denotes: `&x` borrows x,
// `&x.a` borrows x, and `&*r` borrows what r points at.
func (b *borrowChecker) placeRoots(e ast.Expr) map[*borrowBinding]bool {
	switch x := e.(type) {
	case *ast.IdentExpr:
		bind := b.lookup(x.Name)
		if bind == nil || bind.param {
			return nil
		}
		if bind.borrow {
			return bind.roots
		}
		return setOf(bind)
	case *ast.FieldExpr:
		return b.placeRoots(x.Recv)
	case *ast.IndexExpr:
		return b.placeRoots(x.Recv)
	case *ast.SliceExpr:
		return b.placeRoots(x.Recv)
	case *ast.UnExpr:
		if x.Op == token.KindStar {
			return b.rootsOf(x.X)
		}
		return b.placeRoots(x.X)
	case *ast.CastExpr:
		return b.placeRoots(x.X)
	}
	return nil
}

func setOf(bind *borrowBinding) map[*borrowBinding]bool {
	return map[*borrowBinding]bool{bind: true}
}

func unionRoots(a, b map[*borrowBinding]bool) map[*borrowBinding]bool {
	if len(a) == 0 {
		return b
	}
	if len(b) == 0 {
		return a
	}
	out := make(map[*borrowBinding]bool, len(a)+len(b))
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

func sameRoots(a, b map[*borrowBinding]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// --- the walk -------------------------------------------------------------

// loan records that a reference to each of roots was stored in holder (nil when
// the destination is not a binding this pass follows).
func (b *borrowChecker) loan(roots map[*borrowBinding]bool, holder *borrowBinding, sp token.Span) {
	if len(roots) == 0 {
		return
	}
	for owner := range roots {
		b.loans = append(b.loans, borrowLoan{owner: owner, holder: holder, sp: sp, off: sp.Start})
	}
}

func (b *borrowChecker) block(x *ast.Block) {
	if x == nil {
		return
	}
	b.enter()
	b.chain = append(b.chain, b.nextBlock)
	b.nextBlock++
	own := append([]int(nil), b.chain...)
	for _, s := range x.Stmts {
		b.stmt(s)
	}
	if x.Tail != nil {
		b.expr(x.Tail)
		b.leavesBlock(b.rootsOf(x.Tail), x.Tail.Span(), own)
	}
	b.chain = b.chain[:len(b.chain)-1]
	b.exit()
}

// leavesBlock reports a block whose value borrows a binding the block itself
// owns: the value outlives the binding, so it would dangle.
func (b *borrowChecker) leavesBlock(roots map[*borrowBinding]bool, sp token.Span, block []int) {
	for owner := range roots {
		if !isPrefix(block, owner.chain) {
			continue // declared outside the block: it outlives the block
		}
		b.c.errf(sp, "E0597", "this block produces a reference to `%s`, which is dropped when the block ends", owner.name)
		return
	}
}

func (b *borrowChecker) stmt(s ast.Stmt) {
	switch x := s.(type) {
	case *ast.LetStmt:
		b.letStmt(x)
	case *ast.ExprStmt:
		b.expr(x.X)
	case *ast.DeferStmt:
		b.deferDepth++
		b.expr(x.X)
		b.deferDepth--
	}
}

func (b *borrowChecker) letStmt(x *ast.LetStmt) {
	if x.Val != nil {
		b.expr(x.Val)
	}
	roots := b.rootsOf(x.Val)
	// A pattern binds several names; only a plain binding carries an origin.
	if bind, ok := x.Pat.(*ast.BindPat); ok {
		bindTy := b.c.info.DeclTypes[x]
		if bindTy == nil {
			bindTy = b.typeOf(x.Val)
		}
		binding := b.declare(bind.Name, bind.Sp, bindTy)
		if len(roots) > 0 && !binding.borrow {
			binding.roots = roots
		}
		if binding.borrow {
			binding.roots = roots
		}
		sp := bind.Sp
		if x.Val != nil {
			sp = x.Val.Span() // the borrow happens where the value is written
		}
		b.loan(roots, binding, sp)
		return
	}
	b.declarePat(x.Pat)
}

// declarePat declares the names a pattern introduces, without origins.
func (b *borrowChecker) declarePat(p ast.Pattern) {
	switch x := p.(type) {
	case *ast.BindPat:
		b.declare(x.Name, x.Sp, nil)
	case *ast.TuplePat:
		for _, el := range x.Elems {
			b.declarePat(el)
		}
	case *ast.PathPat:
		for _, sub := range x.Sub {
			b.declarePat(sub)
		}
	}
}

func (b *borrowChecker) expr(e ast.Expr) {
	switch x := e.(type) {
	case nil, *ast.PathExpr, *ast.LiteralExpr:
	case *ast.IdentExpr:
		b.read(x)
	case *ast.InterpStrExpr:
		for _, part := range x.Parts {
			if pe, ok := part.(ast.Expr); ok {
				b.expr(pe)
			}
		}
	case *ast.BinExpr:
		b.expr(x.L)
		b.expr(x.R)
	case *ast.UnExpr:
		// Taking `&mut x` is the borrow itself, not a conflicting write; a
		// write to x while that borrow is live is what the loan check sees.
		b.expr(x.X)
	case *ast.CastExpr:
		b.expr(x.X)
	case *ast.TryExpr:
		b.expr(x.X)
	case *ast.AssignExpr:
		b.expr(x.Rhs)
		b.assign(x)
	case *ast.Block:
		b.block(x)
	case *ast.IfExpr:
		b.expr(x.Cond)
		b.block(x.Then)
		if x.Else != nil {
			b.expr(x.Else)
		}
	case *ast.MatchExpr:
		b.expr(x.Scrutinee)
		scrutineeRoots := b.rootsOf(x.Scrutinee)
		for _, arm := range x.Arms {
			b.enter()
			// `match r.find(0) { Some(node) => .. }` moves the reference into
			// the arm binding, so the loan lives on in the arm.
			if bind, ok := arm.Pat.(*ast.PathPat); ok {
				var sub ast.Pattern
				if len(bind.Sub) > 0 {
					sub = bind.Sub[0]
				}
				if bp, ok := sub.(*ast.BindPat); ok {
					binding := b.declare(bp.Name, bp.Sp, nil)
					binding.roots = scrutineeRoots
					b.loan(scrutineeRoots, binding, bp.Sp)
				} else {
					b.declarePat(arm.Pat)
				}
			} else {
				b.declarePat(arm.Pat)
			}
			if arm.Guard != nil {
				b.expr(arm.Guard)
			}
			b.expr(arm.Body)
			b.exit()
		}
	case *ast.LoopExpr:
		b.nextLoop++
		b.loops = append(b.loops, b.nextLoop)
		if x.Cond != nil {
			b.expr(x.Cond)
		}
		if x.Iter != nil {
			b.expr(x.Iter)
		}
		b.enter()
		b.declarePat(x.Pat)
		b.loopScopes = append(b.loopScopes, append(append([]int(nil), b.chain...), b.nextBlock))
		b.block(x.Body)
		b.loopScopes = b.loopScopes[:len(b.loopScopes)-1]
		b.exit()
		b.loops = b.loops[:len(b.loops)-1]
	case *ast.JumpExpr:
		if x.Val != nil {
			b.expr(x.Val)
			roots := b.rootsOf(x.Val)
			switch {
			case x.Kind == token.KindReturn:
				b.returns = append(b.returns, borrowReturn{roots: roots, value: x.Val})
			case x.Kind == token.KindBreak && len(b.loopScopes) > 0:
				b.leavesBlock(roots, x.Val.Span(), b.loopScopes[len(b.loopScopes)-1])
			}
		}
	case *ast.StructLitExpr:
		for _, f := range x.Fields {
			b.expr(f.Val)
		}
	case *ast.ArrayLitExpr:
		for _, el := range x.Elems {
			b.expr(el)
		}
		if x.Value != nil {
			b.expr(x.Value)
		}
		if x.Count != nil {
			b.expr(x.Count)
		}
	case *ast.TupleExpr:
		for _, el := range x.Elems {
			b.expr(el)
		}
	case *ast.CallExpr:
		b.expr(x.Callee)
		for _, a := range x.Args {
			b.expr(a)
		}
		b.call(x, nil, x.Args)
	case *ast.MethodCallExpr:
		b.expr(x.Recv)
		for _, a := range x.Args {
			b.expr(a)
		}
		b.call(nil, x, x.Args)
	case *ast.FieldExpr:
		b.expr(x.Recv)
	case *ast.IndexExpr:
		b.expr(x.Recv)
		b.expr(x.Index)
	case *ast.SliceExpr:
		b.expr(x.Recv)
		if x.Low != nil {
			b.expr(x.Low)
		}
		if x.High != nil {
			b.expr(x.High)
		}
	case *ast.LambdaExpr:
		// A closure body is checked on its own, with the captures it takes by
		// value; a reference captured from here is not followed into it.
	case *ast.CBodyExpr:
	}
}

// assign checks `place = value`: the place is written, and a reference the value
// holds now lives where the place lives.
func (b *borrowChecker) assign(x *ast.AssignExpr) {
	b.mutate(x.Lhs, x.Sp)
	if x.Op != token.KindEq {
		return
	}
	roots := b.rootsOf(x.Rhs)
	if len(roots) == 0 {
		return
	}
	if bind, ok := x.Lhs.(*ast.IdentExpr); ok {
		if holder := b.lookup(bind.Name); holder != nil {
			if holder.borrow || holder.roots == nil {
				holder.roots = roots
			}
			b.loan(roots, holder, x.Sp)
			return
		}
		// Writing a global or an unknown name: the reference outlives the
		// function.
		b.loan(roots, nil, x.Sp)
		return
	}
	if holder := b.placeRoot(x.Lhs); holder != nil {
		b.loan(roots, holder, x.Sp)
		return
	}
	b.loan(roots, nil, x.Sp)
}

// mutatingMethods are the builtin methods that write to their receiver. A
// method declared with `&mut self` is found through the resolved function
// instead; these are the ones the compiler defines, which have no declaration
// to consult.
var mutatingMethods = map[string]bool{
	"push": true, "push_str": true, "pop": true, "insert": true,
	"remove": true, "clear": true, "sort": true, "sort_by": true,
	"sort_by_key": true, "reverse": true, "swap": true, "truncate": true,
	"reserve": true, "reserve_exact": true, "extend": true, "set": true,
	"append": true, "retain": true, "drain": true, "fill": true,
	"resize": true, "rotate_left": true, "rotate_right": true,
	"dedup": true, "shrink_to_fit": true, "split_off": true,
}

// storeMethods take their argument and keep it.
var storeMethods = map[string]bool{
	"push": true, "push_str": true, "insert": true, "set": true,
	"append": true, "extend": true,
}

// call checks a call for mutation of the receiver and for a reference it keeps.
func (b *borrowChecker) call(x *ast.CallExpr, m *ast.MethodCallExpr, args []ast.Expr) {
	if m == nil {
		return
	}
	if m.Recv == nil {
		return
	}
	if fn := b.c.info.Resolved[ast.Expr(m)]; fn != nil && fn.Self != nil && fn.Self.ByRef && fn.Self.Mut {
		b.mutateAt(m.Recv, m.Sp, m.Sp.End)
	} else if _, resolved := b.c.info.Resolved[ast.Expr(m)]; !resolved && mutatingMethods[m.Name] {
		b.mutateAt(m.Recv, m.Sp, m.Sp.End)
	}
	if !storeMethods[m.Name] {
		return
	}
	holder := b.placeRoot(m.Recv)
	if holder == nil {
		return
	}
	for _, a := range args {
		// `push_str` and friends copy the bytes of a `str`; only a stored
		// reference (or pointer) keeps pointing at the lender.
		if t := b.typeOf(a); t != nil && (t.Kind == types.Ref || t.Kind == types.Ptr) {
			b.loan(b.origin(a), holder, m.Sp)
		}
	}
}

// --- judgement ------------------------------------------------------------

func (b *borrowChecker) report() {
	for _, r := range b.returns {
		// One diagnostic per return, naming the earliest-declared owner so the
		// message does not depend on map order.
		var pick *borrowBinding
		for owner := range r.roots {
			if pick == nil || owner.off < pick.off {
				pick = owner
			}
		}
		if pick != nil {
			b.c.errAt(r.value, "E0515", "cannot return a reference to `%s`: it is a local of this function and is freed when the function returns", pick.name)
		}
	}
	for _, l := range b.loans {
		b.checkLoan(l)
	}
}

func (b *borrowChecker) checkLoan(l borrowLoan) {
	if l.holder == nil {
		b.c.errf(l.sp, "E0597", "`%s` is borrowed here, but the reference is stored outside the function's view of its locals (a field, an element, or a global); keep it in a local or return it instead", l.owner.name)
		return
	}
	if outlives(l.holder, l.owner) {
		b.c.errf(l.sp, "E0597", "`%s` does not live long enough: `%s` borrows it but outlives it, so the reference would dangle", l.owner.name, l.holder.name)
		return
	}
	for _, m := range b.mutations {
		if m.b != l.owner || m.off <= l.off {
			continue
		}
		if !liveAt(l.holder, m) {
			continue
		}
		b.c.errf(m.sp, "E0499", "cannot mutate `%s` here: `%s` borrows it and is used after this point", l.owner.name, l.holder.name)
		return
	}
}

// outlives reports whether holder is declared so that it is dropped after owner
// (or lives in a scope that encloses owner's).
// outlives reports whether holder is dropped after owner: it is declared in a
// block that encloses owner's, or earlier in the same block.
func outlives(holder, owner *borrowBinding) bool {
	if holder == owner {
		return false
	}
	if isPrefix(holder.chain, owner.chain) {
		if len(holder.chain) < len(owner.chain) {
			return true
		}
		return holder.off < owner.off
	}
	return false
}

// isPrefix reports whether a is a prefix of b: a is an enclosing block chain.
func isPrefix(a, b []int) bool {
	if len(a) > len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// liveAt reports whether holder is read at or after the mutation m.
func liveAt(holder *borrowBinding, m borrowMutation) bool {
	// A holder declared in a block that has already ended cannot still be
	// pointing at anything: the loan died with its block.
	if !isPrefix(holder.chain, m.chain) {
		return false
	}
	for _, r := range holder.reads {
		if !isPrefix(r.chain, m.chain) {
			continue // the read happens in a sibling block that already ended
		}
		if r.off > m.off {
			return true
		}
		// The same loop runs this read again after the mutation, whatever the
		// source order inside the body.
		if r.off <= m.off && sharesLoop(r.loops, m.loops, holder.loops) {
			return true
		}
	}
	return false
}

func sharesLoop(a, b, declaredIn []int) bool {
	for _, x := range a {
		if slices.Contains(declaredIn, x) {
			continue
		}
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}
