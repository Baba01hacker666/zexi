package c

import (
	"fmt"
	"strings"

	"zexi/internal/ast"
	"zexi/internal/types"
)

// This file lowers the builtin `Vec<T>` to C. A Vec is a small handle
//
//	struct zx_vec_<T> { T *ptr; size_t len; size_t cap; };
//
// with one set of generated helpers per element type, exactly like the array
// wrapper structs. The element type appears only behind a pointer in the
// handle, so a Vec struct definition never needs its element to be complete;
// the helpers, which do touch elements, are emitted after every destructor has
// been declared.

// vecTypeName is the deterministic C name of a Vec handle struct.
func vecTypeName(t *types.Type) string {
	if t == nil || t.Elem == nil {
		return "zx_vec_void"
	}
	return "zx_vec_" + typeMangle(t.Elem)
}

// collectVecTypes records every Vec type reachable from the program so its
// handle struct and helpers can be emitted.
func (g *gen) collectVecTypes() {
	var walk func(t *types.Type)
	walk = func(t *types.Type) {
		if t == nil {
			return
		}
		switch t.Kind {
		case types.VecKind:
			// A Vec of Strings needs the zx_String typedef even when the program
			// never names a String itself: the element type appears in the
			// generated struct and helpers (this is how `sort::str` reaches a
			// program whose only String use is behind the stdlib's signature).
			if t.Elem != nil && (t.Elem.Kind == types.StringKind || t.Elem.NeedsDrop()) {
				g.hasString = true
			}
			name := vecTypeName(t)
			if g.vecSeen[name] {
				return
			}
			g.vecSeen[name] = true
			walk(t.Elem)
			g.vecs[name] = t
			g.vecOrder = append(g.vecOrder, name)
		case types.Array, types.Ptr, types.Ref, types.Slice:
			walk(t.Elem)
		case types.Tuple:
			for _, e := range t.Elems {
				walk(e)
			}
		case types.StructKind:
			if t.St == nil || g.vecSeen["#"+t.St.Name] {
				return
			}
			g.vecSeen["#"+t.St.Name] = true
			for _, f := range t.St.Fields {
				walk(f.Ty)
			}
		case types.EnumKind:
			if t.En == nil || g.vecSeen["#"+t.En.Name] {
				return
			}
			g.vecSeen["#"+t.En.Name] = true
			for _, v := range t.En.Variants {
				for _, f := range v.Fields {
					walk(f.Ty)
				}
			}
		}
	}
	for _, t := range g.info.Types {
		walk(t)
	}
	for _, t := range g.info.DeclTypes {
		walk(t)
	}
	for _, f := range g.info.FnOrder {
		for _, p := range f.Params {
			walk(p)
		}
		walk(f.Ret)
	}
	for _, st := range g.info.StructOrd {
		for _, f := range st.Fields {
			walk(f.Ty)
		}
	}
	for _, en := range g.info.EnumOrd {
		for _, v := range en.Variants {
			for _, f := range v.Fields {
				walk(f.Ty)
			}
		}
	}
	if len(g.vecOrder) > 0 {
		// The helpers report allocation failures and bad indices.
		g.hasPanic = true
	}
}

// collectMapVecTypes seeds the `Vec` types that `HashMap::keys_vec` and
// `values_vec` return. Those never appear in the source, so without this the
// generated map helpers would name a Vec type whose struct and push/reserve
// helpers were never emitted. It must run after collectMapTypes has filled
// mapOrder, and before typeDefs freezes the ordering.
func (g *gen) collectMapVecTypes() {
	for _, name := range g.mapOrder {
		m := g.maps[name]
		for _, elem := range []*types.Type{m.Key, m.Val} {
			if elem == nil || elem.Kind == types.Invalid {
				continue
			}
			t := &types.Type{Kind: types.VecKind, Elem: elem}
			vn := vecTypeName(t)
			if g.vecSeen[vn] {
				continue
			}
			g.vecSeen[vn] = true
			g.vecs[vn] = t
			g.vecOrder = append(g.vecOrder, vn)
			// The element type may itself own a Vec or a map.
			g.hasPanic = true
		}
	}
}

// vecForwardDecls emits the incomplete typedefs. They must precede every struct
// definition, because a struct may hold a Vec by value.
func (g *gen) vecForwardDecls() {
	for _, name := range g.vecOrder {
		g.w.line("typedef struct %s %s;", name, name)
	}
}

