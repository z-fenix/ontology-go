package query

import (
	"context"
	"html"
	"sort"
	"strings"
	"unicode"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

const (
	maxHighlightsPerField = 3
	highlightWindowRunes  = 120
)

// evalWhereForActor evaluates w against props while enforcing cell-level Property.MaskingPolicy
// for the actor carried on ctx (if any), preventing filter side channels in memory.
func evalWhereForActor(ctx context.Context, ot *spec.ObjectType, props map[string]any, w *objstore.Where) (bool, error) {
	if w == nil {
		return true, nil
	}
	actor := virtualActorFrom(ctx)
	if actor == nil || ot == nil {
		return objstore.EvalWhere(ot, props, w)
	}
	return objstore.EvalWhereWithMask(ot, props, w, func(propName string) (bool, error) {
		p := ot.Properties[propName]
		if p == nil || p.MaskingPolicy == nil || len(p.MaskingPolicy.Rules) == 0 {
			return false, nil
		}
		unmasked, _, _, err := authz.MatchPropertyMasking(ot, p, *actor, props)
		if err != nil {
			return true, err
		}
		return !unmasked, nil
	})
}

// buildSafeSearchHighlights constructs XSS-safe <mark>...</mark> highlighted snippets solely from
// properties that remain visible and unmasked in view. Every redacted, cell-masked, Cipher, or vector
// property is strictly excluded so highlights can never leak protected field contents.
func buildSafeSearchHighlights(ot *spec.ObjectType, view ObjectView, queryText string) map[string][]string {
	if ot == nil || strings.TrimSpace(queryText) == "" || len(view.Properties) == 0 {
		return nil
	}
	terms := extractHighlightTerms(queryText)
	if len(terms) == 0 {
		return nil
	}
	denied := make(map[string]bool, len(view.Redacted)+len(view.CipherFields))
	for _, r := range view.Redacted {
		denied[r] = true
	}
	for k := range view.CipherFields {
		denied[k] = true
	}

	// Deterministic candidate field order: titleProperty, search.textFields, then remaining properties.
	seen := make(map[string]bool, len(ot.PropertyOrder))
	ordered := make([]string, 0, len(ot.PropertyOrder))
	addField := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		ordered = append(ordered, name)
	}
	addField(ot.TitleProperty)
	if ot.Search != nil {
		for _, tf := range ot.Search.TextFields {
			addField(tf)
		}
	}
	for _, pn := range ot.PropertyOrder {
		addField(pn)
	}

	out := map[string][]string{}
	for _, pn := range ordered {
		if denied[pn] {
			continue
		}
		p := ot.Properties[pn]
		if p == nil || p.Cipher != nil || p.Type.Base == spec.TVector {
			continue
		}
		raw, exists := view.Properties[pn]
		if !exists || raw == nil {
			continue
		}
		var snippets []string
		switch p.Type.Base {
		case spec.TString:
			if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
				snippets = highlightStringSnippets(s, terms)
			}
		case spec.TArray:
			if p.Type.Elem != nil && p.Type.Elem.Base == spec.TString {
				switch arr := raw.(type) {
				case []string:
					for _, elem := range arr {
						if len(snippets) >= maxHighlightsPerField {
							break
						}
						for _, sn := range highlightStringSnippets(elem, terms) {
							snippets = append(snippets, sn)
							if len(snippets) >= maxHighlightsPerField {
								break
							}
						}
					}
				case []any:
					for _, item := range arr {
						if len(snippets) >= maxHighlightsPerField {
							break
						}
						if s, ok := item.(string); ok {
							for _, sn := range highlightStringSnippets(s, terms) {
								snippets = append(snippets, sn)
								if len(snippets) >= maxHighlightsPerField {
									break
								}
							}
						}
					}
				}
			}
		}
		if len(snippets) > 0 {
			out[pn] = snippets
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func extractHighlightTerms(queryText string) []string {
	raw := strings.TrimSpace(queryText)
	if raw == "" {
		return nil
	}
	seen := map[string]bool{}
	var terms []string
	add := func(t string) {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" || seen[t] {
			return
		}
		seen[t] = true
		terms = append(terms, t)
	}
	// Full trimmed phrase first if short enough, then split tokens.
	if len([]rune(raw)) <= 64 {
		add(raw)
	}
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			add(string(cur))
			cur = cur[:0]
		}
	}
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			cur = append(cur, r)
		} else {
			flush()
		}
	}
	flush()
	// Prefer longer terms first so overlapping matches highlight the fullest span.
	sort.Slice(terms, func(i, j int) bool {
		li, lj := len([]rune(terms[i])), len([]rune(terms[j]))
		if li != lj {
			return li > lj
		}
		return terms[i] < terms[j]
	})
	return terms
}

type runeSpan struct {
	start int
	end   int
}

func highlightStringSnippets(text string, terms []string) []string {
	runes := []rune(text)
	if len(runes) == 0 {
		return nil
	}
	lower := make([]rune, len(runes))
	for i, r := range runes {
		lower[i] = unicode.ToLower(r)
	}

	var spans []runeSpan
	for _, term := range terms {
		tRunes := []rune(term)
		tl := len(tRunes)
		if tl == 0 || tl > len(lower) {
			continue
		}
		for i := 0; i <= len(lower)-tl; i++ {
			match := true
			for k := 0; k < tl; k++ {
				if lower[i+k] != tRunes[k] {
					match = false
					break
				}
			}
			if match {
				spans = append(spans, runeSpan{start: i, end: i + tl})
				i += tl - 1
			}
		}
	}
	if len(spans) == 0 {
		return nil
	}

	sort.Slice(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		return spans[i].end > spans[j].end
	})
	merged := make([]runeSpan, 0, len(spans))
	for _, sp := range spans {
		if len(merged) == 0 || sp.start > merged[len(merged)-1].end {
			merged = append(merged, sp)
		} else if sp.end > merged[len(merged)-1].end {
			merged[len(merged)-1].end = sp.end
		}
	}

	// Group nearby spans into up to maxHighlightsPerField windows of ~highlightWindowRunes.
	var snippets []string
	idx := 0
	for idx < len(merged) && len(snippets) < maxHighlightsPerField {
		first := merged[idx]
		winStart := max(0, first.start-highlightWindowRunes/3)
		winEnd := min(len(runes), winStart+highlightWindowRunes)
		if first.end > winEnd {
			winEnd = min(len(runes), first.end+20)
		}
		var winSpans []runeSpan
		for idx < len(merged) && merged[idx].start < winEnd {
			sp := merged[idx]
			if sp.end > winEnd {
				winEnd = min(len(runes), sp.end+12)
			}
			winSpans = append(winSpans, sp)
			idx++
		}
		var sb strings.Builder
		if winStart > 0 {
			sb.WriteString("...")
		}
		pos := winStart
		for _, sp := range winSpans {
			if sp.start > pos {
				sb.WriteString(html.EscapeString(string(runes[pos:sp.start])))
			}
			sb.WriteString("<mark>")
			sb.WriteString(html.EscapeString(string(runes[sp.start:sp.end])))
			sb.WriteString("</mark>")
			pos = sp.end
		}
		if pos < winEnd {
			sb.WriteString(html.EscapeString(string(runes[pos:winEnd])))
		}
		if winEnd < len(runes) {
			sb.WriteString("...")
		}
		snippets = append(snippets, sb.String())
	}
	return snippets
}
