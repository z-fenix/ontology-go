package engine

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// deleteWhenGrammar tells in an error message what a deleteWhen predicate may consist of.
const deleteWhenGrammar = "use comparisons such as _op = 'DELETE', status IN ('A', 'B') or closed_at IS NOT NULL, combined with AND, OR and parentheses"

var reDeleteWhenColumn = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)

func deleteWhenError(format string, args ...any) error {
	return NewAPIError(http.StatusBadRequest, "INVALID_DELETE_WHEN", format, args...)
}

// ValidateSafeDeleteWhen validates a declarative row-deletion predicate for Iceberg MERGE mode.
// Supports column comparisons combined with AND, OR and parentheses, rejecting subqueries, semicolons, and SQL mutation keywords.
func ValidateSafeDeleteWhen(raw string) error {
	_, err := parseDeleteWhen(raw)
	return err
}

// EvalDeleteWhen evaluates a deleteWhen predicate against one row. An empty predicate matches no row.
func EvalDeleteWhen(expr string, row map[string]any) (bool, error) {
	pred, err := parseDeleteWhen(expr)
	if err != nil {
		return false, err
	}
	return pred.matches(row), nil
}

// CompileDeleteWhenDuckDBSQL parses raw via the strict recursive-descent AST and compiles it into an
// injection-proof DuckDB boolean SQL expression with quoted identifiers and escaped literals.
// An empty predicate compiles to "FALSE".
func CompileDeleteWhenDuckDBSQL(raw, tableAlias string) (string, error) {
	return CompileDeleteWhenDuckDBSQLForColumns(raw, tableAlias, nil)
}

// CompileDeleteWhenDuckDBSQLForColumns compiles raw like CompileDeleteWhenDuckDBSQL, folding clauses on
// columns absent from availableCols (when non-nil) to TRUE for IS NULL and FALSE otherwise.
func CompileDeleteWhenDuckDBSQLForColumns(raw, tableAlias string, availableCols map[string]bool) (string, error) {
	pred, err := parseDeleteWhen(raw)
	if err != nil {
		return "", err
	}
	if len(pred.alternatives) == 0 {
		return "FALSE", nil
	}
	return compileDeleteWhenPredSQL(pred, tableAlias, availableCols), nil
}

func compileDeleteWhenPredSQL(pred deleteWhenPredicate, tableAlias string, availableCols map[string]bool) string {
	altSQL := make([]string, 0, len(pred.alternatives))
	for _, terms := range pred.alternatives {
		termSQL := make([]string, 0, len(terms))
		for _, t := range terms {
			if t.group != nil {
				termSQL = append(termSQL, "("+compileDeleteWhenPredSQL(*t.group, tableAlias, availableCols)+")")
			} else {
				termSQL = append(termSQL, compileDeleteWhenClauseSQL(t.clause, tableAlias, availableCols))
			}
		}
		joined := strings.Join(termSQL, " AND ")
		if len(termSQL) > 1 {
			joined = "(" + joined + ")"
		}
		altSQL = append(altSQL, joined)
	}
	out := strings.Join(altSQL, " OR ")
	if len(altSQL) > 1 {
		out = "(" + out + ")"
	}
	return out
}

func compileDeleteWhenClauseSQL(cl deleteWhenClause, tableAlias string, availableCols map[string]bool) string {
	if availableCols != nil && !availableCols[cl.col] {
		if cl.op == "IS NULL" {
			return "TRUE"
		}
		return "FALSE"
	}
	col := qIdent(cl.col)
	if strings.TrimSpace(tableAlias) != "" {
		col = qIdent(strings.TrimSpace(tableAlias)) + "." + col
	}
	switch cl.op {
	case "IS NULL":
		return "(" + col + " IS NULL)"
	case "IS NOT NULL":
		return "(" + col + " IS NOT NULL)"
	case "IS TRUE":
		return "(COALESCE(TRY_CAST(" + col + " AS BOOLEAN), LOWER(TRIM(CAST(" + col + " AS VARCHAR))) IN ('true', '1'), FALSE))"
	case "IS FALSE":
		return "(" + col + " IS NOT NULL AND NOT COALESCE(TRY_CAST(" + col + " AS BOOLEAN), LOWER(TRIM(CAST(" + col + " AS VARCHAR))) IN ('true', '1'), FALSE))"
	case "=":
		return "(" + col + " IS NOT NULL AND CAST(" + col + " AS VARCHAR) = '" + escLit(cl.value) + "')"
	case "!=", "<>":
		return "(" + col + " IS NOT NULL AND CAST(" + col + " AS VARCHAR) <> '" + escLit(cl.value) + "')"
	case "IN":
		if len(cl.inSet) == 0 {
			return "FALSE"
		}
		lits := make([]string, len(cl.inSet))
		for i, v := range cl.inSet {
			lits[i] = "'" + escLit(v) + "'"
		}
		return "(" + col + " IS NOT NULL AND CAST(" + col + " AS VARCHAR) IN (" + strings.Join(lits, ", ") + "))"
	default:
		return "FALSE"
	}
}

