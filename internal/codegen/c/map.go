package c

import (
	"fmt"
	"strings"

	"zexi/internal/ast"
	"zexi/internal/types"
)

// This file lowers the builtin `HashMap<K, V>` to C. A map is a small handle
//
//	struct zx_hashmap_<K>_<V> {
//	    zx_hashpair_<K>_<V> *entries; // { K key; V value; }
//	    uint8_t *ctrl;                // one byte per slot
//	    size_t len;
//	    size_t cap;
//	};
//
// with open addressing (linear probing). A control byte is 0 for an empty slot
// and otherwise holds 7 bits of the key's hash, so a probe usually rejects a
// mismatch without touching the entry. Entries and control bytes share one
// allocation (freed through `entries`). Hashing is built in for the key types
// `isHashableKey` accepts; the generated `zx_hash_*`/`zx_mkey_eq_*` helpers
// mirror that closed set.

// mapTypeName is the deterministic C name of a HashMap handle struct.
func mapTypeName(t *types.Type) string {
	if t == nil || t.Key == nil || t.Val == nil {
		return "zx_hashmap_void"
	}
	return "zx_hashmap_" + typeMangle(t.Key) + "_" + typeMangle(t.Val)
}

// hashPairName is the C name of one open-addressing slot.
func hashPairName(t *types.Type) string {
	return "zx_hashpair_" + typeMangle(t.Key) + "_" + typeMangle(t.Val)
}

// mapKeyStorageType is the C type of a key stored in a map slot. A `String`
// key's capacity is not needed while it sits in the table: keeping only
// (ptr, len) makes a `HashMap<String, i64>` slot 24 bytes, the same size as
// the hand-written C table in bench/std_hashmap. On removal the buffer is
// freed directly; on keys_vec the String is rebuilt with its length as cap.
func mapKeyStorageType(t *types.Type) string {
	if t != nil && t.Key != nil && t.Key.Kind == types.StringKind {
		return "zx_mapkey_str"
	}
	return ctype(t.Key)
}

// hashKeyName is the C name of the key hasher for a map's key type.
func hashKeyName(t *types.Type) string {
	return "zx_hash_" + typeMangle(t.Key)
}

// mapEqName is the C name of the key equality predicate.
func mapEqName(t *types.Type) string {
	return "zx_mkey_eq_" + typeMangle(t.Key)
}