// vecDefs emits the handle structs.
func (g *gen) vecDefs() {
	if len(g.vecOrder) == 0 {
		return
	}
	g.w.line("")
	for _, name := range g.vecOrder {
		t := g.vecs[name]
		g.w.line("// Vec<%s>", t.Elem)
		g.w.line("struct %s {", name)
		g.w.indent++
		g.w.line("%s *ptr;", ctype(t.Elem))
		g.w.line("size_t len;")
		g.w.line("size_t cap;")
		g.w.indent--
		g.w.line("};")
	}
	g.w.line("")
}

// vecRuntimeProtos declares the helpers; vecRuntime defines them.
func (g *gen) vecRuntimeProtos() {
	link := "static "
	if g.split {
		link = ""
	}
	for _, name := range g.vecOrder {
		t := g.vecs[name]
		et := ctype(t.Elem)
		g.w.line("%svoid zx_vec_reserve_%s(%s *v, size_t want);", link, name, name)
		g.w.line("%svoid zx_vec_push_%s(%s *v, %s x);", link, name, name, et)
		g.w.line("%s%s zx_vec_pop_%s(%s *v);", link, et, name, name)
		g.w.line("%s%s zx_vec_remove_%s(%s *v, size_t i);", link, et, name, name)
		g.w.line("%s%s zx_vec_swap_remove_%s(%s *v, size_t i);", link, et, name, name)
		g.w.line("%svoid zx_vec_insert_%s(%s *v, size_t i, %s x);", link, name, name, et)
		g.w.line("%svoid zx_vec_swap_%s(%s *v, size_t i, size_t j);", link, name, name)
		g.w.line("%svoid zx_vec_truncate_%s(%s *v, size_t n);", link, name, name)
		if t.Elem.IsCopy() {
			g.w.line("%s%s zx_vec_clone_%s(const %s *v);", link, name, name, name)
		}
	}
	g.w.line("")
}

// vecRuntime emits the per-element-type helpers. It runs after dropFuncs so the
// destructors they call have been declared.
func (g *gen) vecRuntime() {
	if len(g.vecOrder) == 0 {
		return
	}
	if g.split {
		g.w, g.core = g.core, g.w
	}
	for _, name := range g.vecOrder {
		g.emitVecRuntime(name, g.vecs[name])
	}
	if g.split {
		g.w, g.core = g.core, g.w
	}
}

