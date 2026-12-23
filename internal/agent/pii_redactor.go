package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/acme/ontology/internal/spec"
)

// PIIRedactionSummary captures non-sensitive audit metrics of one outbound PII tokenization pass.
// Plaintext values are NEVER stored in this summary or persisted to the database.
type PIIRedactionSummary struct {
	TotalReplaced int            `json:"totalReplaced"`
	ByCategory    map[string]int `json:"byCategory"`
	Mode          string         `json:"mode"` // cloud_egress | always
}

// PIIRedactor maintains a strictly in-memory, session-scoped reversible mapping between
// detected sensitive / PII strings and deterministic placeholders (e.g. <PII_PHONE_01>).
// Mapping tables are NEVER persisted to PostgreSQL or logs.
type PIIRedactor struct {
	mu           sync.Mutex
	valToToken   map[string]string
	tokenToVal   map[string]string
	categorySeq  map[string]int
	sensitiveVal map[string]string // plaintext sensitive property value -> field hint
}

// NewPIIRedactor creates a fresh in-memory reversible PII tokenizer for one session/turn.
func NewPIIRedactor() *PIIRedactor {
	return &PIIRedactor{
		valToToken:   map[string]string{},
		tokenToVal:   map[string]string{},
		categorySeq:  map[string]int{},
		sensitiveVal: map[string]string{},
	}
}

// ShouldRedactExternalLLM reports whether outbound prompts and tool outputs must pass through
// the reversible PII tokenizer before reaching prov.
func ShouldRedactExternalLLM(prov Provider) (bool, string) {
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("ONTO_LLM_PII_REDACTION")))
	switch mode {
	case "off", "false", "disabled":
		return false, "off"
	case "always":
		return true, "always"
	default:
		if prov != nil && prov.IsCloud() {
			return true, "cloud_egress"
		}
		return false, "local_only"
	}
}

var (
	reCNIDCard  = regexp.MustCompile(`\b[1-9]\d{5}(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[\dXx]\b`)
	reCNPhone   = regexp.MustCompile(`(?:^|[^0-9A-Za-z])(1[3-9]\d{9})(?:[^0-9A-Za-z]|$)`)
	reBankCard  = regexp.MustCompile(`\b(?:[4-6]\d{15,18})\b`)
	reEmailAddr = regexp.MustCompile(`\b[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}\b`)
	rePIIToken  = regexp.MustCompile(`<PII_[A-Z_]+_\d{2,}>`)
)

// validCNIDCard verifies the GB 11643-1999 modulo-11 check digit to prevent false positives.
func validCNIDCard(id string) bool {
	if len(id) != 18 {
		return false
	}
	weights := [17]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2}
	checkChars := "10X98765432"
	sum := 0
	for i := 0; i < 17; i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
		sum += int(id[i]-'0') * weights[i]
	}
	want := checkChars[sum%11]
	got := id[17]
	if got == 'x' {
		got = 'X'
	}
	return got == want
}

// validLuhn verifies bank card numbers via the Luhn checksum to avoid redacting random serials.
func validLuhn(digits string) bool {
	if len(digits) < 16 || len(digits) > 19 {
		return false
	}
	sum := 0
	alt := false
	for i := len(digits) - 1; i >= 0; i-- {
		c := digits[i]
		if c < '0' || c > '9' {
			return false
		}
		n := int(c - '0')
		if alt {
			n *= 2
			if n > 9 {
				n -= 9
			}
		}
		sum += n
		alt = !alt
	}
	return sum%10 == 0
}

func (r *PIIRedactor) tokenizeLocked(category, raw string) string {
	if tok, ok := r.valToToken[raw]; ok {
		return tok
	}
	r.categorySeq[category]++
	tok := fmt.Sprintf("<PII_%s_%02d>", category, r.categorySeq[category])
	r.valToToken[raw] = tok
	r.tokenToVal[tok] = raw
	return tok
}

