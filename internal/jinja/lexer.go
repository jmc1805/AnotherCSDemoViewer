package jinja

import (
	"fmt"
	"strings"
	"unicode"
)

// ── Template-level lexing ────────────────────────────────────────────────
//
// A template is split into three kinds of piece: raw text, `{{ expr }}`
// and `{% stmt %}` (comments are dropped here). The tokens INSIDE a tag are
// lexed in the same pass, so a string literal that happens to contain "%}"
// cannot end its tag early.
//
// Whitespace control follows Jinja with Flask's settings (trim_blocks and
// lstrip_blocks off): a "-" right inside an opener strips all whitespace,
// newlines included, from the end of the preceding text; a "-" right inside
// a closer strips it from the start of the following text. Nothing else is
// ever trimmed except the single newline at the very end of the source
// (keep_trailing_newline=False).

type pieceKind int

const (
	pieceText pieceKind = iota
	pieceOutput
	pieceStmt
)

type piece struct {
	kind   pieceKind
	text   string
	tokens []token
	line   int
}

type tokKind int

const (
	tokName tokKind = iota
	tokString
	tokInt
	tokFloat
	tokOp
	tokEOF
)

type token struct {
	kind tokKind
	val  string
	line int
}

func (t token) String() string {
	if t.kind == tokEOF {
		return "end of tag"
	}
	return fmt.Sprintf("%q", t.val)
}

func lexTemplate(name, src string) ([]piece, error) {
	src = strings.ReplaceAll(src, "\r\n", "\n")
	if strings.HasSuffix(src, "\n") {
		src = src[:len(src)-1]
	}
	var pieces []piece
	line := 1
	pos := 0
	lstripNext := false
	emitText := func(s string) {
		if lstripNext {
			s = strings.TrimLeftFunc(s, unicode.IsSpace)
			lstripNext = false
		}
		if s != "" {
			pieces = append(pieces, piece{kind: pieceText, text: s, line: line})
		}
		line += strings.Count(s, "\n")
	}
	for pos < len(src) {
		idx := indexOpener(src, pos)
		if idx < 0 {
			emitText(src[pos:])
			break
		}
		text := src[pos:idx]
		opener := src[idx : idx+2]
		p := idx + 2
		if p < len(src) && src[p] == '-' {
			text = strings.TrimRightFunc(text, unicode.IsSpace)
			p++
		} else if p < len(src) && src[p] == '+' {
			p++
		}
		tagLine := line + strings.Count(src[pos:idx], "\n")
		emitText(text)
		line = tagLine

		switch opener {
		case "{#":
			end := strings.Index(src[p:], "#}")
			if end < 0 {
				return nil, fmt.Errorf("%s:%d: unclosed comment", name, line)
			}
			body := src[p : p+end]
			line += strings.Count(src[idx:p+end+2], "\n")
			if strings.HasSuffix(body, "-") {
				lstripNext = true
			}
			pos = p + end + 2
		default:
			closer := "}}"
			kind := pieceOutput
			if opener == "{%" {
				closer = "%}"
				kind = pieceStmt
			}
			toks, next, strip, err := lexTag(name, src, p, closer, line)
			if err != nil {
				return nil, err
			}
			pieces = append(pieces, piece{kind: kind, tokens: toks, line: line})
			line += strings.Count(src[idx:next], "\n")
			lstripNext = strip
			pos = next
		}
	}
	return pieces, nil
}

func indexOpener(src string, from int) int {
	for i := from; i+1 < len(src); i++ {
		if src[i] == '{' {
			switch src[i+1] {
			case '{', '%', '#':
				return i
			}
		}
	}
	return -1
}

var ops2 = []string{"==", "!=", "<=", ">=", "//", "**"}

// lexTag lexes the tokens of one tag starting at pos until its closer.
// Returns the tokens, the position after the closer, and whether the closer
// carried a "-".
func lexTag(name, src string, pos int, closer string, line int) ([]token, int, bool, error) {
	var toks []token
	for {
		for pos < len(src) && isSpace(src[pos]) {
			if src[pos] == '\n' {
				line++
			}
			pos++
		}
		if pos >= len(src) {
			return nil, 0, false, fmt.Errorf("%s:%d: unclosed tag", name, line)
		}
		if strings.HasPrefix(src[pos:], "-"+closer) {
			return append(toks, token{kind: tokEOF, line: line}), pos + 3, true, nil
		}
		if strings.HasPrefix(src[pos:], closer) {
			return append(toks, token{kind: tokEOF, line: line}), pos + 2, false, nil
		}
		c := src[pos]
		switch {
		case c == '\'' || c == '"':
			s, next, err := lexString(src, pos)
			if err != nil {
				return nil, 0, false, fmt.Errorf("%s:%d: %v", name, line, err)
			}
			toks = append(toks, token{kind: tokString, val: s, line: line})
			pos = next
		case isDigit(c):
			start := pos
			for pos < len(src) && (isDigit(src[pos]) || src[pos] == '_') {
				pos++
			}
			kind := tokInt
			if pos+1 < len(src) && src[pos] == '.' && isDigit(src[pos+1]) {
				kind = tokFloat
				pos++
				for pos < len(src) && (isDigit(src[pos]) || src[pos] == '_') {
					pos++
				}
			}
			if pos < len(src) && (src[pos] == 'e' || src[pos] == 'E') {
				p := pos + 1
				if p < len(src) && (src[p] == '+' || src[p] == '-') {
					p++
				}
				if p < len(src) && isDigit(src[p]) {
					kind = tokFloat
					pos = p
					for pos < len(src) && isDigit(src[pos]) {
						pos++
					}
				}
			}
			toks = append(toks, token{kind: kind, val: strings.ReplaceAll(src[start:pos], "_", ""), line: line})
		case isNameStart(c):
			start := pos
			for pos < len(src) && isNameChar(src[pos]) {
				pos++
			}
			toks = append(toks, token{kind: tokName, val: src[start:pos], line: line})
		default:
			op := ""
			for _, cand := range ops2 {
				if strings.HasPrefix(src[pos:], cand) {
					op = cand
					break
				}
			}
			if op == "" {
				if !strings.ContainsRune("+-*/%~()[]{}.,:|=<>;", rune(c)) {
					return nil, 0, false, fmt.Errorf("%s:%d: unexpected character %q", name, line, c)
				}
				op = string(c)
			}
			toks = append(toks, token{kind: tokOp, val: op, line: line})
			pos += len(op)
		}
	}
}

func lexString(src string, pos int) (string, int, error) {
	quote := src[pos]
	var b strings.Builder
	i := pos + 1
	for i < len(src) {
		c := src[i]
		if c == quote {
			return b.String(), i + 1, nil
		}
		if c == '\\' && i+1 < len(src) {
			i++
			switch src[i] {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case '\\', '\'', '"':
				b.WriteByte(src[i])
			default:
				b.WriteByte('\\')
				b.WriteByte(src[i])
			}
			i++
			continue
		}
		b.WriteByte(c)
		i++
	}
	return "", 0, fmt.Errorf("unterminated string literal")
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isNameStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
func isNameChar(c byte) bool { return isNameStart(c) || isDigit(c) }