func (g *gen) emitVecRuntime(name string, t *types.Type) {
	et := ctype(t.Elem)
	lp := g.linkPrefix()
	dropElem := t.Elem.NeedsDrop()
	elemMangle := typeMangle(t.Elem)

	g.w.line("// Vec<%s> helpers", t.Elem)
	g.w.line("%svoid zx_vec_reserve_%s(%s *v, size_t want) {", lp, name, name)
	g.w.line("    if (want <= v->cap) return;")
	g.w.line(`    if (want > SIZE_MAX / sizeof(%s)) zx_panicf("capacity overflow");`, et)
	g.w.line("    size_t cap = v->cap ? v->cap : 4;")
	g.w.line("    while (cap < want) cap = (cap > SIZE_MAX / 2) ? want : cap * 2;")
	g.w.line("    %s *np = (%s *)realloc(v->ptr, cap * sizeof(%s));", et, et, et)
	g.w.line(`    if (!np) zx_panicf("out of memory");`)
	g.w.line("    v->ptr = np;")
	g.w.line("    v->cap = cap;")
	g.w.line("}")
	g.w.line("")

	g.w.line("%svoid zx_vec_push_%s(%s *v, %s x) {", lp, name, name, et)
	g.w.line(`    if (v->len == SIZE_MAX) zx_panicf("capacity overflow");`)
	g.w.line("    zx_vec_reserve_%s(v, v->len + 1);", name)
	g.w.line("    v->ptr[v->len++] = x;")
	g.w.line("}")
	g.w.line("")

	g.w.line("%s%s zx_vec_pop_%s(%s *v) {", lp, et, name, name)
	g.w.line(`    if (v->len == 0) zx_panicf("pop from an empty Vec");`)
	g.w.line("    %s x = v->ptr[--v->len];", et)
	if dropElem {
		// Zero the vacated slot: the buffer stays allocated, and a later push
		// must not leave a stale handle that could be dropped twice.
		g.w.line("    memset(&v->ptr[v->len], 0, sizeof(%s));", et)
	}
	g.w.line("    return x;")
	g.w.line("}")
	g.w.line("")

	g.w.line("%s%s zx_vec_remove_%s(%s *v, size_t i) {", lp, et, name, name)
	g.w.line(`    if (i >= v->len) zx_panicf("removal index %%zu out of bounds for length %%zu", i, v->len);`)
	g.w.line("    %s x = v->ptr[i];", et)
	g.w.line("    if (i + 1 < v->len) memmove(&v->ptr[i], &v->ptr[i + 1], (v->len - i - 1) * sizeof(%s));", et)
	g.w.line("    v->len--;")
	if dropElem {
		g.w.line("    memset(&v->ptr[v->len], 0, sizeof(%s));", et)
	}
	g.w.line("    return x;")
	g.w.line("}")
	g.w.line("")

	g.w.line("%s%s zx_vec_swap_remove_%s(%s *v, size_t i) {", lp, et, name, name)
	g.w.line(`    if (i >= v->len) zx_panicf("removal index %%zu out of bounds for length %%zu", i, v->len);`)
	g.w.line("    %s x = v->ptr[i];", et)
	g.w.line("    v->len--;")
	g.w.line("    if (i != v->len) v->ptr[i] = v->ptr[v->len];")
	if dropElem {
		g.w.line("    memset(&v->ptr[v->len], 0, sizeof(%s));", et)
	}
	g.w.line("    return x;")
	g.w.line("}")
	g.w.line("")

	g.w.line("%svoid zx_vec_insert_%s(%s *v, size_t i, %s x) {", lp, name, name, et)
	g.w.line(`    if (i > v->len) zx_panicf("insertion index %%zu out of bounds for length %%zu", i, v->len);`)
	g.w.line(`    if (v->len == SIZE_MAX) zx_panicf("capacity overflow");`)
	g.w.line("    zx_vec_reserve_%s(v, v->len + 1);", name)
	g.w.line("    if (i < v->len) memmove(&v->ptr[i + 1], &v->ptr[i], (v->len - i) * sizeof(%s));", et)
	g.w.line("    v->ptr[i] = x;")
	g.w.line("    v->len++;")
	g.w.line("}")
	g.w.line("")

	// Element equality, emitted once per Vec element type, field-wise: a
	// struct may hold a String, whose pointer is not its value, so a byte
	// comparison would report two equal elements as different.
	g.w.line("%sint zx_vec_elem_eq_%s(const void *pa, const void *pb) {", lp, name)
	g.w.line("    const %s *a = (const %s *)pa;", et, et)
	g.w.line("    const %s *b = (const %s *)pb;", et, et)
	g.w.line("    return %s;", g.valueEq(t.Elem, "(*a)", "(*b)"))
	g.w.line("}")
	g.w.line("")

	g.w.line("%svoid zx_vec_reverse_%s(%s *v) {", lp, name, name)
	g.w.line("    if (v->len < 2) return;")
	g.w.line("    size_t i = 0, j = v->len - 1;")
	g.w.line("    while (i < j) { %s t = v->ptr[i]; v->ptr[i] = v->ptr[j]; v->ptr[j] = t; i++; j--; }", et)
	g.w.line("}")
	g.w.line("")

	g.w.line("%sint64_t zx_vec_index_of_%s(const %s *v, %s needle) {", lp, name, name, et)
	g.w.line("    for (size_t i = 0; i < v->len; i++) {")
	g.w.line("        if (zx_vec_elem_eq_%s(&v->ptr[i], &needle)) return (int64_t)i;", name)
	g.w.line("    }")
	g.w.line("    return -1;")
	g.w.line("}")
	g.w.line("")
	if t.Elem.Kind == types.StringKind {
		// A borrowed needle: compare in place, no String allocated.
		g.w.line("%sint64_t zx_vec_index_of_str_%s(const %s *v, const char *needle) {", lp, name, name)
		g.w.line("    size_t n = strlen(needle);")
		g.w.line("    for (size_t i = 0; i < v->len; i++) {")
		g.w.line("        const zx_String *k = &v->ptr[i];")
		g.w.line("        if (k->len == n && memcmp(k->ptr, needle, n) == 0) return (int64_t)i;")
		g.w.line("    }")
		g.w.line("    return -1;")
		g.w.line("}")
		g.w.line("")
	}

	g.w.line("%svoid zx_vec_swap_%s(%s *v, size_t i, size_t j) {", lp, name, name)
	g.w.line(`    if (i >= v->len || j >= v->len) zx_panicf("swap index out of bounds");`)
	g.w.line("    if (i == j) return;")
	g.w.line("    %s t = v->ptr[i]; v->ptr[i] = v->ptr[j]; v->ptr[j] = t;", et)
	g.w.line("}")
	g.w.line("")

	g.w.line("%svoid zx_vec_truncate_%s(%s *v, size_t n) {", lp, name, name)
	g.w.line("    if (n >= v->len) return;")
	if dropElem {
		g.w.line("    for (size_t i = n; i < v->len; i++) zx_drop_%s(&v->ptr[i]);", elemMangle)
	}
	g.w.line("    v->len = n;")
	g.w.line("}")

	if t.Elem.IsCopy() {
		g.w.line("")
		g.w.line("%s%s zx_vec_clone_%s(const %s *v) {", lp, name, name, name)
		g.w.line("    %s r = { 0, v->len, v->len };", name)
		g.w.line("    if (v->len) {")
		g.w.line("        r.ptr = (%s *)malloc(v->len * sizeof(%s));", et, et)
		g.w.line(`        if (!r.ptr) zx_panicf("out of memory");`)
		g.w.line("        memcpy(r.ptr, v->ptr, v->len * sizeof(%s));", et)
		if t.Elem.NeedsDrop() {
			// `fn` values (and arrays of them) are Copy but counted: the
			// byte copy shares references, so each clone slot needs its own.
			g.w.line("        for (size_t i = 0; i < v->len; i++) zx_retain_%s(&r.ptr[i]);", typeMangle(t.Elem))
		}
		g.w.line("    }")
		g.w.line("    return r;")
		g.w.line("}")
	}
	g.w.line("")
}

