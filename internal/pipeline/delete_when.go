package pipeline

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const deleteWhenGrammar = "use comparisons such as _op = 'DELETE', status IN ('A', 'B') or closed_at IS NOT NULL, combined with AND, OR and parentheses"

var (
	reDeleteWhenColumn = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)
	reDeleteWhenStr    = regexp.MustCompile(`'(?:''|[^'])*'`)
	reDeleteWhenMutate = regexp.MustCompile(`(?i)\b(INSERT|UPDATE|DELETE|DROP|ALTER|TRUNCATE|CREATE|GRANT|REVOKE|COPY|EXECUTE|CALL|DO|SET|VACUUM|LOCK|MERGE|PRAGMA|ATTACH|DETACH|INSTALL|LOAD|EXPORT|IMPORT|CHECKPOINT|SECRET|FORCE|USE|SELECT|UNION)\b`)
)

// InvalidDeleteWhenError reports a static syntax or safety error in an Iceberg MERGE deleteWhen predicate.
type InvalidDeleteWhenError struct {
	Message string
}

func (e *InvalidDeleteWhenError) Error() string { return e.Message }

func deleteWhenError(format string, args ...any) error {
	return &InvalidDeleteWhenError{Message: fmt.Sprintf(format, args...)}
}

// ValidateDeleteWhen performs static recursive-descent AST validation of an Iceberg MERGE deleteWhen predicate.
// It matches pipeline-runner's exact deleteWhen grammar at pipeline save, branch merge, and proposal check time.
func ValidateDeleteWhen(raw string) error {
	expr := strings.TrimSpace(raw)
	if expr == "" {
		return nil
	}
	if len(expr) > 512 {
		return deleteWhenError("deleteWhen expression exceeds 512 characters")
	}
	if strings.ContainsAny(expr, ";`$") || strings.Contains(expr, "--") || strings.Contains(expr, "/*") {
		return deleteWhenError("deleteWhen contains forbidden SQL tokens")
	}
	if reDeleteWhenMutate.MatchString(reDeleteWhenStr.ReplaceAllString(expr, "''")) {
		return deleteWhenError("deleteWhen must be a pure row predicate without SQL statements")
	}
	tokens, err := tokenizeDeleteWhen(expr)
	if err != nil {
		return err
	}
	p := &deleteWhenASTParser{tokens: tokens}
	if err := p.predicate(); err != nil {
		return err
	}
	if p.pos < len(p.tokens) {
		return p.unexpected("AND, OR or the end")
	}
	return nil
}

type dwTokenKind int

const (
	dwWord dwTokenKind = iota
	dwText
	dwSymbol
)

type dwToken struct {
	kind dwTokenKind
	text string
}

func (t dwToken) isKeyword(word string) bool {
	return t.kind == dwWord && strings.EqualFold(t.text, word)
}

func (t dwToken) isSymbol(sym string) bool {
	return t.kind == dwSymbol && t.text == sym
}

func tokenizeDeleteWhen(expr string) ([]dwToken, error) {
	const symbols = "(),=!<>"
	var out []dwToken
	for i := 0; i < len(expr); {
		switch c := expr[i]; {
		case strings.IndexByte(" \t\r\n", c) >= 0:
			i++
		case c == '\'' || c == '"':
			var text strings.Builder
			closed := false
			for i++; i < len(expr) && !closed; i++ {
				switch {
				case expr[i] != c:
					text.WriteByte(expr[i])
				case i+1 < len(expr) && expr[i+1] == c:
					text.WriteByte(c)
					i++
				default:
					closed = true
				}
			}
			if !closed {
				return nil, deleteWhenError("deleteWhen has a quoted value without its closing quote")
			}
			out = append(out, dwToken{kind: dwText, text: text.String()})
		case strings.IndexByte(symbols, c) >= 0:
			n := 1
			if i+1 < len(expr) && slices.Contains([]string{"!=", "<>", "<=", ">="}, expr[i:i+2]) {
				n = 2
			}
			out = append(out, dwToken{kind: dwSymbol, text: expr[i : i+n]})
			i += n
		default:
			start := i
			for i < len(expr) && strings.IndexByte(symbols+" \t\r\n'\"", expr[i]) < 0 {
				i++
			}
			out = append(out, dwToken{kind: dwWord, text: expr[start:i]})
		}
	}
	return out, nil
}

type deleteWhenASTParser struct {
	tokens []dwToken
	pos    int
}

func (p *deleteWhenASTParser) peek() (dwToken, bool) {
	if p.pos < len(p.tokens) {
		return p.tokens[p.pos], true
	}
	return dwToken{}, false
}

func (p *deleteWhenASTParser) keyword(word string) bool {
	if t, ok := p.peek(); ok && t.isKeyword(word) {
		p.pos++
		return true
	}
	return false
}

func (p *deleteWhenASTParser) symbol(sym string) bool {
	if t, ok := p.peek(); ok && t.isSymbol(sym) {
		p.pos++
		return true
	}
	return false
}

func (p *deleteWhenASTParser) unexpected(want string) error {
	got := "the end"
	if t, ok := p.peek(); ok {
		got = `"` + t.text + `"`
	}
	return deleteWhenError("deleteWhen has %s where %s is expected; %s", got, want, deleteWhenGrammar)
}

func (p *deleteWhenASTParser) predicate() error {
	for {
		for {
			if err := p.term(); err != nil {
				return err
			}
			if !p.keyword("AND") {
				break
			}
		}
		if !p.keyword("OR") {
			return nil
		}
	}
}

func (p *deleteWhenASTParser) term() error {
	if !p.symbol("(") {
		return p.clause()
	}
	if err := p.predicate(); err != nil {
		return err
	}
	if !p.symbol(")") {
		return p.unexpected("AND, OR or a closing parenthesis")
	}
	return nil
}

func (p *deleteWhenASTParser) clause() error {
	t, ok := p.peek()
	if !ok || t.kind != dwWord || !reDeleteWhenColumn.MatchString(t.text) ||
		slices.ContainsFunc([]string{"NOT", "AND", "OR"}, t.isKeyword) {
		return p.unexpected("a column")
	}
	p.pos++
	switch {
	case p.keyword("IS"):
		isNot := p.keyword("NOT")
		switch {
		case p.keyword("NULL"):
			return nil
		case !isNot && (p.keyword("TRUE") || p.keyword("FALSE")):
			return nil
		case !isNot:
			return p.unexpected("NULL, NOT NULL, TRUE or FALSE")
		default:
			return p.unexpected("NULL")
		}
	case p.keyword("IN"):
		if !p.symbol("(") {
			return p.unexpected("a list of values in parentheses")
		}
		for {
			if err := p.value(); err != nil {
				return err
			}
			if p.symbol(")") {
				return nil
			}
			if !p.symbol(",") {
				return p.unexpected("a comma or a closing parenthesis")
			}
		}
	}
	for _, op := range []string{"=", "!=", "<>"} {
		if p.symbol(op) {
			return p.value()
		}
	}
	return p.unexpected("=, !=, <>, IN or IS")
}

func (p *deleteWhenASTParser) value() error {
	t, ok := p.peek()
	if !ok || t.kind == dwSymbol {
		return p.unexpected("a value")
	}
	if t.isKeyword("NULL") {
		return deleteWhenError("deleteWhen compares with NULL, which no row meets; use IS NULL or IS NOT NULL")
	}
	p.pos++
	return nil
}