// RegisterSensitivePropertyValues extracts string values belonging to CONFIDENTIAL or RESTRICTED
// properties from JSON tool outputs using the compiled ontology metadata.
func (r *PIIRedactor) RegisterSensitivePropertyValues(ont *spec.CompiledOntology, rawJSON string) {
	if ont == nil {
		return
	}
	sensitiveProps := map[string]bool{}
	for _, ot := range ont.ObjectTypes {
		if ot == nil {
			continue
		}
		for propName, prop := range ot.Properties {
			if prop != nil && (prop.Sensitivity == spec.SensConfidential || prop.Sensitivity == spec.SensRestricted) {
				sensitiveProps[propName] = true
			}
		}
	}
	if len(sensitiveProps) == 0 {
		return
	}
	unwrapped := UnwrapUntrustedToolOutput(rawJSON)
	if unwrapped == "" || (unwrapped[0] != '{' && unwrapped[0] != '[') {
		return
	}
	var parsed any
	if err := json.Unmarshal([]byte(unwrapped), &parsed); err != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if depth > 8 {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				if sensitiveProps[k] {
					if s, ok := val.(string); ok {
						s = strings.TrimSpace(s)
						if len(s) >= 3 && !strings.HasPrefix(s, "<PII_") {
							r.sensitiveVal[s] = k
						}
					}
				}
				walk(val, depth+1)
			}
		case []any:
			for _, item := range x {
				walk(item, depth+1)
			}
		}
	}
	walk(parsed, 0)
}

// RedactText replaces registered CONFIDENTIAL/RESTRICTED property values and structured PII
// patterns with deterministic placeholders, returning the sanitized text and counts by category.
func (r *PIIRedactor) RedactText(text string) (string, map[string]int) {
	if text == "" {
		return text, nil
	}
	counts := map[string]int{}
	r.mu.Lock()
	defer r.mu.Unlock()

	out := text

	// 1. Replace ontology-declared CONFIDENTIAL/RESTRICTED property values first (longest first).
	if len(r.sensitiveVal) > 0 {
		vals := make([]string, 0, len(r.sensitiveVal))
		for v := range r.sensitiveVal {
			vals = append(vals, v)
		}
		sort.Slice(vals, func(i, j int) bool { return len(vals[i]) > len(vals[j]) })
		for _, v := range vals {
			if strings.Contains(out, v) {
				tok := r.tokenizeLocked("SENSITIVE", v)
				n := strings.Count(out, v)
				out = strings.ReplaceAll(out, v, tok)
				counts["SENSITIVE_PROP"] += n
			}
		}
	}

	// 2. Chinese Resident ID Card (18-digit GB 11643-1999 checksum validated).
	out = reCNIDCard.ReplaceAllStringFunc(out, func(m string) string {
		if !validCNIDCard(m) {
			return m
		}
		counts["IDCARD"]++
		return r.tokenizeLocked("IDCARD", m)
	})

	// 3. Bank card numbers (16-19 digits, Luhn validated).
	out = reBankCard.ReplaceAllStringFunc(out, func(m string) string {
		if !validLuhn(m) {
			return m
		}
		counts["BANKCARD"]++
		return r.tokenizeLocked("BANKCARD", m)
	})

	// 4. Mainland China mobile phone numbers (1[3-9]xxxxxxxxx).
	out = reCNPhone.ReplaceAllStringFunc(out, func(m string) string {
		sub := reCNPhone.FindStringSubmatch(m)
		if len(sub) < 2 {
			return m
		}
		phone := sub[1]
		tok := r.tokenizeLocked("PHONE", phone)
		counts["PHONE"]++
		return strings.Replace(m, phone, tok, 1)
	})

	// 5. Email addresses.
	out = reEmailAddr.ReplaceAllStringFunc(out, func(m string) string {
		counts["EMAIL"]++
		return r.tokenizeLocked("EMAIL", m)
	})

	if len(counts) == 0 {
		return out, nil
	}
	return out, counts
}