// vecCtorValue lowers `Vec::new()` and `Vec::with_capacity(n)`.
func (g *gen) vecCtorValue(x *ast.CallExpr, name string) string {
	t := g.info.TypeOf(x)
	if t == nil || t.Kind != types.VecKind {
		return "0 /* unresolved Vec */"
	}
	if name == "new" || len(x.Args) == 0 {
		return "((" + ctype(t) + "){ 0 })"
	}
	tm := g.tmpName()
	return "({ " + ctype(t) + " " + tm + " = { 0 }; zx_vec_reserve_" + vecTypeName(t) +
		"(&" + tm + ", (size_t)(" + g.value(x.Args[0]) + ")); " + tm + "; })"
}

// vecReceiverValue lowers a Vec receiver to the handle itself. A borrowed
// receiver (`&Vec<T>` or `&mut Vec<T>`, as in a parameter) is a `Vec<T> *` in
// C, so it is dereferenced once per reference level.
func (g *gen) vecReceiverValue(e ast.Expr) string {
	return g.derefReceiver(g.value(e), e)
}

// derefReceiver wraps an already lowered receiver `recv` of expression e in one
// dereference per reference or pointer layer.
func (g *gen) derefReceiver(recv string, e ast.Expr) string {
	for t := g.info.TypeOf(e); t != nil && (t.Kind == types.Ref || t.Kind == types.Ptr); t = t.Elem {
		recv = "(*" + recv + ")"
	}
	return recv
}

// vecBorrowedReceiver reports whether a receiver is a reference rather than a
// Vec value. Borrowed receivers are not temporaries: they must not be
// materialized and dropped.
func vecBorrowedReceiver(t *types.Type) bool {
	return t != nil && (t.Kind == types.Ref || t.Kind == types.Ptr)
}

// methodReceiver lowers the receiver of a builtin `Vec`/`HashMap` method,
// evaluating it exactly once. A temporary is hoisted to a local where
// possible; otherwise `prologue` binds it inside the expression and `epilogue`
// drops it there.
func (g *gen) methodReceiver(e ast.Expr, t *types.Type) (recv, prologue, epilogue string) {
	if ast.IsPlace(e) || vecBorrowedReceiver(g.info.TypeOf(e)) {
		return g.vecReceiverValue(e), "", ""
	}
	if tm, ok := g.hoistRecv(e); ok {
		return tm, "", ""
	}
	tm := g.tmpName()
	prologue = ctype(t) + " " + tm + " = " + g.vecReceiverValue(e) + "; "
	return tm, prologue, " zx_drop_" + typeMangle(t) + "(&" + tm + ");"
}

