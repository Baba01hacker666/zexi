package ast

import (
	"reflect"

	"zexi/internal/token"
)

// Walk calls fn for every expression in root, parents before children.
//
// The walk is reflection-based, so a new AST node kind is covered
// automatically. That matters for call-graph reachability: a missed expression
// would silently drop a call edge and prune a function the program still uses.
func Walk(root any, fn func(Expr)) {
	spanPkg := reflect.TypeOf(token.Span{}).PkgPath()
	var walk func(reflect.Value)
	walk = func(v reflect.Value) {
		if !v.IsValid() {
			return
		}
		switch v.Kind() {
		case reflect.Pointer, reflect.Interface:
			if v.IsNil() {
				return
			}
			if e, ok := v.Interface().(Expr); ok {
				fn(e)
			}
			walk(v.Elem())
		case reflect.Struct:
			if v.Type().PkgPath() == spanPkg {
				return // source positions carry no expressions
			}
			for i := 0; i < v.NumField(); i++ {
				walk(v.Field(i))
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < v.Len(); i++ {
				walk(v.Index(i))
			}
		}
	}
	walk(reflect.ValueOf(root))
}