// RedactProviderRequest clones req and tokenizes all outbound user messages, tool outputs,
// and uncached dynamic system blocks before sending to an external LLM.
func (r *PIIRedactor) RedactProviderRequest(req ProviderRequest, ont *spec.CompiledOntology, mode string) (ProviderRequest, PIIRedactionSummary) {
	summary := PIIRedactionSummary{
		ByCategory: map[string]int{},
		Mode:       mode,
	}
	mergeCounts := func(c map[string]int) {
		for k, v := range c {
			summary.ByCategory[k] += v
			summary.TotalReplaced += v
		}
	}

	// Pass 1: harvest ontology CONFIDENTIAL/RESTRICTED property values from tool outputs.
	for _, m := range req.Messages {
		for _, blk := range m.Content {
			if blk.Type == "tool_result" && blk.ToolOutput != "" {
				r.RegisterSensitivePropertyValues(ont, blk.ToolOutput)
			}
		}
	}

	// Pass 2: redact cloned messages.
	cloned := req
	cloned.Messages = make([]Message, len(req.Messages))
	for i, m := range req.Messages {
		cm := m
		cm.Content = make([]ContentBlock, len(m.Content))
		for j, blk := range m.Content {
			cb := blk
			if cb.Text != "" {
				red, c := r.RedactText(cb.Text)
				cb.Text = red
				mergeCounts(c)
			}
			if cb.ToolOutput != "" {
				red, c := r.RedactText(cb.ToolOutput)
				cb.ToolOutput = red
				mergeCounts(c)
			}
			if len(cb.ToolInput) > 0 {
				raw, err := json.Marshal(cb.ToolInput)
				if err == nil {
					red, c := r.RedactText(string(raw))
					if len(c) > 0 {
						var updated map[string]any
						if json.Unmarshal([]byte(red), &updated) == nil {
							cb.ToolInput = updated
						}
						mergeCounts(c)
					}
				}
			}
			cm.Content[j] = cb
		}
		cloned.Messages[i] = cm
	}

	// Pass 3: redact uncached dynamic system blocks (e.g., user memory notes).
	cloned.SystemBlocks = make([]SystemBlock, len(req.SystemBlocks))
	for i, sb := range req.SystemBlocks {
		csb := sb
		if !sb.CacheControl && sb.Text != "" {
			red, c := r.RedactText(sb.Text)
			csb.Text = red
			mergeCounts(c)
		}
		cloned.SystemBlocks[i] = csb
	}

	return cloned, summary
}

// RestoreText substitutes placeholders back to original plaintext values.
// Call ONLY when delivering responses to an authorized caller who originally had clearance to see the data.
func (r *PIIRedactor) RestoreText(text string) string {
	if text == "" || !strings.Contains(text, "<PII_") {
		return text
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.tokenToVal) == 0 {
		return text
	}
	return rePIIToken.ReplaceAllStringFunc(text, func(tok string) string {
		if orig, ok := r.tokenToVal[tok]; ok {
			return orig
		}
		return tok
	})
}

// RestoreBlocks restores PII placeholders across assistant text blocks and outgoing tool arguments
// (so internal ontology tool calls receive real lookup keys when authorized).
func (r *PIIRedactor) RestoreBlocks(blocks []ContentBlock) []ContentBlock {
	out := make([]ContentBlock, len(blocks))
	for i, blk := range blocks {
		cp := blk
		if cp.Text != "" {
			cp.Text = r.RestoreText(cp.Text)
		}
		if cp.Thinking != "" {
			cp.Thinking = r.RestoreText(cp.Thinking)
		}
		if len(cp.ToolInput) > 0 {
			raw, err := json.Marshal(cp.ToolInput)
			if err == nil && strings.Contains(string(raw), "<PII_") {
				restored := r.RestoreText(string(raw))
				var parsed map[string]any
				if json.Unmarshal([]byte(restored), &parsed) == nil {
					cp.ToolInput = parsed
				}
			}
		}
		out[i] = cp
	}
	return out
}

// StreamingPIIRestorer buffers partial `<PII_...>` placeholder prefixes across SSE text deltas
// so tokens split across chunks are seamlessly restored before reaching authorized callers.
type StreamingPIIRestorer struct {
	redactor *PIIRedactor
	pending  string
}

// NewStreamingPIIRestorer wraps a PIIRedactor for streaming delta restoration.
func NewStreamingPIIRestorer(r *PIIRedactor) *StreamingPIIRestorer {
	return &StreamingPIIRestorer{redactor: r}
}

// Feed ingests one streaming text chunk and returns the safe-to-emit restored prefix.
func (s *StreamingPIIRestorer) Feed(chunk string) string {
	if s == nil || s.redactor == nil {
		return chunk
	}
	buf := s.pending + chunk
	s.pending = ""
	// Hold back any trailing partial `<PII_...` sequence (up to 32 bytes) until `>` arrives.
	if idx := strings.LastIndex(buf, "<"); idx >= 0 {
		tail := buf[idx:]
		if !strings.Contains(tail, ">") && len(tail) < 32 && (strings.HasPrefix("<PII_", tail) || strings.HasPrefix(tail, "<PII_")) {
			s.pending = tail
			buf = buf[:idx]
		}
	}
	return s.redactor.RestoreText(buf)
}

// Flush emits any remaining buffered suffix at end of stream.
func (s *StreamingPIIRestorer) Flush() string {
	if s == nil || s.pending == "" {
		return ""
	}
	rem := s.pending
	s.pending = ""
	if s.redactor == nil {
		return rem
	}
	return s.redactor.RestoreText(rem)
}