// hoistRecv binds an owning receiver expression to a local in the enclosing
// scope: the temporary then outlives any borrow the method hands back, and its
// destructor runs at scope exit, after the call's value has been used. Inside a
// value-position sub-writer (a match or if arm) the local could not outlive the
// expression, so those contexts keep an expression-local temporary instead; the
// flag is false there and the caller binds the drop inside the statement
// expression.
func (g *gen) hoistRecv(e ast.Expr) (string, bool) {
	if g.subExpr != 0 || g.borrowOutlives != 0 {
		return "", false
	}
	return g.materialize(e), true
}

// tempRecv assembles a statement expression whose value is `val`, evaluated
// while a temporary receiver holding `epilogue`'s destructor is alive. Both
// orderings matter: the drop has to run after `val` (otherwise the destroyed
// receiver becomes the statement expression's value and a void call cannot be
// one), and it must not run while `val` still borrows the receiver.
func (g *gen) tempRecv(prologue, setup, val, epilogue string, rt *types.Type) string {
	if epilogue == "" {
		return "({ " + prologue + setup + val + "; })"
	}
	if rt == nil || rt.Kind == types.Unit || rt.Kind == types.Never {
		return "({ " + prologue + setup + val + ";" + epilogue + " })"
	}
	r := g.tmpName()
	return "({ " + prologue + setup + ctype(rt) + " " + r + " = " + val + "; " + epilogue + " " + r + "; })"
}

// vecMethodCall lowers a builtin method call on a `Vec<T>`. A call on a
// temporary receiver borrows it for the duration and drops it afterwards.
func (g *gen) vecMethodCall(x *ast.MethodCallExpr) string {
	t := types.Deref(g.info.TypeOf(x.Recv))
	if t == nil || t.Kind != types.VecKind {
		return "0 /* unresolved Vec method */"
	}
	vn := vecTypeName(t)
	rt := g.info.TypeOf(x)
	recv, prologue, epilogue := g.methodReceiver(x.Recv, t)
	// expr is the call's value; a void method uses "(void)0".
	var expr string
	switch x.Name {
	case "len":
		expr = "(" + recv + ").len"
	case "is_empty":
		expr = "((" + recv + ").len == 0)"
	case "capacity":
		expr = "(" + recv + ").cap"
	case "clear":
		expr = "zx_vec_truncate_" + vn + "(&" + recv + ", 0)"
	case "reserve":
		expr = "zx_vec_reserve_" + vn + "(&" + recv + ", (size_t)(" + g.value(x.Args[0]) + "))"
	case "truncate":
		expr = "zx_vec_truncate_" + vn + "(&" + recv + ", (size_t)(" + g.value(x.Args[0]) + "))"
	case "swap":
		expr = "zx_vec_swap_" + vn + "(&" + recv + ", (size_t)(" + g.value(x.Args[0]) + "), (size_t)(" +
			g.value(x.Args[1]) + "))"
	case "reverse":
		expr = "zx_vec_reverse_" + vn + "(&" + recv + ")"
	case "index_of", "contains":
		// A `str` argument (only reachable for a `Vec<String>`) goes to the
		// borrowed-needle variant, so no key is allocated to ask a question.
		var call string
		if at := g.info.TypeOf(x.Args[0]); at != nil && at.Kind == types.Str && t.Elem.Kind == types.StringKind {
			pre, arg, post := g.strKeyArg(x.Args[0])
			res := g.tmpName()
			call = "({ " + pre + "int64_t " + res + " = zx_vec_index_of_str_" + vn + "(&" + recv + ", " + arg + ");" +
				post + " " + res + "; })"
		} else {
			call = "zx_vec_index_of_" + vn + "(&" + recv + ", " + g.value(x.Args[0]) + ")"
		}
		if x.Name == "contains" {
			expr = "(" + call + " >= 0)"
		} else {
			expr = call
		}
	case "push":
		// A non-`Copy` element moves into the buffer, leaving the caller's
		// copy empty so the buffer is not freed twice.
		expr = "zx_vec_push_" + vn + "(&" + recv + ", " + g.coerce(x.Args[0], t.Elem) + ")"
	case "insert":
		expr = "zx_vec_insert_" + vn + "(&" + recv + ", (size_t)(" + g.value(x.Args[0]) + "), " +
			g.coerce(x.Args[1], t.Elem) + ")"
	case "clone":
		expr = "zx_vec_clone_" + vn + "(&" + recv + ")"
	case "pop":
		// `pop` yields `Option<T>`, so the empty case builds `None` instead of
		// faulting. The runtime helper's own empty check stays as a backstop.
		return g.tempRecv(prologue, "", popOption(recv, vn, rt, t.Elem), epilogue, rt)
	case "get", "first", "last":
		idx := ""
		if x.Name == "get" {
			idx = "(size_t)(" + g.value(x.Args[0]) + ")"
		}
		return g.tempRecv(prologue, "", lookupOption(recv, idx, rt, t.Elem, x.Name == "last"), epilogue, rt)
	case "each", "count", "any", "all", "fold":
		return g.vecClosureLoop(x, recv, t, prologue, epilogue)

	case "remove", "swap_remove":
		res := g.tmpName()
		fn := "zx_vec_remove_"
		if x.Name == "swap_remove" {
			fn = "zx_vec_swap_remove_"
		}
		call := fn + vn + "(&" + recv + ", (size_t)(" + g.value(x.Args[0]) + "))"
		return g.tempRecv(prologue, ctype(rt)+" "+res+" = "+call+"; ", res, epilogue, rt)
	default:
		return "0 /* unhandled Vec method */"
	}
	return g.tempRecv(prologue, "", expr, epilogue, rt)
}

