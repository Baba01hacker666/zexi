// Package lexer implements a hand-written scanner for Zexi. The scanner is
// deliberately simple and total: given any byte sequence it terminates and
// never panics, reporting lexical errors as diagnostics. This property is
// asserted by the fuzz test in lexer_test.go.
package lexer

import (
	"zexi/internal/diag"
	"zexi/internal/token"
)

// Lexer turns a source buffer into a stream of tokens.
type Lexer struct {
	fileID int
	base   int // offset of src[0] in the shared span space (see diag.File.Base)
	src    []byte
	off    int // byte offset of the next unread byte
	line   int // 1-based
	col    int // 1-based, byte-counted

	errs []diag.Diagnostic
}

// New returns a Lexer over src. fileID identifies the file for diagnostics;
// base is the offset of src[0] in the shared span space, so tokens from
// several files occupy disjoint offset ranges (0 for a single file).
func New(fileID, base int, src []byte) *Lexer {
	return &Lexer{fileID: fileID, base: base, src: src, line: 1, col: 1}
}

// Errors returns the lexical diagnostics collected so far.
func (l *Lexer) Errors() []diag.Diagnostic { return l.errs }

// All scans the whole input and returns the tokens, including a trailing EOF
// token. It is a convenience for tests and the `tokenize` driver command.
func (l *Lexer) All() []token.Token {
	// Source bytes per token averages around four (identifiers, literals, and
	// inter-token whitespace), so this caps the growth reallocations without
	// over-reserving for the common case.
	toks := make([]token.Token, 0, (len(l.src)-l.off)/4+16)
	for {
		t := l.Next()
		toks = append(toks, t)
		if t.Kind == token.KindEOF {
			return toks
		}
	}
}

// Next returns the next token. At end of input it repeatedly returns EOF.
func (l *Lexer) Next() token.Token {
	l.skipTrivia()

	startPos, startOff := l.pos(), l.off
	if l.atEnd() {
		return token.Token{Kind: token.KindEOF, Pos: startPos, End: token.Pos(startOff + l.base)}
	}

	c := l.peek()
	switch {
	// Prefix forms must be checked before the generic identifier case.
	case c == 'r' && l.atRawString():
		return l.scanRawString(startPos)
	case c == 'f' && l.peekAt(1) == '"':
		return l.scanFString(startPos, startOff)
	case c == 'b' && l.peekAt(1) == '\'':
		return l.scanChar(startPos, startOff, true)
	case isIdentStart(c):
		return l.scanIdent(startPos, startOff)
	case isDigit(c):
		return l.scanNumber(startPos, startOff)
	case c == '"' && l.peekAt(1) == '"' && l.peekAt(2) == '"':
		return l.scanTripleString(startPos, startOff)
	case c == '"':
		return l.scanString(startPos, startOff)
	case c == '\'':
		return l.scanChar(startPos, startOff, false)
	default:
		return l.scanOperator(startPos, startOff)
	}
}

// --- trivia ---------------------------------------------------------------

func (l *Lexer) skipTrivia() {
	for !l.atEnd() {
		switch l.peek() {
		case ' ', '\t', '\r', '\n':
			l.advance()
		case '/':
			switch l.peekAt(1) {
			case '/':
				for !l.atEnd() && l.peek() != '\n' {
					l.advance()
				}
			case '*':
				l.skipBlockComment()
			default:
				return
			}
		case '#':
			// A `#` that does not open an attribute (`#[...]`) starts a
			// Python-style line comment. This also covers `#!` shebang
			// lines at the top of a script.
			if l.peekAt(1) == '[' {
				return
			}
			for !l.atEnd() && l.peek() != '\n' {
				l.advance()
			}
		default:
			return
		}
	}
}

// skipBlockComment consumes a /* ... */ comment, supporting nesting. An
// unterminated comment is reported at its start.
func (l *Lexer) skipBlockComment() {
	startOff := l.off
	l.advance() // '/'
	l.advance() // '*'
	depth := 1
	for depth > 0 {
		if l.atEnd() {
			l.errs = append(l.errs, diag.New("E0003", "unterminated block comment").
				WithSpan(token.Span{Start: token.Pos(startOff + l.base), End: token.Pos(l.off + l.base)}))
			return
		}
		if l.peek() == '/' && l.peekAt(1) == '*' {
			depth++
			l.advance()
			l.advance()
			continue
		}
		if l.peek() == '*' && l.peekAt(1) == '/' {
			depth--
			l.advance()
			l.advance()
			continue
		}
		l.advance()
	}
}