// deleteWhenPredicate is the parsed predicate as SQL groups it, AND before OR: a row meets it when it meets all terms
// of at least one alternative. The zero value matches no row.
type deleteWhenPredicate struct {
	alternatives [][]deleteWhenTerm
}

// deleteWhenTerm is a comparison, or a predicate in parentheses.
type deleteWhenTerm struct {
	clause deleteWhenClause
	group  *deleteWhenPredicate
}

type deleteWhenClause struct {
	col   string
	op    string
	value string
	inSet []string
}

func (p deleteWhenPredicate) matches(row map[string]any) bool {
	return slices.ContainsFunc(p.alternatives, func(terms []deleteWhenTerm) bool {
		return !slices.ContainsFunc(terms, func(t deleteWhenTerm) bool { return !t.matches(row) })
	})
}

func (t deleteWhenTerm) matches(row map[string]any) bool {
	if t.group != nil {
		return t.group.matches(row)
	}
	return evalDeleteWhenClause(t.clause, row)
}

func parseDeleteWhen(raw string) (deleteWhenPredicate, error) {
	expr := strings.TrimSpace(raw)
	if expr == "" {
		return deleteWhenPredicate{}, nil
	}
	if len(expr) > 512 {
		return deleteWhenPredicate{}, deleteWhenError("deleteWhen expression exceeds 512 characters")
	}
	if strings.ContainsAny(expr, ";`$") || strings.Contains(expr, "--") || strings.Contains(expr, "/*") {
		return deleteWhenPredicate{}, deleteWhenError("deleteWhen contains forbidden SQL tokens")
	}
	if reSQLMutate.MatchString(reSQLStr.ReplaceAllString(expr, "''")) {
		return deleteWhenPredicate{}, deleteWhenError("deleteWhen must be a pure row predicate without SQL statements")
	}
	tokens, err := deleteWhenTokens(expr)
	if err != nil {
		return deleteWhenPredicate{}, err
	}
	p := &deleteWhenParser{tokens: tokens}
	pred, err := p.predicate()
	if err != nil {
		return deleteWhenPredicate{}, err
	}
	if p.pos < len(p.tokens) {
		return deleteWhenPredicate{}, p.unexpected("AND, OR or the end")
	}
	return pred, nil
}

type deleteWhenTokenKind int

const (
	deleteWhenWord   deleteWhenTokenKind = iota // a column, a keyword or an unquoted value
	deleteWhenText                              // a quoted value, without its quotes
	deleteWhenSymbol                            // a parenthesis, a comma or a comparison operator
)

type deleteWhenToken struct {
	kind deleteWhenTokenKind
	text string
}

func (t deleteWhenToken) isKeyword(word string) bool {
	return t.kind == deleteWhenWord && strings.EqualFold(t.text, word)
}

func (t deleteWhenToken) isSymbol(symbol string) bool {
	return t.kind == deleteWhenSymbol && t.text == symbol
}

func deleteWhenTokens(expr string) ([]deleteWhenToken, error) {
	const symbols = "(),=!<>"
	var out []deleteWhenToken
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
				case i+1 < len(expr) && expr[i+1] == c: // a doubled quote stands for one
					text.WriteByte(c)
					i++
				default:
					closed = true
				}
			}
			if !closed {
				return nil, deleteWhenError("deleteWhen has a quoted value without its closing quote")
			}
			out = append(out, deleteWhenToken{kind: deleteWhenText, text: text.String()})
		case strings.IndexByte(symbols, c) >= 0:
			n := 1
			if i+1 < len(expr) && slices.Contains([]string{"!=", "<>", "<=", ">="}, expr[i:i+2]) {
				n = 2
			}
			out = append(out, deleteWhenToken{kind: deleteWhenSymbol, text: expr[i : i+n]})
			i += n
		default:
			start := i
			for i < len(expr) && strings.IndexByte(symbols+" \t\r\n'\"", expr[i]) < 0 {
				i++
			}
			out = append(out, deleteWhenToken{kind: deleteWhenWord, text: expr[start:i]})
		}
	}
	return out, nil
}

type deleteWhenParser struct {
	tokens []deleteWhenToken
	pos    int
}