// vecClosureLoop lowers the closure-taking Vec methods (`each`, `count`, `any`,
// `all`) to an inline loop over the buffer. The element is copied per
// iteration, which is why sema requires `Copy` elements.
func (g *gen) vecClosureLoop(x *ast.MethodCallExpr, recv string, t *types.Type, prologue, epilogue string) string {
	elem := t.Elem
	argIdx := 0
	if x.Name == "fold" {
		argIdx = 1
	}
	fnTy := g.info.TypeOf(x.Args[argIdx])
	if fnTy == nil || fnTy.Kind != types.Fn {
		return "0 /* closure type missing */"
	}
	f := g.tmpName()
	ctr := g.tmpName()
	el := g.tmpName()
	vec := g.tmpName()
	// A closure that declares `&T` borrows the element in place; anything else
	// receives a copy (which sema only allows for `Copy` elements). `fold`'s
	// first parameter is the accumulator, so its element is the second one.
	eIdx := 0
	if x.Name == "fold" {
		eIdx = 1
	}
	byRef := len(fnTy.Params) > eIdx && fnTy.Params[eIdx].Kind == types.Ref
	elemArg := el
	if byRef {
		elemArg = "(&(" + vec + ").ptr[" + ctr + "])"
	}
	call := g.callClosure(f, fnTy, []string{elemArg})
	acc := g.tmpName()
	var head, tail string
	switch x.Name {
	case "each":
		head, tail = "", ""
	case "count":
		head, tail = "size_t zx_n = 0;", "zx_n"
	case "any":
		head, tail = "bool zx_ok = false;", "zx_ok"
	case "all":
		head, tail = "bool zx_ok = true;", "zx_ok"
	case "fold":
		head, tail = ctype(elem)+" "+acc+" = "+g.consume(x.Args[0])+";", acc
	}
	var body string
	switch x.Name {
	case "each":
		body = call + ";"
	case "count":
		body = "if (" + call + ") zx_n++;"
	case "any":
		body = "if (" + call + ") { zx_ok = true; break; }"
	case "all":
		body = "if (!(" + call + ")) { zx_ok = false; break; }"
	case "fold":
		// The accumulator is owned: move it into the closure so the closure's
		// drop frame releases the value it replaces (or consumes it again when
		// the body returns the accumulator). A plain copy would double-free.
		accIn := acc
		if elem.NeedsDrop() {
			accIn = "zx_move_" + typeMangle(elem) + "(&" + acc + ")"
		}
		body = acc + " = " + g.callClosure(f, fnTy, []string{accIn, elemArg}) + ";"
	}
	out := "({ "
	out += prologue
	out += ctype(t) + " " + vec + " = " + recv + "; "
	// Bind the closure once into a temporary that owns its reference: `coerce`
	// retains a borrowed `fn` value, and an rvalue closure already owns one.
	// Release it after the loop so a closure built inline does not leak.
	out += "void *" + f + " = " + g.coerce(x.Args[argIdx], fnTy) + "; "
	out += head + " "
	out += "size_t " + ctr + "; "
	out += "for (" + ctr + " = 0; " + ctr + " < (size_t)(" + vec + ").len; " + ctr + "++) { "
	if !byRef {
		out += ctype(elem) + " " + el + " = (" + vec + ").ptr[" + ctr + "]; "
	}
	out += body + " } "
	out += "zx_drop_" + typeMangle(fnTy) + "(&" + f + "); "
	if tail != "" {
		out += tail + "; "
	}
	out += epilogue
	out += "})"
	return out
}