// --- identifiers ----------------------------------------------------------

func (l *Lexer) scanIdent(startPos token.Position, startOff int) token.Token {
	for !l.atEnd() && isIdentContinue(l.peek()) {
		l.advance()
	}
	text := string(l.src[startOff:l.off])
	if text == "_" {
		return l.tok(token.KindUnderscore, "", startPos)
	}
	if k, ok := token.Lookup(text); ok {
		return l.tok(k, text, startPos)
	}
	return l.tok(token.KindIdentifier, text, startPos)
}

// --- numbers --------------------------------------------------------------

func (l *Lexer) scanNumber(startPos token.Position, startOff int) token.Token {
	kind := token.KindInteger

	if l.peek() == '0' {
		switch l.peekAt(1) {
		case 'x', 'X':
			l.advance()
			l.advance()
			if !isHexDigit(l.peek()) {
				l.errorf("E0005", startPos, "hexadecimal literal requires at least one digit")
			}
			l.consumeDigits(isHexDigit)
			l.checkUnderscores(l.lit(startOff), startPos)
			return l.tok(kind, l.lit(startOff), startPos)
		case 'b', 'B':
			l.advance()
			l.advance()
			if !isBinDigit(l.peek()) {
				l.errorf("E0005", startPos, "binary literal requires at least one digit")
			}
			l.consumeDigits(isBinDigit)
			l.checkUnderscores(l.lit(startOff), startPos)
			return l.tok(kind, l.lit(startOff), startPos)
		case 'o', 'O':
			l.advance()
			l.advance()
			if !isOctDigit(l.peek()) {
				l.errorf("E0005", startPos, "octal literal requires at least one digit")
			}
			l.consumeDigits(isOctDigit)
			l.checkUnderscores(l.lit(startOff), startPos)
			return l.tok(kind, l.lit(startOff), startPos)
		}
	}

	l.consumeDigits(isDigit)

	// A fraction requires a digit after the dot, so `1..2` stays a range and
	// `1.foo` stays field access.
	if l.peek() == '.' && isDigit(l.peekAt(1)) {
		kind = token.KindFloat
		l.advance() // '.'
		l.consumeDigits(isDigit)
	}
	if c := l.peek(); c == 'e' || c == 'E' {
		if d := l.peekAt(1); isDigit(d) || ((d == '+' || d == '-') && isDigit(l.peekAt(2))) {
			kind = token.KindFloat
			l.advance() // e
			if l.peek() == '+' || l.peek() == '-' {
				l.advance()
			}
			l.consumeDigits(isDigit)
		}
	}
	l.checkUnderscores(l.lit(startOff), startPos)
	return l.tok(kind, l.lit(startOff), startPos)
}

// checkUnderscores rejects misplaced `_` separators in a numeric literal
// (`1_`, `1__2`, `0x_FF`): each underscore must sit between two digits.
func (l *Lexer) checkUnderscores(lit string, startPos token.Position) {
	for i := range len(lit) {
		if lit[i] != '_' {
			continue
		}
		if i == 0 || i == len(lit)-1 || !isHexDigit(lit[i-1]) || !isHexDigit(lit[i+1]) {
			l.errorf("E0005", startPos, "underscores in a numeric literal must sit between digits")
			return
		}
	}
}

func (l *Lexer) consumeDigits(pred func(byte) bool) {
	for !l.atEnd() {
		c := l.peek()
		if pred(c) || c == '_' {
			l.advance()
			continue
		}
		return
	}
}

// --- strings and chars ----------------------------------------------------

func (l *Lexer) scanString(startPos token.Position, startOff int) token.Token {
	l.advance() // opening quote
	for {
		if l.atEnd() {
			l.errorf("E0001", startPos, "unterminated string literal")
			break
		}
		c := l.advance()
		if c == '\\' {
			l.advance() // skip the escaped byte; decoding happens later
			continue
		}
		if c == '"' {
			break
		}
		if c == '\n' {
			l.errorf("E0001", startPos, "unterminated string literal")
			break
		}
	}
	// Lit is the inner text (quotes excluded); escapes are decoded downstream.
	inner := l.innerLit(startOff)
	return l.tok(token.KindString, inner, startPos)
}