// collectMapTypes records every HashMap type reachable from the program so
// its handle struct and helpers can be emitted.
func (g *gen) collectMapTypes() {
	var walk func(t *types.Type)
	walk = func(t *types.Type) {
		if t == nil {
			return
		}
		switch t.Kind {
		case types.MapKind:
			name := mapTypeName(t)
			if g.mapSeen[name] {
				return
			}
			g.mapSeen[name] = true
			walk(t.Key)
			walk(t.Val)
			g.maps[name] = t
			g.mapOrder = append(g.mapOrder, name)
		case types.Array, types.Ptr, types.Ref, types.Slice:
			walk(t.Elem)
		case types.Tuple:
			for _, e := range t.Elems {
				walk(e)
			}
		case types.StructKind:
			if t.St == nil || g.mapSeen["#"+t.St.Name] {
				return
			}
			g.mapSeen["#"+t.St.Name] = true
			for _, f := range t.St.Fields {
				walk(f.Ty)
			}
		case types.EnumKind:
			if t.En == nil || g.mapSeen["#"+t.En.Name] {
				return
			}
			g.mapSeen["#"+t.En.Name] = true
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
}

// mapForwardDecls emits the incomplete typedefs. They must precede every
// struct definition, because a struct may hold a HashMap by value.
func (g *gen) mapForwardDecls() {
	for _, name := range g.mapOrder {
		t := g.maps[name]
		g.w.line("typedef struct %s %s;", hashPairName(t), hashPairName(t))
		g.w.line("typedef struct %s %s;", name, name)
	}
}

// mapDefs emits the handle structs. A handle stores its slots behind a
// pointer, so its definition is order-independent and can precede the nominal
// types that embed it by value. The slot struct itself embeds the key and value
// by value, so it is emitted later, by mapPairDefs.
func (g *gen) mapDefs() {
	if len(g.mapOrder) == 0 {
		return
	}
	g.w.line("")
	hasStringKey := false
	for _, name := range g.mapOrder {
		if g.maps[name].Key.Kind == types.StringKind {
			hasStringKey = true
			break
		}
	}
	if hasStringKey {
		g.w.line("typedef struct { char *ptr; size_t len; } zx_mapkey_str;")
	}
	for _, name := range g.mapOrder {
		t := g.maps[name]
		pn, mn := hashPairName(t), mapTypeName(t)
		g.w.line("struct %s {", mn)
		g.w.indent++
		g.w.line("%s *entries;", pn)
		g.w.line("uint8_t *ctrl;")
		g.w.line("size_t len;")
		g.w.line("size_t cap;")
		g.w.indent--
		g.w.line("};")
	}
}

// mapPairDefs emits one open-addressing slot struct per map instantiation. The
// slot holds its key and value inline, so every nominal type reachable from
// them must already be complete: call this after the ordered type definitions.
func (g *gen) mapPairDefs() {
	if len(g.mapOrder) == 0 {
		return
	}
	for _, name := range g.mapOrder {
		t := g.maps[name]
		pn := hashPairName(t)
		g.w.line("struct %s {", pn)
		g.w.indent++
		g.w.line("%s key;", mapKeyStorageType(t))
		g.w.line("%s value;", ctype(t.Val))
		g.w.indent--
		g.w.line("};")
	}
}

// mapRuntime emits the hash and map helpers. It runs after dropFuncs so the
// element destructors they call have been declared.
func (g *gen) mapRuntime() {
	if len(g.mapOrder) == 0 {
		return
	}
	hasStrKey := false
	hasStringKey := false
	for _, name := range g.mapOrder {
		switch g.maps[name].Key.Kind {
		case types.Str:
			hasStrKey = true
		case types.StringKind:
			hasStringKey = true
		}
	}
	g.w.line("")
	g.w.line("// HashMap helpers")
	g.w.line("static uint64_t zx_hash_mix(uint64_t x) {")
	g.w.indent++
	g.w.line("x ^= x >> 30; x *= 0xBF58476D1CE4E5B9ULL;")
	g.w.line("x ^= x >> 27; x *= 0x94D049BB133111EBULL;")
	g.w.line("x ^= x >> 31;")
	g.w.line("return x;")
	g.w.indent--
	g.w.line("}")
	// The control byte of a full slot. The multiply spreads every bit of the
	// hash into the top ones: FNV-1a alone barely changes them between keys
	// that differ in their last byte.
	g.w.line("static inline uint8_t zx_hash_tag(size_t h) {")
	g.w.indent++
	g.w.line("return (uint8_t)(0x80 | (((uint64_t)h * 0x9E3779B97F4A7C15ULL) >> 57));")
	g.w.indent--
	g.w.line("}")
	if hasStrKey || hasStringKey {
		g.w.line("static uint64_t zx_hash_fnv(const unsigned char *p, size_t n) {")
		g.w.indent++
		g.w.line("uint64_t h = 1469598103934665603ULL;")
		g.w.line("for (size_t i = 0; i < n; i++) { h ^= p[i]; h *= 1099511628211ULL; }")
		g.w.line("return h;")
		g.w.indent--
		g.w.line("}")
	}
	for _, name := range g.mapOrder {
		g.emitMapRuntime(g.maps[name])
	}
}

func (g *gen) emitMapRuntime(t *types.Type) {
	kt, vt := ctype(t.Key), ctype(t.Val)
	ks := mapKeyStorageType(t)
	pn, mn := hashPairName(t), mapTypeName(t)
	hk, eq := hashKeyName(t), mapEqName(t)
	keyCopy, valCopy := t.Key.IsCopy(), t.Val.IsCopy()
	stringKey := t.Key.Kind == types.StringKind

	g.w.line("")
	g.w.line("// HashMap<%s, %s> helpers", t.Key, t.Val)
	if !g.hashSeen[hashKeyName(t)] {
		// One hasher per key type, however many maps share it.
		g.hashSeen[hashKeyName(t)] = true
		g.w.line("static size_t %s(%s key) {", hk, kt)
		g.w.indent++
		switch t.Key.Kind {
		case types.Str:
			g.w.line(`return (size_t)zx_hash_fnv((const unsigned char *)key, strlen(key));`)
		case types.StringKind:
			// Hash the String's own length, not strlen: a key may contain an
			// embedded NUL, and the borrowed-key lookup hashes the full byte
			// range, so both sides have to agree.
			g.w.line("return (size_t)zx_hash_fnv((const unsigned char *)key.ptr, key.len);")
		default:
			g.w.line("return (size_t)zx_hash_mix((uint64_t)key);")
		}
		g.w.indent--
		g.w.line("}")
		g.w.line("static int %s(%s a, %s b) {", eq, kt, kt)
		g.w.indent++
		switch t.Key.Kind {
		case types.Str:
			g.w.line(`return strcmp(a, b) == 0;`)
		case types.StringKind:
			g.w.line("return a.len == b.len && (a.len == 0 || memcmp(a.ptr, b.ptr, a.len) == 0);")
		default:
			g.w.line("return a == b;")
		}
		g.w.indent--
		g.w.line("}")
	}
	// INVARIANT: every probe indexes with `& (m->cap - 1)`, which is only a
	// modulo when cap is a power of two. It is: reserve starts from 4 and
	// doubles, and insert only ever calls it with 4 or `cap * 2`. A caller that
	// passed an arbitrary `want` (public reserve(n), say) would break the
	// masking silently, so changing this needs a `size_t cap = 1; while (cap <
	// want) cap <<= 1;` here first.
	g.w.line("static void zx_hashmap_reserve_%s(%s *m, size_t want) {", mn, mn)
	g.w.line("    if (want <= m->cap) return;")
	g.w.line("    size_t cap = m->cap ? m->cap : 4;")
	g.w.line("    while (cap < want) cap = (cap > SIZE_MAX / 2) ? want : cap * 2;")
	g.w.line("    if (cap > SIZE_MAX / (sizeof(%s) + 1)) zx_panicf(\"capacity overflow\");", pn)
	g.w.line("    %s *np = (%s *)calloc(cap, sizeof(%s) + 1);", pn, pn, pn)
	g.w.line(`    if (!np) zx_panicf("out of memory");`)
	g.w.line("    uint8_t *nc = (uint8_t *)(np + cap);")
	g.w.line("    if (m->entries) {")
	g.w.indent++
	g.w.line("for (size_t i = 0; i < m->cap; i++) {")
	g.w.indent++
	g.w.line("if (m->ctrl[i]) {")
	g.w.indent++
	if stringKey {
		g.w.line("size_t idx = (size_t)zx_hash_fnv((const unsigned char *)m->entries[i].key.ptr, m->entries[i].key.len) %% cap;")
	} else {
		g.w.line("size_t idx = %s(m->entries[i].key) %% cap;", hk)
	}
	g.w.line("while (nc[idx]) idx = (idx + 1) %% cap;")
	g.w.line("nc[idx] = m->ctrl[i];")
	g.w.line("np[idx] = m->entries[i];")
	g.w.indent--
	g.w.line("}")
	g.w.indent--
	g.w.line("}")
	g.w.line("free(m->entries);")
	g.w.indent--
	g.w.line("    }")
	g.w.line("    m->entries = np;")
	g.w.line("    m->ctrl = nc;")
	g.w.line("    m->cap = cap;")
	g.w.line("}")

	// probe emits the lookup of `key`: idx ends on its slot, or on the empty
	// slot that ends its run.
	probe := func() {
		g.w.line("    size_t h = %s(key);", hk)
		g.w.line("    uint8_t tag = zx_hash_tag(h);")
		g.w.line("    size_t idx = h & (m->cap - 1);")
		if stringKey {
			g.w.line("    while (m->ctrl[idx] && !(m->ctrl[idx] == tag && m->entries[idx].key.len == key.len && (key.len == 0 || memcmp(m->entries[idx].key.ptr, key.ptr, key.len) == 0))) idx = (idx + 1) & (m->cap - 1);")
		} else {
			g.w.line("    while (m->ctrl[idx] && !(m->ctrl[idx] == tag && %s(m->entries[idx].key, key))) idx = (idx + 1) & (m->cap - 1);", eq)
		}
	}

	g.w.line("static int zx_hashmap_insert_%s(%s *m, %s key, %s value, %s *out) {", mn, mn, kt, vt, vt)
	g.w.line("    if (m->cap == 0) {")
	g.w.line("        zx_hashmap_reserve_%s(m, 4);", mn)
	g.w.line("    } else if (m->len * 10 >= m->cap * 7) {")
	g.w.line("        zx_hashmap_reserve_%s(m, m->cap * 2);", mn)
	g.w.line("    }")
	probe()
	g.w.line("    if (m->ctrl[idx]) {")
	g.w.indent++
	g.w.line("%s zx_old = m->entries[idx].value;", vt)
	g.w.line("m->entries[idx].value = value;")
	if t.Key.NeedsDrop() {
		g.w.line("zx_drop_%s(&key);", typeMangle(t.Key))
	}
	if !valCopy {
		g.w.line("memset(&value, 0, sizeof(value));")
	}
	g.w.line("*out = zx_old;")
	if !valCopy {
		g.w.line("memset(&zx_old, 0, sizeof(zx_old));")
	}
	g.w.line("return 1;")
	g.w.indent--
	g.w.line("    }")
	g.w.line("    m->ctrl[idx] = tag;")
	if stringKey {
		g.w.line("    m->entries[idx].key.ptr = key.ptr;")
		g.w.line("    m->entries[idx].key.len = key.len;")
	} else {
		g.w.line("    m->entries[idx].key = key;")
	}
	if !keyCopy {
		g.w.line("    memset(&key, 0, sizeof(key));")
	}
	g.w.line("    m->entries[idx].value = value;")
	if !valCopy {
		g.w.line("    memset(&value, 0, sizeof(value));")
	}
	g.w.line("    m->len++;")
	g.w.line("    return 0;")
	g.w.line("}")

	g.w.line("static int zx_hashmap_get_%s(%s *m, %s key, %s **out) {", mn, mn, kt, vt)
	g.w.line("    if (m->cap == 0 || m->entries == NULL) return 0;")
	probe()
	g.w.line("    if (!m->ctrl[idx]) return 0;")
	g.w.line("    *out = &m->entries[idx].value;")
	g.w.line("    return 1;")
	g.w.line("}")

	g.w.line("static int zx_hashmap_remove_%s(%s *m, %s key, %s *out) {", mn, mn, kt, vt)
	g.w.line("    if (m->cap == 0 || m->entries == NULL) return 0;")
	probe()
	g.w.line("    if (!m->ctrl[idx]) return 0;")
	g.w.line("    *out = m->entries[idx].value;")
	if stringKey {
		g.w.line("    free(m->entries[idx].key.ptr);")
	} else if t.Key.NeedsDrop() {
		g.w.line("    zx_drop_%s(&m->entries[idx].key);", typeMangle(t.Key))
	}
	g.w.line("    memset(&m->entries[idx].value, 0, sizeof(%s));", vt)
	g.w.line("    memset(&m->entries[idx].key, 0, sizeof(%s));", ks)
	g.w.line("    m->ctrl[idx] = 0;")
	g.w.line("    m->len--;")
	g.w.line("    size_t hole = idx, j = (idx + 1) & (m->cap - 1);")
	g.w.line("    while (m->ctrl[j]) {")
	if stringKey {
		g.w.line("        size_t home = (size_t)zx_hash_fnv((const unsigned char *)m->entries[j].key.ptr, m->entries[j].key.len) & (m->cap - 1);")
	} else {
		g.w.line("        size_t home = %s(m->entries[j].key) & (m->cap - 1);", hk)
	}
	g.w.line("        if ((j > hole && (home <= hole || home > j)) || (j < hole && home <= hole && home > j)) {")
	g.w.line("            m->entries[hole] = m->entries[j];")
	g.w.line("            m->ctrl[hole] = m->ctrl[j];")
	g.w.line("            memset(&m->entries[j], 0, sizeof(m->entries[j]));")
	g.w.line("            m->ctrl[j] = 0;")
	g.w.line("            hole = j;")
	g.w.line("        }")
	g.w.line("        j = (j + 1) & (m->cap - 1);")
	g.w.line("    }")
	g.w.line("    return 1;")
	g.w.line("}")

	g.w.line("static int zx_hashmap_contains_%s(%s *m, %s key) {", mn, mn, kt)
	g.w.line("    if (m->cap == 0 || m->entries == NULL) return 0;")
	probe()
	g.w.line("    return m->ctrl[idx] != 0;")
	g.w.line("}")

	g.w.line("static void zx_hashmap_clear_%s(%s *m) {", mn, mn)
	g.w.line("    if (m->entries) {")
	g.w.indent++
	g.w.line("        for (size_t i = 0; i < m->cap; i++) {")
	g.w.indent++
	g.w.line("            if (m->ctrl[i]) {")
	g.w.indent++
	if stringKey {
		g.w.line("free(m->entries[i].key.ptr);")
	} else if t.Key.NeedsDrop() {
		g.w.line("zx_drop_%s(&m->entries[i].key);", typeMangle(t.Key))
	}
	if t.Val.NeedsDrop() {
		g.w.line("zx_drop_%s(&m->entries[i].value);", typeMangle(t.Val))
	}
	g.w.line("memset(&m->entries[i].key, 0, sizeof(%s));", ks)
	g.w.line("memset(&m->entries[i].value, 0, sizeof(%s));", vt)
	g.w.indent--
	g.w.line("            }")
	g.w.indent--
	g.w.line("        }")
	g.w.line("        free(m->entries);")
	g.w.line("        m->entries = NULL;")
	g.w.line("        m->ctrl = NULL;")
	g.w.indent--
	g.w.line("    }")
	g.w.line("    m->len = 0;")
	g.w.line("    m->cap = 0;")
	g.w.line("}")

	// Snapshot the keys (or values) into a fresh Vec. The table's slot order is
	// an implementation detail and there is no iterator, so this is how a map's
	// contents get visited at all. Keys/values are cloned, never moved, so the
	// map keeps ownership.
	for _, part := range []struct {
		suffix string
		t      *types.Type
		field  string
	}{
		{"keys", t.Key, "key"},
		{"values", t.Val, "value"},
	} {
		vn := vecTypeName(&types.Type{Kind: types.VecKind, Elem: part.t})
		ct := ctype(part.t)
		g.w.line("")
		g.w.line("static %s zx_hashmap_%s_%s(%s *m) {", vn, part.suffix, mn, mn)
		g.w.line("    %s out = { 0 };", vn)
		g.w.line(`    if (m->cap == 0 || m->entries == NULL) return out;`)
		g.w.line("    zx_vec_reserve_%s(&out, m->len);", vn)
		g.w.line("    for (size_t i = 0; i < m->cap; i++) {")
		g.w.line("        if (m->ctrl[i]) {")
		switch {
		case part.t.IsCopy():
			g.w.line("            %s v = m->entries[i].%s;", ct, part.field)
		case part.t.Kind == types.StringKind:
			if part.field == "key" && stringKey {
				g.w.line("            zx_String zx__k = { m->entries[i].key.ptr, m->entries[i].key.len, m->entries[i].key.len + 1 };")
				g.w.line("            %s v = zx_string_clone(&zx__k);", ct)
			} else {
				g.w.line("            %s v = zx_string_clone(&m->entries[i].%s);", ct, part.field)
			}
		default:
			// A non-Copy type with no clone helper is not supported yet; the
			// checker rejects the call before reaching here.
			g.w.line("            %s v = m->entries[i].%s;", ct, part.field)
		}
		g.w.line("            zx_vec_push_%s(&out, v);", vn)
		g.w.line("        }")
		g.w.line("    }")
		g.w.line("    return out;")
		g.w.line("}")
	}
	if t.Key.Kind == types.StringKind {
		g.w.line("")
		g.w.line("/* Borrowed-key lookups for maps keyed by String: hash and compare over")
		g.w.line(" * the bytes of the borrowed `str`, with no key allocation. */")
		// The lookup key's length is measured once and reused: the hash needs
		// it, and comparing against the stored key can use the String's own
		// length instead of calling strcmp, which would measure the stored key
		// on every probe. A length mismatch settles most mismatches without
		// touching memory.
		strProbe := func() {
			g.w.line("    size_t keylen = strlen(key);")
			g.w.line("    size_t h = (size_t)zx_hash_fnv((const unsigned char *)key, keylen);")
			g.w.line("    uint8_t tag = zx_hash_tag(h);")
			g.w.line("    size_t idx = h & (m->cap - 1);")
			g.w.line("    while (m->ctrl[idx]) {")
			g.w.line("        const zx_mapkey_str *k = &m->entries[idx].key;")
			g.w.line("        if (m->ctrl[idx] == tag && k->len == keylen && (keylen == 0 || memcmp(k->ptr, key, keylen) == 0)) break;")
			g.w.line("        idx = (idx + 1) & (m->cap - 1);")
			g.w.line("    }")
		}
		g.w.line("static int zx_hashmap_get_strkey_%s(%s *m, const char *key, %s **out) {", mn, mn, vt)
		g.w.line("    if (m->cap == 0 || m->entries == NULL) return 0;")
		strProbe()
		g.w.line("    if (!m->ctrl[idx]) return 0;")
		g.w.line("    *out = &m->entries[idx].value;")
		g.w.line("    return 1;")
		g.w.line("}")
		g.w.line("static int zx_hashmap_contains_strkey_%s(%s *m, const char *key) {", mn, mn)
		g.w.line("    if (m->cap == 0 || m->entries == NULL) return 0;")
		strProbe()
		g.w.line("    return m->ctrl[idx] != 0;")
		g.w.line("}")
	}
}

// mapCtorValue lowers `HashMap::new()`.
func (g *gen) mapCtorValue(x *ast.CallExpr, name string) string {
	t := g.info.TypeOf(x)
	if t == nil || t.Kind != types.MapKind {
		return "0 /* unresolved HashMap */"
	}
	if name == "new" || len(x.Args) == 0 {
		return "((" + ctype(t) + "){ 0 })"
	}
	return "0 /* unsupported HashMap constructor */"
}

// optionExpr builds an `Option<elem>` from a hit condition and a value
// expression: `Some(value)` when cond holds, `None` otherwise. It mirrors
// popOption for Vec but is generic over the payload type, so it also serves
// the reference payload of `HashMap::get`.
func optionExpr(opt, elem *types.Type, cond, val string) string {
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
	fmt.Fprintf(&b, "%s %s; if (%s) { %s %s = %s; %s = ((%s){ .tag = %d, .u.v%d = { .%s = %s } }); } else { %s = ((%s){ .tag = %d }); } %s;",
		rt, res, cond, ot, el, val, res, rt, someTag, someTag, someField, el, res, rt, noneTag, res)
	return b.String()
}

// mapKeyArg lowers a lookup key. Lookups borrow their key: a place is passed
// as-is (the helper takes it by value and only hashes/compares it, so the
// original keeps ownership), while a non-place owning temporary is bound to a
// local and dropped after the helper returns.
func (g *gen) mapKeyArg(e ast.Expr, key *types.Type) (prelude, expr, postlude string) {
	if key != nil && key.NeedsDrop() && !ast.IsPlace(e) {
		tm := g.tmpName()
		return ctype(key) + " " + tm + " = " + g.value(e) + "; ",
			tm,
			" zx_drop_" + typeMangle(key) + "(&" + tm + ");"
	}
	return "", g.value(e), ""
}

// strKeyArg lowers an argument for a `str` parameter, which is a borrowed
// `const char *` at the C boundary. An owning `String` argument is bound to a
// local (so its buffer outlives the call) and freed afterwards; a `str` or a
// place passes straight through.
func (g *gen) strKeyArg(e ast.Expr) (prelude, expr, postlude string) {
	t := g.info.TypeOf(e)
	if t == nil || t.Kind != types.StringKind {
		return "", g.value(e), ""
	}
	if ast.IsPlace(e) {
		return "", "zx_string_as_str(&" + g.value(e) + ")", ""
	}
	tm := g.tmpName()
	return "zx_String " + tm + " = " + g.value(e) + "; ",
		"zx_string_as_str(&" + tm + ")",
		" zx_drop_String(&" + tm + ");"
}

// mapMethodCall lowers a builtin method call on a `HashMap<K, V>`.
func (g *gen) mapMethodCall(x *ast.MethodCallExpr) string {
	t := types.Deref(g.info.TypeOf(x.Recv))
	if t == nil || t.Kind != types.MapKind {
		return "0 /* unresolved HashMap method */"
	}
	mn := mapTypeName(t)
	rt := g.info.TypeOf(x)
	recv, prologue, epilogue := g.methodReceiver(x.Recv, t)
	switch x.Name {
	case "len":
		return g.tempRecv(prologue, "", "("+recv+").len", epilogue, rt)
	case "is_empty":
		return g.tempRecv(prologue, "", "(("+recv+").len == 0)", epilogue, rt)
	case "clear":
		return g.tempRecv(prologue, "", "zx_hashmap_clear_"+mn+"(&"+recv+")", epilogue, rt)
	case "insert":
		res := g.tmpName()
		// `m.insert(st.name.clone(), st)` moves out of the same struct it reads,
		// so the two arguments are pinned to temporaries in source order.
		keyArg, valArg := g.consume(x.Args[0]), g.consume(x.Args[1])
		sdecls, sps, sclears, _ := g.stabilizeArgs([]string{keyArg, valArg}, []*types.Type{t.Key, t.Val})
		expr := "({ " + prologue
		for _, d := range sdecls {
			expr += d + " "
		}
		expr += ctype(rt) + " " + res + "; " + ctype(t.Val) + " zx__old;" +
			" int zx__hit = zx_hashmap_insert_" + mn + "(&" + recv + ", " +
			sps[0] + ", " + sps[1] + ", &zx__old);" + epilogue +
			" " + res + " = ({" + optionExpr(rt, t.Val, "zx__hit", "zx__old") + "}); "
		for _, d := range sclears {
			expr += d + " "
		}
		expr += res + "; })"
		return expr
	case "get", "get_mut":
		res := g.tmpName()
		keyPre, keyExpr, keyPost := g.mapKeyArg(x.Args[0], t.Key)
		elem := types.RefTo(t.Val, false)
		if x.Name == "get_mut" {
			elem = types.RefTo(t.Val, true)
		}
		expr := "({ " + prologue + keyPre + ctype(rt) + " " + res + "; " + ctype(t.Val) + " *zx__p;" +
			" int zx__hit = zx_hashmap_get_" + mn + "(&" + recv + ", " +
			keyExpr + ", &zx__p);" + keyPost + epilogue +
			" " + optionExpr(rt, elem, "zx__hit", "zx__p") + "; })"
		return expr
	case "get_str", "get_mut_str":
		// The runtime takes a borrowed `const char *`, so a `String` argument
		// must be viewed as `str` here (temporary bound and freed), exactly as
		// the builtin `get`/`insert` paths do through withArgs/mapKeyArg.
		res := g.tmpName()
		keyPre, keyExpr, keyPost := g.strKeyArg(x.Args[0])
		elem := types.RefTo(t.Val, false)
		if x.Name == "get_mut_str" {
			elem = types.RefTo(t.Val, true)
		}
		return "({ " + prologue + keyPre + ctype(rt) + " " + res + "; " + ctype(t.Val) + " *zx__p;" +
			" int zx__hit = zx_hashmap_get_strkey_" + mn + "(&" + recv + ", " +
			keyExpr + ", &zx__p);" + keyPost + epilogue +
			" " + optionExpr(rt, elem, "zx__hit", "zx__p") + "; })"
	case "remove":
		res := g.tmpName()
		keyPre, keyExpr, keyPost := g.mapKeyArg(x.Args[0], t.Key)
		expr := "({ " + prologue + keyPre + ctype(rt) + " " + res + "; " + ctype(t.Val) + " zx__old;" +
			" int zx__hit = zx_hashmap_remove_" + mn + "(&" + recv + ", " +
			keyExpr + ", &zx__old);" + keyPost + epilogue +
			" " + optionExpr(rt, t.Val, "zx__hit", "zx__old") + "; })"
		return expr
	case "contains_key":
		keyPre, keyExpr, keyPost := g.mapKeyArg(x.Args[0], t.Key)
		res := g.tmpName()
		return "({ " + prologue + keyPre + "bool " + res + " = (bool)zx_hashmap_contains_" + mn + "(&" + recv + ", " +
			keyExpr + ");" + keyPost + epilogue + " " + res + "; })"
	case "keys_vec", "values_vec":
		suffix := "keys"
		if x.Name == "values_vec" {
			suffix = "values"
		}
		return g.tempRecv(prologue, "", "zx_hashmap_"+suffix+"_"+mn+"(&"+recv+")", epilogue, rt)
	case "contains_str":
		res := g.tmpName()
		keyPre, keyExpr, keyPost := g.strKeyArg(x.Args[0])
		return g.tempRecv(prologue, keyPre+"bool "+res+" = (bool)zx_hashmap_contains_strkey_"+mn+"(&"+recv+", "+
			keyExpr+");"+keyPost, res, epilogue, rt)
	}
	return "0 /* unhandled HashMap method */"
}