// callClosure emits a call through a function value: the record carries both
// the function and the environment it runs with.
func (g *gen) callClosure(callee string, fnTy *types.Type, args []string) string {
	params := make([]string, 0, len(fnTy.Params)+1)
	for _, p := range fnTy.Params {
		params = append(params, ctype(p))
	}
	sig := ctype(fnTy.Ret) + " (*)(void *"
	if len(params) > 0 {
		sig += ", " + strings.Join(params, ", ")
	}
	sig += ")"
	all := append([]string{"(void *)" + callee}, args...)
	return "((" + sig + ")(((zx_Closure *)" + callee + ")->fn))(" + strings.Join(all, ", ") + ")"
}

// popOption builds the `Option<T>` result of `pop`: `None` when the Vec is
// empty, `Some(x)` holding the removed element otherwise. opt is the semantic
// `Option<T>` type and elem the element type.
func popOption(recv, vn string, opt, elem *types.Type) string {
	res, el := "zx__o", "zx__e"
	someTag, someField, noneTag := 0, "f0", 1
	if opt != nil && opt.Kind == types.EnumKind && opt.En != nil {
		for _, v := range opt.En.Variants {
			switch v.Name {
			case "Some":
				someTag = v.Index
				if len(v.Fields) > 0 {
					someField = fieldName(v.Fields[0].Name)
				}
			case "None":
				noneTag = v.Index
			}
		}
	}
	rt, ot := ctype(opt), ctype(elem)
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s; ", rt, res)
	fmt.Fprintf(&b, "if ((%s).len == 0) { %s = ((%s){ .tag = %d }); } ", recv, res, rt, noneTag)
	fmt.Fprintf(&b, "else { %s %s = zx_vec_pop_%s(&%s); ", ot, el, vn, recv)
	fmt.Fprintf(&b, "%s = ((%s){ .tag = %d, .u.v%d = { .%s = %s } }); } ",
		res, rt, someTag, someTag, someField, el)
	fmt.Fprintf(&b, "%s; ", res)
	return b.String()
}