// scanTripleString scans `""" ... """`, a raw string that may contain quotes,
// newlines, and backslashes without escaping — which is what a block of C (or
// HTML, or SQL) usually needs. Its value is a `str`, like `r"..."`, so nothing
// downstream has to know where it came from.
func (l *Lexer) scanTripleString(startPos token.Position, startOff int) token.Token {
	start := l.off + 3
	l.advance()
	l.advance()
	l.advance()
	for {
		if l.atEnd() {
			l.errorf("E0001", startPos, "unterminated `\"\"\"` string")
			return l.tok(token.KindRawString, l.safeSlice(start, l.off), startPos)
		}
		if l.peek() == '"' && l.peekAt(1) == '"' && l.peekAt(2) == '"' {
			content := l.safeSlice(start, l.off)
			l.advance()
			l.advance()
			l.advance()
			return l.tok(token.KindRawString, content, startPos)
		}
		l.advance()
	}
}

// scanFString scans an interpolated string `f"..."`. The literal keeps its
// raw inner text (escapes and `{expr}` holes intact); the parser splits it
// into literal chunks and expressions.
func (l *Lexer) scanFString(startPos token.Position, startOff int) token.Token {
	l.advance() // 'f'
	l.advance() // opening quote
	// The literal ends at the first unescaped `"` that is not inside a `{...}`
	// hole. Inside a hole there may be a nested string or char literal whose
	// own quotes (and braces) must not end the outer f-string, so the scanner
	// tracks hole depth and, within a hole, the nested literal it is inside:
	//
	//     f"nested {"quoted"} works"      // the hole holds a string literal
	//     f"{ if a { 1 } else { 2 } }"    // braces nest inside the hole
	//
	// `{{` and `}}` are literal braces and do not open a hole.
	depth := 0
	var inQuote byte // 0 when not inside a nested literal, else '"' or '\''
	for {
		if l.atEnd() {
			l.errorf("E0001", startPos, "unterminated string literal")
			break
		}
		c := l.advance()
		if inQuote != 0 {
			if c == '\\' {
				if !l.atEnd() {
					l.advance()
				}
				continue
			}
			if byte(c) == inQuote {
				inQuote = 0
			}
			continue
		}
		if depth > 0 {
			switch c {
			case '"', '\'':
				inQuote = byte(c)
			case '{':
				depth++
			case '}':
				depth--
			}
			continue
		}
		switch c {
		case '\\':
			l.advance() // skip the escaped byte; decoding happens later
		case '"':
			// Lit is the inner text (the `f"` prefix and closing quote excluded).
			inner := l.safeSlice(startOff+2, l.off-1)
			return l.tok(token.KindFString, inner, startPos)
		case '\n':
			l.errorf("E0001", startPos, "unterminated string literal")
			inner := l.safeSlice(startOff+2, l.off-1)
			return l.tok(token.KindFString, inner, startPos)
		case '{':
			if l.peek() == '{' {
				l.advance() // `{{` is a literal brace, not a hole
			} else {
				depth = 1
			}
		}
	}
	inner := l.safeSlice(startOff+2, maxInt(l.off-1, startOff+2))
	return l.tok(token.KindFString, inner, startPos)
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// atRawString reports whether the cursor is at a raw string: `r"..."`,
// `r#"..."#`, `r##"..."##`, and so on. The `#` run lets the literal contain
// bare double quotes.
func (l *Lexer) atRawString() bool {
	if l.peek() != 'r' {
		return false
	}
	i := 1
	for l.peekAt(i) == '#' {
		i++
	}
	return l.peekAt(i) == '"'
}

func (l *Lexer) scanRawString(startPos token.Position) token.Token {
	l.advance() // 'r'
	hashes := 0
	for l.peek() == '#' {
		hashes++
		l.advance()
	}
	l.advance() // opening quote
	contentStart := l.off
	for {
		if l.atEnd() {
			l.errorf("E0001", startPos, "unterminated raw string literal")
			return l.tok(token.KindRawString, l.safeSlice(contentStart, l.off), startPos)
		}
		if l.peek() == '"' {
			closed := true
			for i := range hashes {
				if l.peekAt(1+i) != '#' {
					closed = false
					break
				}
			}
			if closed {
				contentEnd := l.off
				l.advance() // closing quote
				for range hashes {
					l.advance()
				}
				inner := l.safeSlice(contentStart, contentEnd)
				return l.tok(token.KindRawString, inner, startPos)
			}
		}
		l.advance()
	}
}

func (l *Lexer) scanChar(startPos token.Position, startOff int, isByte bool) token.Token {
	if isByte {
		l.advance() // 'b'
	}
	l.advance() // opening quote
	for {
		if l.atEnd() {
			l.errorf("E0001", startPos, "unterminated char literal")
			break
		}
		c := l.advance()
		if c == '\\' {
			l.advance()
			continue
		}
		if c == '\'' {
			break
		}
		if c == '\n' {
			l.errorf("E0001", startPos, "unterminated char literal")
			break
		}
	}
	kind := token.KindChar
	inner := l.innerLit(startOff)
	if isByte {
		kind = token.KindByteChar
		inner = l.safeSlice(startOff+2, l.off-1)
	}
	return l.tok(kind, inner, startPos)
}

// --- operators ------------------------------------------------------------

func (l *Lexer) scanOperator(startPos token.Position, startOff int) token.Token {
	// Longest-match first, dispatched on the first byte. A switch keeps the
	// common single-character punctuation cases to one comparison instead of
	// a linear scan over every operator, and avoids allocating on each probe.
	kind, n := token.KindInvalid, 1
	switch l.peek() {
	case '<':
		switch l.peekAt(1) {
		case '<':
			if l.peekAt(2) == '=' {
				kind, n = token.KindShlEq, 3
			} else {
				kind, n = token.KindShl, 2
			}
		case '=':
			kind, n = token.KindLe, 2
		default:
			kind = token.KindLt
		}
	case '>':
		switch l.peekAt(1) {
		case '>':
			if l.peekAt(2) == '=' {
				kind, n = token.KindShrEq, 3
			} else {
				kind, n = token.KindShr, 2
			}
		case '=':
			kind, n = token.KindGe, 2
		default:
			kind = token.KindGt
		}
	case '.':
		switch {
		case l.peekAt(1) == '.' && l.peekAt(2) == '.':
			kind, n = token.KindEllipsis, 3
		case l.peekAt(1) == '.' && l.peekAt(2) == '=':
			kind, n = token.KindDotDotEq, 3
		case l.peekAt(1) == '.':
			kind, n = token.KindDotDot, 2
		default:
			kind = token.KindDot
		}
	case '=':
		switch l.peekAt(1) {
		case '=':
			kind, n = token.KindEqEq, 2
		case '>':
			kind, n = token.KindFatArrow, 2
		default:
			kind = token.KindEq
		}
	case '!':
		if l.peekAt(1) == '=' {
			kind, n = token.KindBangEq, 2
		} else {
			kind = token.KindBang
		}
	case '&':
		switch l.peekAt(1) {
		case '&':
			kind, n = token.KindAmpAmp, 2
		case '=':
			kind, n = token.KindAmpEq, 2
		default:
			kind = token.KindAmp
		}
	case '|':
		switch l.peekAt(1) {
		case '|':
			kind, n = token.KindPipePipe, 2
		case '=':
			kind, n = token.KindPipeEq, 2
		default:
			kind = token.KindPipe
		}
	case '+':
		// `+%` is the wrapping form: `%` cannot start an operand, so it never
		// begins anything else.
		switch {
		case l.peekAt(1) == '%' && l.peekAt(2) == '=':
			kind, n = token.KindPlusPctEq, 3
		case l.peekAt(1) == '%':
			kind, n = token.KindPlusPct, 2
		case l.peekAt(1) == '=':
			kind, n = token.KindPlusEq, 2
		default:
			kind = token.KindPlus
		}
	case '-':
		switch {
		case l.peekAt(1) == '%' && l.peekAt(2) == '=':
			kind, n = token.KindMinusPctEq, 3
		case l.peekAt(1) == '%':
			kind, n = token.KindMinusPct, 2
		case l.peekAt(1) == '=':
			kind, n = token.KindMinusEq, 2
		case l.peekAt(1) == '>':
			kind, n = token.KindArrow, 2
		default:
			kind = token.KindMinus
		}
	case '*':
		switch {
		case l.peekAt(1) == '%' && l.peekAt(2) == '=':
			kind, n = token.KindStarPctEq, 3
		case l.peekAt(1) == '%':
			kind, n = token.KindStarPct, 2
		case l.peekAt(1) == '=':
			kind, n = token.KindStarEq, 2
		default:
			kind = token.KindStar
		}
	case '/':
		if l.peekAt(1) == '=' {
			kind, n = token.KindSlashEq, 2
		} else {
			kind = token.KindSlash
		}
	case '%':
		if l.peekAt(1) == '=' {
			kind, n = token.KindPercentEq, 2
		} else {
			kind = token.KindPercent
		}
	case '^':
		if l.peekAt(1) == '=' {
			kind, n = token.KindCaretEq, 2
		} else {
			kind = token.KindCaret
		}
	case ':':
		if l.peekAt(1) == ':' {
			kind, n = token.KindColonColon, 2
		} else {
			kind = token.KindColon
		}
	case '~':
		kind = token.KindTilde
	case ',':
		kind = token.KindComma
	case ';':
		kind = token.KindSemicolon
	case '?':
		kind = token.KindQuestion
	case '@':
		kind = token.KindAt
	case '#':
		kind = token.KindHash
	case '(':
		kind = token.KindLParen
	case ')':
		kind = token.KindRParen
	case '{':
		kind = token.KindLBrace
	case '}':
		kind = token.KindRBrace
	case '[':
		kind = token.KindLBracket
	case ']':
		kind = token.KindRBracket
	}
	if kind != token.KindInvalid {
		for range n {
			l.advance()
		}
		// Every operator kind's String() is its source spelling, so reuse it
		// instead of allocating a fresh string per punctuation token.
		return l.tok(kind, kind.String(), startPos)
	}

	bad := l.advance()
	l.errs = append(l.errs, diag.New("E0002", "unexpected character %q", string(bad)).
		WithSpan(token.Span{Start: token.Pos(startOff + l.base), End: token.Pos(l.off + l.base)}))
	return l.tok(token.KindInvalid, string(bad), startPos)
}

// --- helpers --------------------------------------------------------------

func (l *Lexer) atEnd() bool { return l.off >= len(l.src) }

func (l *Lexer) peek() byte {
	if l.atEnd() {
		return 0
	}
	return l.src[l.off]
}

func (l *Lexer) peekAt(n int) byte {
	if l.off+n >= len(l.src) {
		return 0
	}
	return l.src[l.off+n]
}

// advance consumes and returns one byte, maintaining line/column. Newlines
// reset the column.
func (l *Lexer) advance() byte {
	if l.atEnd() {
		return 0
	}
	c := l.src[l.off]
	l.off++
	if c == '\n' {
		l.line++
		l.col = 1
	} else {
		l.col++
	}
	return c
}

func (l *Lexer) pos() token.Position {
	return token.Position{FileID: l.fileID, Line: l.line, Col: l.col, Offset: token.Pos(l.off + l.base)}
}

func (l *Lexer) tok(k token.Kind, lit string, start token.Position) token.Token {
	return token.Token{Kind: k, Lit: lit, Pos: start, End: token.Pos(l.off + l.base)}
}

func (l *Lexer) lit(startOff int) string { return string(l.src[startOff:l.off]) }

// innerLit returns the text between the first and last byte of the token,
// used for quoted literals.
func (l *Lexer) innerLit(startOff int) string {
	return l.safeSlice(startOff+1, l.off-1)
}

// safeSlice returns src[lo:hi] as a string, clamping to the buffer and
// returning "" for an inverted or out-of-range range. Unterminated literals
// make lo > hi, so callers must never index raw here.
func (l *Lexer) safeSlice(lo, hi int) string {
	if lo < 0 {
		lo = 0
	}
	if hi > len(l.src) {
		hi = len(l.src)
	}
	if lo >= hi {
		return ""
	}
	return string(l.src[lo:hi])
}

func (l *Lexer) errorf(code string, pos token.Position, msg string) {
	span := token.Span{Start: pos.Offset, End: token.Pos(l.off + l.base)}
	l.errs = append(l.errs, diag.New(code, "%s", msg).WithSpan(span))
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentContinue(c byte) bool { return isIdentStart(c) || isDigit(c) }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isHexDigit(c byte) bool {
	return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isBinDigit(c byte) bool { return c == '0' || c == '1' }
func isOctDigit(c byte) bool { return c >= '0' && c <= '7' }
