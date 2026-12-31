package media

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/acme/ontology/internal/platform/apperr"
)

// Built-in deterministic PII detectors supported by MediaRedactionPolicy.
const (
	DetectorCNIDCard = "CN_ID_CARD"
	DetectorPhone    = "PHONE"
	DetectorEmail    = "EMAIL"
	DetectorBankCard = "BANK_CARD"
)

// MediaCustomRedactor configures one user-defined regular expression PII scrubber.
type MediaCustomRedactor struct {
	Name        string `json:"name"`
	Pattern     string `json:"pattern"`
	Replacement string `json:"replacement,omitempty"`
}

// MediaRedactionPolicy governs deterministic PII redaction applied before chunking,
// vector/full-text indexing, and RAG snippet retrieval.
type MediaRedactionPolicy struct {
	BuiltInDetectors []string              `json:"builtInDetectors,omitempty"`
	CustomRegexes    []MediaCustomRedactor `json:"customRegexes,omitempty"`
}

var (
	reMediaCNIDCard = regexp.MustCompile(`\b[1-9]\d{5}(?:18|19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[\dXx]\b`)
	reMediaPhone    = regexp.MustCompile(`(?:\+?86[-\s]?)?\b1[3-9]\d{9}\b|\+[1-9]\d{1,2}[-\s]?\d{3,4}[-\s]?\d{3,4}[-\s]?\d{3,4}\b`)
	reMediaEmail    = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	reMediaBankCard = regexp.MustCompile(`\b(?:\d{4}[-\s]?){3}\d{4,7}\b`)
)

var allowedBuiltInDetectors = map[string]*regexp.Regexp{
	DetectorCNIDCard: reMediaCNIDCard,
	DetectorPhone:    reMediaPhone,
	DetectorEmail:    reMediaEmail,
	DetectorBankCard: reMediaBankCard,
}

// ValidateRedactionPolicy normalizes and validates a MediaRedactionPolicy.
func ValidateRedactionPolicy(p *MediaRedactionPolicy) error {
	if p == nil {
		return nil
	}
	seen := map[string]bool{}
	normalized := make([]string, 0, len(p.BuiltInDetectors))
	for _, raw := range p.BuiltInDetectors {
		d := strings.ToUpper(strings.TrimSpace(raw))
		if d == "" {
			continue
		}
		if _, ok := allowedBuiltInDetectors[d]; !ok {
			return apperr.BadRequest("INVALID_REDACTION_DETECTOR", "unsupported builtInDetector %q (allowed: CN_ID_CARD, PHONE, EMAIL, BANK_CARD)", raw)
		}
		if !seen[d] {
			seen[d] = true
			normalized = append(normalized, d)
		}
	}
	p.BuiltInDetectors = normalized

	for i := range p.CustomRegexes {
		c := &p.CustomRegexes[i]
		c.Name = strings.TrimSpace(c.Name)
		c.Pattern = strings.TrimSpace(c.Pattern)
		c.Replacement = strings.TrimSpace(c.Replacement)
		if c.Pattern == "" {
			return apperr.BadRequest("INVALID_REDACTION_REGEX", "customRegexes[%d].pattern must not be empty", i)
		}
		if len(c.Pattern) > 512 {
			return apperr.BadRequest("INVALID_REDACTION_REGEX", "customRegexes[%d].pattern exceeds 512 characters", i)
		}
		if _, err := regexp.Compile(c.Pattern); err != nil {
			return apperr.New(http.StatusBadRequest, "INVALID_REDACTION_REGEX", "customRegexes[%d].pattern is invalid regex: %v", i, err)
		}
		if c.Name == "" {
			c.Name = fmt.Sprintf("CUSTOM_%d", i+1)
		}
		if c.Replacement == "" {
			c.Replacement = fmt.Sprintf("[REDACTED:%s]", strings.ToUpper(c.Name))
		}
	}
	return nil
}

// IsEmpty reports whether p configures any active detector or custom regex.
func (p *MediaRedactionPolicy) IsEmpty() bool {
	return p == nil || (len(p.BuiltInDetectors) == 0 && len(p.CustomRegexes) == 0)
}

// RedactText applies deterministic PII replacement according to p and returns
// the scrubbed string along with the total number of matched spans replaced.
func RedactText(input string, p *MediaRedactionPolicy) (string, int) {
	if input == "" || p.IsEmpty() {
		return input, 0
	}
	out := input
	total := 0
	for _, det := range p.BuiltInDetectors {
		name := strings.ToUpper(strings.TrimSpace(det))
		re, ok := allowedBuiltInDetectors[name]
		if !ok {
			continue
		}
		replacement := fmt.Sprintf("[REDACTED:%s]", name)
		matches := re.FindAllStringIndex(out, -1)
		if len(matches) > 0 {
			total += len(matches)
			out = re.ReplaceAllString(out, replacement)
		}
	}
	for i, custom := range p.CustomRegexes {
		pat := strings.TrimSpace(custom.Pattern)
		if pat == "" {
			continue
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			continue
		}
		repl := strings.TrimSpace(custom.Replacement)
		if repl == "" {
			label := strings.ToUpper(strings.TrimSpace(custom.Name))
			if label == "" {
				label = fmt.Sprintf("CUSTOM_%d", i+1)
			}
			repl = fmt.Sprintf("[REDACTED:%s]", label)
		}
		matches := re.FindAllStringIndex(out, -1)
		if len(matches) > 0 {
			total += len(matches)
			out = re.ReplaceAllString(out, repl)
		}
	}
	return out, total
}

// RedactChunks scrubs chunk text deterministically in place before embedding and indexing.
func RedactChunks(chunks []ExtractedChunk, p *MediaRedactionPolicy) ([]ExtractedChunk, int) {
	if p.IsEmpty() || len(chunks) == 0 {
		return chunks, 0
	}
	out := make([]ExtractedChunk, len(chunks))
	total := 0
	for i, ch := range chunks {
		scrubbed, n := RedactText(ch.Content, p)
		ch.Content = scrubbed
		total += n
		out[i] = ch
	}
	return out, total
}