// lookupOption lowers `v.get(i)` / `v.first()` / `v.last()` to an `Option<&T>`:
// the Some arm points at the live slot, so no element is copied or moved, and
// the None arm is taken for an empty Vec or an out-of-range index. `idx` is a C
// expression for the index, or empty for the ends.
func lookupOption(recv, idx string, opt, elem *types.Type, wantLast bool) string {
	res, p := "zx__o", "zx__p"
	someTag, someField, noneTag := 0, "f0", 1
	if opt != nil && opt.Kind == types.EnumKind && opt.En != nil {
		for _, v := range opt.En.Variants {
			switch v.Name {
			case "Some":
				someTag = v.Index
				if len(v.Fields) > 0 {
					someField = fieldName(v.Fields[0].Name)
				}
			case "None":
				noneTag = v.Index
			}
		}
	}
	rt, et := ctype(opt), ctype(elem)
	var cond string
	switch {
	case idx != "":
		cond = "(size_t)(" + idx + ") < (" + recv + ").len"
	case wantLast:
		cond = "(" + recv + ").len != 0"
	default:
		cond = "(" + recv + ").len != 0"
	}
	var slot string
	switch {
	case idx != "":
		slot = "&(" + recv + ").ptr[" + idx + "]"
	case wantLast:
		slot = "&(" + recv + ").ptr[(" + recv + ").len - 1]"
	default:
		slot = "&(" + recv + ").ptr[0]"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s; ", rt, res)
	fmt.Fprintf(&b, "if (!(%s)) { %s = ((%s){ .tag = %d }); } ", cond, res, rt, noneTag)
	fmt.Fprintf(&b, "else { %s *%s = %s; ", et, p, slot)
	fmt.Fprintf(&b, "%s = ((%s){ .tag = %d, .u.v%d = { .%s = %s } }); } ",
		res, rt, someTag, someTag, someField, p)
	fmt.Fprintf(&b, "%s; ", res)
	return b.String()
}

// vecIndex lowers `v[i]`, bounds-checked against the live length. The receiver
// is already parenthesized by the caller.
func vecIndex(recv, idx string) string {
	return recv + ".ptr[zx_bounds((int64_t)(" + idx + "), (int64_t)" + recv + ".len)]"
}

// vecForLoop lowers `for x in v` over a Vec of `Copy` elements. The handle is
// read in place rather than copied: copying it would alias the buffer, and the
// copy's destructor would then free the caller's memory.
func (g *gen) vecForLoop(x *ast.LoopExpr) string {
	it := types.Deref(g.info.TypeOf(x.Iter))
	if it == nil || it.Kind != types.VecKind {
		return ""
	}
	recv := g.vecReceiverValue(x.Iter)
	if !ast.IsPlace(x.Iter) && !vecBorrowedReceiver(g.info.TypeOf(x.Iter)) {
		// Materialize the temporary and register it in the *enclosing* drop
		// frame, so a `break` out of the loop still frees it at scope exit.
		tm := g.tmpName()
		g.w.line("%s %s = %s;", ctype(it), tm, recv)
		g.registerDrop(tm, it)
		recv = tm
	}
	// `for s in &v` binds `&T` to the live element, so an owning element type
	// can be visited without copying or moving it.
	borrowed := types.BorrowIterElem(g.info.TypeOf(x.Iter)) != nil
	g.pushScope()
	name := g.bindLoopVar(x.Pat)
	ctr := g.tmpName()
	g.w.line("for (size_t %s = 0; %s < (size_t)(%s).len; %s++) {", ctr, ctr, recv, ctr)
	g.w.indent++
	if borrowed {
		g.w.line("%s %s = &(%s).ptr[%s];", ctype(types.RefTo(it.Elem, false)), name, recv, ctr)
	} else {
		g.w.line("%s %s = (%s).ptr[%s];", ctype(it.Elem), name, recv, ctr)
	}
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

// vecLenValue lowers `len(v)`.
func (g *gen) vecLenValue(x *ast.CallExpr) string {
	if len(x.Args) != 1 {
		return "0"
	}
	if ast.IsPlace(x.Args[0]) || vecBorrowedReceiver(g.info.TypeOf(x.Args[0])) {
		return "(" + g.vecReceiverValue(x.Args[0]) + ").len"
	}
	t := g.info.TypeOf(x.Args[0])
	tm := g.tmpName()
	return "({ " + ctype(t) + " " + tm + " = " + g.value(x.Args[0]) +
		"; size_t zx_n = " + tm + ".len; zx_drop_" + typeMangle(t) + "(&" + tm + "); zx_n; })"
}

// valueEq returns a C expression that is true when the values `ea` and `eb` of
// type t are equal. A String compares by content and a struct field-wise; every
// other type is a flat `Copy` value whose C representation compares exactly, so
// `==` (or memcmp for an array) is the right answer.
func (g *gen) valueEq(t *types.Type, ea, eb string) string {
	if t == nil {
		return "0"
	}
	switch t.Kind {
	case types.StringKind:
		return "(" + ea + ".len == " + eb + ".len && (" + ea + ".len == 0 || memcmp(" +
			ea + ".ptr, " + eb + ".ptr, " + ea + ".len) == 0))"
	case types.Str:
		return "(strcmp(" + ea + ", " + eb + ") == 0)"
	case types.EnumKind:
		// Only reached for a payload-less enum (sema rejects the rest): such a
		// value is exactly its tag.
		return "(" + ea + ".tag == " + eb + ".tag)"
	case types.StructKind:
		if t.St == nil || len(t.St.Fields) == 0 {
			return "1"
		}
		parts := make([]string, 0, len(t.St.Fields))
		for _, f := range t.St.Fields {
			// fieldName, not f.Name: a field such as `is_dir` is emitted as
			// `is_5fdir` (the underscore is escaped so C names stay unique).
			parts = append(parts, g.valueEq(f.Ty, "("+ea+")."+fieldName(f.Name), "("+eb+")."+fieldName(f.Name)))
		}
		return "(" + strings.Join(parts, " && ") + ")"
	case types.Array:
		return "(memcmp(&(" + ea + "), &(" + eb + "), sizeof(" + ctype(t) + ")) == 0)"
	case types.VecKind, types.MapKind, types.Ptr, types.Ref, types.Fn, types.Tuple, types.Slice:
		// No value comparison exists for these, so `==` would not even compile.
		// sema rejects `index_of`/`contains` on such an element type, so this
		// body is only here to keep the (unused) helper well-formed.
		return "(memcmp(pa, pb, sizeof(" + ctype(t) + ")) == 0)"
	}
	return "(" + ea + " == " + eb + ")"
}