func (p *deleteWhenParser) peek() (deleteWhenToken, bool) {
	if p.pos < len(p.tokens) {
		return p.tokens[p.pos], true
	}
	return deleteWhenToken{}, false
}

func (p *deleteWhenParser) keyword(word string) bool {
	if t, ok := p.peek(); ok && t.isKeyword(word) {
		p.pos++
		return true
	}
	return false
}

func (p *deleteWhenParser) symbol(symbol string) bool {
	if t, ok := p.peek(); ok && t.isSymbol(symbol) {
		p.pos++
		return true
	}
	return false
}

func (p *deleteWhenParser) unexpected(want string) error {
	got := "the end"
	if t, ok := p.peek(); ok {
		got = "\"" + t.text + "\""
	}
	return deleteWhenError("deleteWhen has %s where %s is expected; %s", got, want, deleteWhenGrammar)
}

func (p *deleteWhenParser) predicate() (deleteWhenPredicate, error) {
	var out deleteWhenPredicate
	for {
		var terms []deleteWhenTerm
		for {
			t, err := p.term()
			if err != nil {
				return out, err
			}
			terms = append(terms, t)
			if !p.keyword("AND") {
				break
			}
		}
		out.alternatives = append(out.alternatives, terms)
		if !p.keyword("OR") {
			return out, nil
		}
	}
}

func (p *deleteWhenParser) term() (deleteWhenTerm, error) {
	if !p.symbol("(") {
		cl, err := p.clause()
		return deleteWhenTerm{clause: cl}, err
	}
	group, err := p.predicate()
	if err != nil {
		return deleteWhenTerm{}, err
	}
	if !p.symbol(")") {
		return deleteWhenTerm{}, p.unexpected("AND, OR or a closing parenthesis")
	}
	return deleteWhenTerm{group: &group}, nil
}

func (p *deleteWhenParser) clause() (deleteWhenClause, error) {
	t, ok := p.peek()
	if !ok || t.kind != deleteWhenWord || !reDeleteWhenColumn.MatchString(t.text) ||
		slices.ContainsFunc([]string{"NOT", "AND", "OR"}, t.isKeyword) {
		return deleteWhenClause{}, p.unexpected("a column")
	}
	p.pos++
	cl := deleteWhenClause{col: t.text}
	switch {
	case p.keyword("IS"):
		cl.op = "IS"
		if p.keyword("NOT") {
			cl.op = "IS NOT"
		}
		switch {
		case p.keyword("NULL"):
			cl.op += " NULL"
		case cl.op == "IS" && p.keyword("TRUE"):
			cl.op += " TRUE"
		case cl.op == "IS" && p.keyword("FALSE"):
			cl.op += " FALSE"
		case cl.op == "IS":
			return cl, p.unexpected("NULL, NOT NULL, TRUE or FALSE")
		default:
			return cl, p.unexpected("NULL")
		}
		return cl, nil
	case p.keyword("IN"):
		cl.op = "IN"
		if !p.symbol("(") {
			return cl, p.unexpected("a list of values in parentheses")
		}
		for {
			v, err := p.value()
			if err != nil {
				return cl, err
			}
			cl.inSet = append(cl.inSet, v)
			if p.symbol(")") {
				return cl, nil
			}
			if !p.symbol(",") {
				return cl, p.unexpected("a comma or a closing parenthesis")
			}
		}
	}
	for _, op := range []string{"=", "!=", "<>"} {
		if p.symbol(op) {
			cl.op = op
			var err error
			cl.value, err = p.value()
			return cl, err
		}
	}
	return cl, p.unexpected("=, !=, <>, IN or IS")
}

func (p *deleteWhenParser) value() (string, error) {
	t, ok := p.peek()
	if !ok || t.kind == deleteWhenSymbol {
		return "", p.unexpected("a value")
	}
	if t.isKeyword("NULL") {
		return "", deleteWhenError("deleteWhen compares with NULL, which no row meets; use IS NULL or IS NOT NULL")
	}
	p.pos++
	return t.text, nil
}

func evalDeleteWhenClause(cl deleteWhenClause, row map[string]any) bool {
	val, exists := row[cl.col]
	switch cl.op {
	case "IS NULL":
		return !exists || val == nil
	case "IS NOT NULL":
		return exists && val != nil
	case "IS TRUE":
		return isTruthyBool(val)
	case "IS FALSE":
		return exists && val != nil && !isTruthyBool(val)
	}
	if !exists || val == nil {
		return false
	}
	switch got := canonicalScalarString(val); cl.op {
	case "=":
		return got == cl.value
	case "!=", "<>":
		return got != cl.value
	case "IN":
		return slices.Contains(cl.inSet, got)
	default:
		return false
	}
}
