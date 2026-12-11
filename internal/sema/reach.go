package sema

import "zexi/internal/ast"

// ReachedFns returns the functions reachable from `main` and from every
// `#[no_mangle]`/`#[export]` entry point, following direct calls, method calls,
// and names used as values (callbacks).
//
// Closures are emitted unconditionally, so a function called only from a
// closure body is reachable too; pruning it would leave generated code calling
// a function that does not exist. With no entry point (a library checked
// standalone), every function is kept.
//
// Both backends consume this one definition so they cannot disagree about
// which functions belong to the program.
func (in *Info) ReachedFns() map[*Fn]bool {
	if in.Main == nil || in.Main.Decl == nil || in.Main.Decl.Body == nil {
		all := make(map[*Fn]bool, len(in.FnOrder))
		for _, f := range in.FnOrder {
			all[f] = true
		}
		return all
	}

	used := make(map[*Fn]bool, len(in.FnOrder))
	queue := make([]*Fn, 0, len(in.FnOrder))
	add := func(f *Fn) {
		if f != nil && !used[f] {
			used[f] = true
			queue = append(queue, f)
		}
	}
	add(in.Main)
	for _, f := range in.FnOrder {
		if f.NoMangle {
			add(f)
		}
	}

	// Every closure body is a root, because closureDefs emits every closure
	// in ClosureOrd regardless of the reachability of its enclosing function.
	for _, lam := range in.ClosureOrd {
		ast.Walk(lam.Body, func(e ast.Expr) { add(in.calleeOf(e)) })
	}

	for len(queue) > 0 {
		f := queue[0]
		queue = queue[1:]
		if f.Decl == nil || f.Decl.Body == nil {
			continue
		}
		ast.Walk(f.Decl.Body, func(e ast.Expr) { add(in.calleeOf(e)) })
	}
	return used
}

// calleeOf resolves the function an expression references, if any.
func (in *Info) calleeOf(e ast.Expr) *Fn {
	switch x := e.(type) {
	case *ast.CallExpr:
		return in.Resolved[x]
	case *ast.MethodCallExpr:
		return in.Resolved[x]
	case *ast.IdentExpr:
		// A name in value position is either an instantiated generic
		// (FnValues) or an ordinary function.
		if r := in.FnValues[x]; r != nil {
			return r
		}
		return in.Fns[x.Name]
	case *ast.PathExpr:
		if len(x.Segments) == 1 {
			return in.Fns[x.Segments[0]]
		}
	}
	return nil
}
