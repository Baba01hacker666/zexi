package ast

// CalleeName returns the declared name a call target spells: an identifier or
// a single-segment path. Qualified paths and expression callees return false.
func CalleeName(e Expr) (string, bool) {
	switch x := e.(type) {
	case *IdentExpr:
		return x.Name, true
	case *PathExpr:
		if len(x.Segments) == 1 {
			return x.Segments[0], true
		}
	}
	return "", false
}
