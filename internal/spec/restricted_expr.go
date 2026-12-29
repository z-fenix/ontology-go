package spec

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// Mask mode constants for Property.MaskingPolicy (OT046).
const (
	MaskModeNull         = "NULL"
	MaskModeLast4        = "LAST4"
	MaskModeEmail        = "EMAIL"
	MaskModeSHA256Prefix = "SHA256_PREFIX"
)

// RestrictedViewRule is one declarative row-level ABAC predicate on an ObjectType or Property maskingPolicy.
// Accepts both `{ expr: "...", description: "..." }` object form and string expression shorthand in YAML/JSON.
type RestrictedViewRule struct {
	Expr        string `yaml:"expr" json:"expr"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// UnmarshalYAML accepts either a scalar expression string or a mapping with expr/description.
func (r *RestrictedViewRule) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		var s string
		if err := value.Decode(&s); err != nil {
			return err
		}
		r.Expr = s
		r.Description = ""
		return nil
	}
	type plain RestrictedViewRule
	var p plain
	if err := value.Decode(&p); err != nil {
		return err
	}
	*r = RestrictedViewRule(p)
	return nil
}

// UnmarshalJSON accepts either a JSON string expression or an object with expr/description.
func (r *RestrictedViewRule) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		r.Expr = s
		r.Description = ""
		return nil
	}
	type plain RestrictedViewRule
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*r = RestrictedViewRule(p)
	return nil
}

// PropertyMaskingPolicy declares cell-level dynamic ABAC masking on a scalar ObjectType property (OT046).
// When rules do not evaluate to true for the caller, the cell is masked according to MaskMode, recorded in
// __redacted, and protected against filter/sort/aggregate side channels in SQL and in-memory evaluation.
type PropertyMaskingPolicy struct {
	Combine     string               `yaml:"combine,omitempty" json:"combine,omitempty"`
	MaskMode    string               `yaml:"maskMode,omitempty" json:"maskMode,omitempty"`
	BypassRoles []string             `yaml:"bypassRoles,omitempty" json:"bypassRoles,omitempty"`
	Rules       []RestrictedViewRule `yaml:"rules" json:"rules"`
}

// EffectiveCombine returns "ANY" or "ALL" (default).
func (p *PropertyMaskingPolicy) EffectiveCombine() string {
	if p != nil && strings.EqualFold(strings.TrimSpace(p.Combine), "ANY") {
		return "ANY"
	}
	return "ALL"
}

// EffectiveMaskMode returns the normalized mask mode, defaulting to "NULL".
func (p *PropertyMaskingPolicy) EffectiveMaskMode() string {
	if p == nil || strings.TrimSpace(p.MaskMode) == "" {
		return MaskModeNull
	}
	return strings.ToUpper(strings.TrimSpace(p.MaskMode))
}

// RestrictedViewPolicy declares ABAC row-level filtering pushed down directly to SQL WHERE
// and strictly intersected (AND) with Tenant RLS, OpenFGA, and CBAC Markings.
type RestrictedViewPolicy struct {
	// Combine controls how multiple rules are joined: "ALL" (default, AND) or "ANY" (OR).
	Combine string `yaml:"combine,omitempty" json:"combine,omitempty"`
	// Rules are declarative ABAC predicates evaluated against each row and the authenticated actor.
	Rules []RestrictedViewRule `yaml:"rules" json:"rules"`
	// BypassRoles lists explicit IAM roles or groups permitted to bypass this Restricted View.
	BypassRoles []string `yaml:"bypassRoles,omitempty" json:"bypassRoles,omitempty"`
}

// EffectiveCombine returns "ANY" or "ALL" (default).
func (p *RestrictedViewPolicy) EffectiveCombine() string {
	if p != nil && strings.EqualFold(strings.TrimSpace(p.Combine), "ANY") {
		return "ANY"
	}
	return "ALL"
}

// RVNodeKind identifies an AST node inside a parsed Restricted View expression.
type RVNodeKind string

const (
	RVNodeAnd     RVNodeKind = "AND"
	RVNodeOr      RVNodeKind = "OR"
	RVNodeNot     RVNodeKind = "NOT"
	RVNodeCompare RVNodeKind = "COMPARE"
)

// RVOperandKind identifies one side of a comparison in a Restricted View expression.
type RVOperandKind string

const (
	RVOperandProp    RVOperandKind = "PROP"
	RVOperandActor   RVOperandKind = "ACTOR"
	RVOperandLiteral RVOperandKind = "LITERAL"
	RVOperandList    RVOperandKind = "LIST"
)

// RVOperand is a property reference, actor attribute reference, scalar literal, or literal list.
type RVOperand struct {
	Kind    RVOperandKind
	Name    string // property apiName or full actor path ("actor.department", "actor.attributes.region")
	Literal any
	List    []any
}

// RVNode is an AST node of a parsed Restricted View predicate.
type RVNode struct {
	Kind  RVNodeKind
	Left  *RVNode
	Right *RVNode
	Op    string // ==, !=, >, >=, <, <=, IN, CONTAINS, STARTS_WITH
	LHS   RVOperand
	RHS   RVOperand
}

type rvTokKind int

const (
	rvTokEOF rvTokKind = iota
	rvTokIdent
	rvTokString
	rvTokNumber
	rvTokLParen
	rvTokRParen
	rvTokComma
	rvTokOp
)

type rvTok struct {
	kind rvTokKind
	text string
	pos  int
}

func tokenizeRestrictedExpr(src string) ([]rvTok, error) {
	var out []rvTok
	i := 0
	n := len(src)
	for i < n {
		ch := rune(src[i])
		if unicode.IsSpace(ch) {
			i++
			continue
		}
		start := i
		switch src[i] {
		case '(':
			out = append(out, rvTok{kind: rvTokLParen, text: "(", pos: start})
			i++
		case ')':
			out = append(out, rvTok{kind: rvTokRParen, text: ")", pos: start})
			i++
		case ',':
			out = append(out, rvTok{kind: rvTokComma, text: ",", pos: start})
			i++
		case '=', '!', '>', '<':
			if i+1 < n && src[i+1] == '=' {
				out = append(out, rvTok{kind: rvTokOp, text: src[i : i+2], pos: start})
				i += 2
			} else if src[i] == '>' || src[i] == '<' {
				out = append(out, rvTok{kind: rvTokOp, text: src[i : i+1], pos: start})
				i++
			} else {
				return nil, fmt.Errorf("unexpected operator %q at offset %d (use '==' or '!=')", src[i:i+1], start)
			}
		case '\'', '"':
			quote := src[i]
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				if src[i] == '\\' && i+1 < n {
					i++
					sb.WriteByte(src[i])
					i++
					continue
				}
				if src[i] == quote {
					i++
					closed = true
					break
				}
				sb.WriteByte(src[i])
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated string literal at offset %d", start)
			}
			out = append(out, rvTok{kind: rvTokString, text: sb.String(), pos: start})
		default:
			if src[i] == '-' || (src[i] >= '0' && src[i] <= '9') {
				i++
				for i < n && ((src[i] >= '0' && src[i] <= '9') || src[i] == '.') {
					i++
				}
				out = append(out, rvTok{kind: rvTokNumber, text: src[start:i], pos: start})
			} else if isIdentStart(src[i]) {
				i++
				for i < n && isIdentPart(src[i]) {
					i++
				}
				out = append(out, rvTok{kind: rvTokIdent, text: src[start:i], pos: start})
			} else {
				return nil, fmt.Errorf("unexpected character %q at offset %d", src[i], start)
			}
		}
	}
	out = append(out, rvTok{kind: rvTokEOF, pos: n})
	return out, nil
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentPart(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9') || b == '.' || b == '-'
}

type rvParser struct {
	toks []rvTok
	pos  int
}

func (p *rvParser) peek() rvTok {
	if p.pos >= len(p.toks) {
		return rvTok{kind: rvTokEOF}
	}
	return p.toks[p.pos]
}

func (p *rvParser) next() rvTok {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *rvParser) matchKeyword(kw string) bool {
	t := p.peek()
	if t.kind == rvTokIdent && strings.EqualFold(t.text, kw) {
		p.next()
		return true
	}
	return false
}

// ParseRestrictedExpr parses a declarative Restricted View ABAC expression into an AST.
func ParseRestrictedExpr(src string) (*RVNode, error) {
	if strings.TrimSpace(src) == "" {
		return nil, fmt.Errorf("restrictedView rule expression must not be empty")
	}
	toks, err := tokenizeRestrictedExpr(src)
	if err != nil {
		return nil, err
	}
	p := &rvParser{toks: toks}
	node, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if p.peek().kind != rvTokEOF {
		return nil, fmt.Errorf("unexpected token %q at offset %d", p.peek().text, p.peek().pos)
	}
	return node, nil
}

func (p *rvParser) parseOr() (*RVNode, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.matchKeyword("OR") {
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &RVNode{Kind: RVNodeOr, Left: left, Right: right}
	}
	return left, nil
}

func (p *rvParser) parseAnd() (*RVNode, error) {
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.matchKeyword("AND") {
		right, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		left = &RVNode{Kind: RVNodeAnd, Left: left, Right: right}
	}
	return left, nil
}

func (p *rvParser) parseNot() (*RVNode, error) {
	if p.matchKeyword("NOT") {
		inner, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return &RVNode{Kind: RVNodeNot, Left: inner}, nil
	}
	return p.parsePrimary()
}

func (p *rvParser) parsePrimary() (*RVNode, error) {
	if p.peek().kind == rvTokLParen {
		p.next()
		node, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.peek().kind != rvTokRParen {
			return nil, fmt.Errorf("expected ')' at offset %d", p.peek().pos)
		}
		p.next()
		return node, nil
	}
	return p.parseCompare()
}

func (p *rvParser) parseCompare() (*RVNode, error) {
	lhs, err := p.parseOperand()
	if err != nil {
		return nil, err
	}
	op, err := p.parseOperator()
	if err != nil {
		return nil, err
	}
	rhs, err := p.parseOperand()
	if err != nil {
		return nil, err
	}
	return &RVNode{Kind: RVNodeCompare, Op: op, LHS: lhs, RHS: rhs}, nil
}

func (p *rvParser) parseOperator() (string, error) {
	t := p.peek()
	if t.kind == rvTokOp {
		p.next()
		return t.text, nil
	}
	if t.kind == rvTokIdent {
		upper := strings.ToUpper(t.text)
		switch upper {
		case "IN", "CONTAINS", "STARTS_WITH":
			p.next()
			return upper, nil
		}
	}
	return "", fmt.Errorf("expected comparison operator (==, !=, >, >=, <, <=, IN, CONTAINS, STARTS_WITH) at offset %d, got %q", t.pos, t.text)
}

func (p *rvParser) parseOperand() (RVOperand, error) {
	t := p.peek()
	switch t.kind {
	case rvTokString:
		p.next()
		return RVOperand{Kind: RVOperandLiteral, Literal: t.text}, nil
	case rvTokNumber:
		p.next()
		if strings.Contains(t.text, ".") {
			f, err := strconv.ParseFloat(t.text, 64)
			if err != nil {
				return RVOperand{}, fmt.Errorf("invalid number %q: %w", t.text, err)
			}
			return RVOperand{Kind: RVOperandLiteral, Literal: f}, nil
		}
		i, err := strconv.ParseInt(t.text, 10, 64)
		if err != nil {
			return RVOperand{}, fmt.Errorf("invalid integer %q: %w", t.text, err)
		}
		return RVOperand{Kind: RVOperandLiteral, Literal: i}, nil
	case rvTokLParen:
		p.next()
		var list []any
		if p.peek().kind != rvTokRParen {
			for {
				el, err := p.parseOperand()
				if err != nil {
					return RVOperand{}, err
				}
				if el.Kind != RVOperandLiteral {
					return RVOperand{}, fmt.Errorf("list operand may only contain scalar literals")
				}
				list = append(list, el.Literal)
				if p.peek().kind == rvTokComma {
					p.next()
					continue
				}
				break
			}
		}
		if p.peek().kind != rvTokRParen {
			return RVOperand{}, fmt.Errorf("expected ')' to close literal list at offset %d", p.peek().pos)
		}
		p.next()
		return RVOperand{Kind: RVOperandList, List: list}, nil
	case rvTokIdent:
		p.next()
		switch strings.ToLower(t.text) {
		case "true":
			return RVOperand{Kind: RVOperandLiteral, Literal: true}, nil
		case "false":
			return RVOperand{Kind: RVOperandLiteral, Literal: false}, nil
		case "null":
			return RVOperand{Kind: RVOperandLiteral, Literal: nil}, nil
		}
		if strings.HasPrefix(t.text, "actor.") {
			return RVOperand{Kind: RVOperandActor, Name: t.text}, nil
		}
		if strings.Contains(t.text, ".") {
			return RVOperand{}, fmt.Errorf("unsupported dotted identifier %q (only actor.* paths or object properties are allowed)", t.text)
		}
		return RVOperand{Kind: RVOperandProp, Name: t.text}, nil
	default:
		return RVOperand{}, fmt.Errorf("expected operand at offset %d, got %q", t.pos, t.text)
	}
}

// ValidActorPath reports whether path is an allowed Restricted View actor attribute reference.
func ValidActorPath(path string) bool {
	switch path {
	case "actor.id", "actor.orgId", "actor.email", "actor.department", "actor.groups", "actor.roles":
		return true
	}
	if strings.HasPrefix(path, "actor.attributes.") {
		key := strings.TrimPrefix(path, "actor.attributes.")
		return key != "" && !strings.Contains(key, ".")
	}
	return false
}

// restrictedComparisons lists the comparisons in node from left to right.
func restrictedComparisons(node *RVNode) []*RVNode {
	if node == nil {
		return nil
	}
	switch node.Kind {
	case RVNodeAnd, RVNodeOr:
		return append(restrictedComparisons(node.Left), restrictedComparisons(node.Right)...)
	case RVNodeNot:
		return restrictedComparisons(node.Left)
	case RVNodeCompare:
		return []*RVNode{node}
	}
	return nil
}

// WalkRestrictedRefs collects deduplicated sorted property names and actor paths referenced by node.
func WalkRestrictedRefs(node *RVNode) (props []string, actorPaths []string) {
	pSeen := map[string]bool{}
	aSeen := map[string]bool{}
	visitOp := func(op RVOperand) {
		switch op.Kind {
		case RVOperandProp:
			if !pSeen[op.Name] {
				pSeen[op.Name] = true
				props = append(props, op.Name)
			}
		case RVOperandActor:
			if !aSeen[op.Name] {
				aSeen[op.Name] = true
				actorPaths = append(actorPaths, op.Name)
			}
		}
	}
	for _, cmp := range restrictedComparisons(node) {
		visitOp(cmp.LHS)
		visitOp(cmp.RHS)
	}
	sort.Strings(props)
	sort.Strings(actorPaths)
	return props, actorPaths
}
