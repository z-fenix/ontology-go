package agent

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

// CitationRef identifies a single extracted object or media document citation anchor.
type CitationRef struct {
	Kind       string `json:"kind"` // object | document
	Raw        string `json:"raw"`
	Ontology   string `json:"ontology,omitempty"`
	ObjectType string `json:"objectType,omitempty"`
	PK         string `json:"pk,omitempty"`
	MediaSet   string `json:"mediaSet,omitempty"`
	DocumentID string `json:"documentId,omitempty"`
	Filename   string `json:"filename,omitempty"`
	Page       int    `json:"page,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// CitationVerification summarizes deterministic citation grounding verification results.
type CitationVerification struct {
	Policy        string        `json:"policy"` // AUDIT_ONLY | STRIP_UNVERIFIED | BLOCK_ON_UNVERIFIED
	TotalCount    int           `json:"totalCount"`
	Verified      []CitationRef `json:"verified"`
	Unverified    []CitationRef `json:"unverified"`
	VerifiedRatio float64       `json:"verifiedRatio"`
	StrippedCount int           `json:"strippedCount,omitempty"`
}

// UnverifiedCitationsBlockedError is returned when BLOCK_ON_UNVERIFIED rejects a response containing unverified citations.
type UnverifiedCitationsBlockedError struct {
	Verification CitationVerification
}

func (e *UnverifiedCitationsBlockedError) Error() string {
	return fmt.Sprintf("response blocked by BLOCK_ON_UNVERIFIED citation policy: %d unverified citation(s) detected", len(e.Verification.Unverified))
}

// EffectiveCitationPolicy normalizes a citationPolicy string, defaulting empty values to AUDIT_ONLY.
func EffectiveCitationPolicy(policy string) string {
	p := strings.ToUpper(strings.TrimSpace(policy))
	if spec.ValidCitationPolicy(p) {
		return p
	}
	return spec.CitationPolicyAuditOnly
}

// AllowedCitationSet holds the turn- or execution-scoped set of objects and media document pages
// returned by authorized tool calls. It is strictly in-memory and NEVER probes any backing database
// or service (preventing blind PK existence-probe side channels).
type AllowedCitationSet struct {
	objects   map[string]bool
	docs      map[string]bool
	docPages  map[string]map[int]bool
	files     map[string]bool
	filePages map[string]map[int]bool
}

// NewAllowedCitationSet initializes an empty per-turn citation allowlist.
func NewAllowedCitationSet() *AllowedCitationSet {
	return &AllowedCitationSet{
		objects:   map[string]bool{},
		docs:      map[string]bool{},
		docPages:  map[string]map[int]bool{},
		files:     map[string]bool{},
		filePages: map[string]map[int]bool{},
	}
}

// AddObject records an authorized (objectType, pk) pair.
func (s *AllowedCitationSet) AddObject(objectType, pk string) {
	if s == nil {
		return
	}
	ot := strings.TrimSpace(objectType)
	id := strings.TrimSpace(pk)
	if ot == "" || id == "" {
		return
	}
	s.objects[ot+"\x00"+id] = true
}

// AddFederatedObject records an authorized object from a federated upstream ontology under its
// ontology-qualified key, alias-qualified key (when provided), and unqualified objectType key.
func (s *AllowedCitationSet) AddFederatedObject(ontology, alias, objectType, pk string) {
	if s == nil {
		return
	}
	ot := strings.TrimSpace(objectType)
	id := strings.TrimSpace(pk)
	if ot == "" || id == "" {
		return
	}
	s.AddObject(ot, id)
	if ont := strings.TrimSpace(ontology); ont != "" {
		s.AddObject(ont+"."+ot, id)
	}
	if al := strings.TrimSpace(alias); al != "" {
		s.AddObject(al+"."+ot, id)
	}
}

// AddDocument records an authorized media document (and optional 1-based page number).
func (s *AllowedCitationSet) AddDocument(mediaSet, documentID, filename string, page int) {
	if s == nil {
		return
	}
	ms := strings.TrimSpace(mediaSet)
	doc := strings.TrimSpace(documentID)
	fn := strings.ToLower(strings.TrimSpace(filename))
	if ms != "" && doc != "" {
		dk := ms + "\x00" + doc
		s.docs[dk] = true
		if page > 0 {
			if s.docPages[dk] == nil {
				s.docPages[dk] = map[int]bool{}
			}
			s.docPages[dk][page] = true
		}
	}
	if fn != "" {
		s.files[fn] = true
		if page > 0 {
			if s.filePages[fn] == nil {
				s.filePages[fn] = map[int]bool{}
			}
			s.filePages[fn][page] = true
		}
	}
}

// AddMediaPayloads registers all authorized media payloads and their accessible pages.
func (s *AllowedCitationSet) AddMediaPayloads(items []MediaPayload) {
	if s == nil {
		return
	}
	for _, mp := range items {
		if mp.ObjectType != "" && mp.ObjectPK != "" {
			s.AddObject(mp.ObjectType, mp.ObjectPK)
		}
		if mp.PageCount > 0 {
			for p := 1; p <= mp.PageCount; p++ {
				s.AddDocument(mp.MediaSet, mp.DocumentID, mp.Filename, p)
			}
		} else {
			s.AddDocument(mp.MediaSet, mp.DocumentID, mp.Filename, 0)
		}
	}
}

// HasObject reports whether (objectType, pk) appeared in the authorized set.
func (s *AllowedCitationSet) HasObject(objectType, pk string) bool {
	if s == nil {
		return false
	}
	return s.objects[strings.TrimSpace(objectType)+"\x00"+strings.TrimSpace(pk)]
}

// HasDocument reports whether (mediaSet, docId) and optional page appeared in the authorized set.
func (s *AllowedCitationSet) HasDocument(mediaSet, documentID string, page int) (bool, string) {
	if s == nil {
		return false, "document not present in authorized tool results"
	}
	dk := strings.TrimSpace(mediaSet) + "\x00" + strings.TrimSpace(documentID)
	if !s.docs[dk] {
		return false, "document not present in authorized tool results"
	}
	if page > 0 {
		if s.docPages[dk] == nil || !s.docPages[dk][page] {
			return false, fmt.Sprintf("page %d not present in authorized document results", page)
		}
	}
	return true, ""
}

// HasFilePage reports whether (filename, page) appeared in the authorized set.
func (s *AllowedCitationSet) HasFilePage(filename string, page int) (bool, string) {
	if s == nil {
		return false, "document not present in authorized tool results"
	}
	fn := strings.ToLower(strings.TrimSpace(filename))
	if !s.files[fn] {
		return false, "document filename not present in authorized tool results"
	}
	if page > 0 {
		if s.filePages[fn] == nil || !s.filePages[fn][page] {
			return false, fmt.Sprintf("page %d not present in authorized document results", page)
		}
	}
	return true, ""
}

var (
	reCitationUntrustedEnvelope = regexp.MustCompile(`(?s)<untrusted_data_[^>]+>\s*(.*?)\s*</untrusted_data_[^>]+>`)
	reObjAnchor                 = regexp.MustCompile(`\[\[obj:([^:\]\s]+):([^\]\s]+)\]\]`)
	reObjRID                    = regexp.MustCompile(`\bri\.object\.([A-Za-z0-9_-]+)\.([A-Za-z0-9_-]+)\.([A-Za-z0-9_.:-]+)`)
	reDocAnchor                 = regexp.MustCompile(`\[\[doc:([^:\]\s]+):([^#\]\s]+)(?:#p(\d+))?\]\]`)
	reFilePageAnchor            = regexp.MustCompile(`\[([^\[\]·•\n]+?)\s*[·•]\s*(?:第\s*(\d+)\s*页|(?:Page|page|p\.)\s*(\d+))\]`)
)

// IngestToolOutput parses an authorized (non-error) tool result payload into AllowedCitationSet.
func (s *AllowedCitationSet) IngestToolOutput(toolName string, input map[string]any, output any) {
	if s == nil || output == nil {
		return
	}
	// If the tool queried a federated "<alias>.<ObjectType>", record the alias prefix so
	// both [[obj:<alias>.<Type>:<PK>]] and ri.object.<ont>.<Type>.<PK> verify without DB probes.
	aliasPrefix := ""
	if input != nil {
		if otArg, _ := input["objectType"].(string); strings.Contains(otArg, ".") {
			if al, _, ok := strings.Cut(strings.TrimSpace(otArg), "."); ok {
				aliasPrefix = al
			}
		}
	}
	if rawStr, ok := output.(string); ok {
		cleaned := strings.TrimSpace(rawStr)
		if m := reCitationUntrustedEnvelope.FindStringSubmatch(cleaned); len(m) == 2 {
			cleaned = strings.TrimSpace(m[1])
		}
		var parsed any
		if err := json.Unmarshal([]byte(cleaned), &parsed); err == nil {
			s.ingestValueWithAlias(parsed, aliasPrefix)
			return
		}
		// Fallback: scan any authorized ri.object.* RIDs emitted in plain-text tool outputs (e.g. markdown context).
		for _, match := range reObjRID.FindAllStringSubmatch(cleaned, -1) {
			if len(match) == 4 {
				s.AddFederatedObject(match[1], aliasPrefix, match[2], match[3])
			}
		}
		return
	}
	s.ingestValueWithAlias(output, aliasPrefix)
}

// IngestValue recursively extracts authorized objects and document chunks from any decoded JSON structure.
func (s *AllowedCitationSet) IngestValue(v any) {
	s.ingestValueWithAlias(v, "")
}

func (s *AllowedCitationSet) ingestValueWithAlias(v any, aliasPrefix string) {
	if s == nil || v == nil {
		return
	}
	switch x := v.(type) {
	case map[string]any:
		s.ingestMap(x, aliasPrefix)
	case []any:
		for _, item := range x {
			s.ingestValueWithAlias(item, aliasPrefix)
		}
	case []map[string]any:
		for _, item := range x {
			s.ingestMap(item, aliasPrefix)
		}
	case string:
		for _, match := range reObjRID.FindAllStringSubmatch(x, -1) {
			if len(match) == 4 {
				s.AddFederatedObject(match[1], aliasPrefix, match[2], match[3])
			}
		}
	}
}

func (s *AllowedCitationSet) ingestMap(m map[string]any, aliasPrefix string) {
	if len(m) == 0 {
		return
	}
	// 1. Object identity: (type|objectType|_objectType, pk|objectPk) or rid.
	ontName := firstMapString(m, "_ontology", "ontology", "sourceOntology")
	ot := firstMapString(m, "type", "objectType", "_objectType")
	pk := firstMapString(m, "pk", "objectPk")
	if ot != "" && pk != "" && ot != "object" && ot != "document" && ot != "text" && ot != "tool_result" {
		s.AddFederatedObject(ontName, aliasPrefix, ot, pk)
	}
	if rid := firstMapString(m, "rid"); rid != "" {
		if match := reObjRID.FindStringSubmatch(rid); len(match) == 4 {
			s.AddFederatedObject(match[1], aliasPrefix, match[2], match[3])
		}
	}

	// 2. Document / Media chunk identity.
	ms := firstMapString(m, "mediaSet", "mediaSetId", "media_set", "media_set_id")
	docID := firstMapString(m, "documentId", "docId", "document_id")
	fn := firstMapString(m, "filename", "fileName", "file_name")
	page := firstMapInt(m, "page", "pageNumber", "pageNum", "page_number")
	pageCount := firstMapInt(m, "pageCount", "page_count")
	if (ms != "" && docID != "") || fn != "" {
		if page > 0 {
			s.AddDocument(ms, docID, fn, page)
		} else if pageCount > 0 {
			for p := 1; p <= pageCount; p++ {
				s.AddDocument(ms, docID, fn, p)
			}
		} else {
			s.AddDocument(ms, docID, fn, 0)
		}
	}

	// 3. Recurse into nested collections and properties.
	for _, val := range m {
		switch val.(type) {
		case map[string]any, []any, []map[string]any:
			s.ingestValueWithAlias(val, aliasPrefix)
		}
	}
}

func firstMapString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func firstMapInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch n := v.(type) {
		case int:
			if n > 0 {
				return n
			}
		case int64:
			if n > 0 {
				return int(n)
			}
		case float64:
			if int(n) > 0 {
				return int(n)
			}
		case string:
			if parsed, err := strconv.Atoi(strings.TrimSpace(n)); err == nil && parsed > 0 {
				return parsed
			}
		}
	}
	return 0
}

func verifyCitationRef(ref CitationRef, allowed *AllowedCitationSet) (bool, string) {
	if ref.Kind == "object" {
		if ref.Ontology != "" && allowed.HasObject(ref.Ontology+"."+ref.ObjectType, ref.PK) {
			return true, ""
		}
		if allowed.HasObject(ref.ObjectType, ref.PK) {
			return true, ""
		}
		return false, "object not present in authorized tool results"
	}
	if ref.MediaSet != "" && ref.DocumentID != "" {
		return allowed.HasDocument(ref.MediaSet, ref.DocumentID, ref.Page)
	}
	if ref.Filename != "" {
		return allowed.HasFilePage(ref.Filename, ref.Page)
	}
	return false, "document not present in authorized tool results"
}

type textCitationMatch struct {
	start int
	end   int
	ref   CitationRef
}

func extractTextCitations(text string) []textCitationMatch {
	if text == "" {
		return nil
	}
	var matches []textCitationMatch
	overlaps := func(s, e int) bool {
		for _, m := range matches {
			if s < m.end && e > m.start {
				return true
			}
		}
		return false
	}

	for _, idx := range reObjAnchor.FindAllStringSubmatchIndex(text, -1) {
		matches = append(matches, textCitationMatch{
			start: idx[0],
			end:   idx[1],
			ref: CitationRef{
				Kind:       "object",
				Raw:        text[idx[0]:idx[1]],
				ObjectType: strings.TrimSpace(text[idx[2]:idx[3]]),
				PK:         strings.TrimSpace(text[idx[4]:idx[5]]),
			},
		})
	}
	for _, idx := range reDocAnchor.FindAllStringSubmatchIndex(text, -1) {
		if overlaps(idx[0], idx[1]) {
			continue
		}
		page := 0
		if idx[6] >= 0 && idx[7] >= 0 {
			page, _ = strconv.Atoi(text[idx[6]:idx[7]])
		}
		matches = append(matches, textCitationMatch{
			start: idx[0],
			end:   idx[1],
			ref: CitationRef{
				Kind:       "document",
				Raw:        text[idx[0]:idx[1]],
				MediaSet:   strings.TrimSpace(text[idx[2]:idx[3]]),
				DocumentID: strings.TrimSpace(text[idx[4]:idx[5]]),
				Page:       page,
			},
		})
	}
	for _, idx := range reFilePageAnchor.FindAllStringSubmatchIndex(text, -1) {
		if overlaps(idx[0], idx[1]) {
			continue
		}
		page := 0
		if idx[4] >= 0 && idx[5] >= 0 {
			page, _ = strconv.Atoi(text[idx[4]:idx[5]])
		} else if idx[6] >= 0 && idx[7] >= 0 {
			page, _ = strconv.Atoi(text[idx[6]:idx[7]])
		}
		matches = append(matches, textCitationMatch{
			start: idx[0],
			end:   idx[1],
			ref: CitationRef{
				Kind:     "document",
				Raw:      text[idx[0]:idx[1]],
				Filename: strings.TrimSpace(text[idx[2]:idx[3]]),
				Page:     page,
			},
		})
	}
	for _, idx := range reObjRID.FindAllStringSubmatchIndex(text, -1) {
		if overlaps(idx[0], idx[1]) {
			continue
		}
		raw := strings.TrimRight(text[idx[0]:idx[1]], ".,;:!?)")
		pkEnd := idx[7] - (idx[1] - (idx[0] + len(raw)))
		if pkEnd <= idx[6] {
			continue
		}
		matches = append(matches, textCitationMatch{
			start: idx[0],
			end:   idx[0] + len(raw),
			ref: CitationRef{
				Kind:       "object",
				Raw:        raw,
				Ontology:   strings.TrimSpace(text[idx[2]:idx[3]]),
				ObjectType: strings.TrimSpace(text[idx[4]:idx[5]]),
				PK:         strings.TrimSpace(text[idx[6]:pkEnd]),
			},
		})
	}
	return matches
}

func parseStructuredCitationItem(item any) (CitationRef, bool) {
	switch x := item.(type) {
	case string:
		ms := extractTextCitations(x)
		if len(ms) > 0 {
			return ms[0].ref, true
		}
		return CitationRef{}, false
	case map[string]any:
		rawB, _ := json.Marshal(x)
		raw := string(rawB)
		if rid := firstMapString(x, "rid"); rid != "" {
			if m := reObjRID.FindStringSubmatch(rid); len(m) == 4 {
				return CitationRef{Kind: "object", Raw: rid, ObjectType: m[2], PK: m[3]}, true
			}
		}
		ot := firstMapString(x, "objectType", "type")
		pk := firstMapString(x, "pk", "objectPk")
		if ot != "" && pk != "" && ot != "document" {
			return CitationRef{Kind: "object", Raw: raw, ObjectType: ot, PK: pk}, true
		}
		ms := firstMapString(x, "mediaSet", "mediaSetId")
		docID := firstMapString(x, "documentId", "docId")
		fn := firstMapString(x, "filename", "fileName")
		page := firstMapInt(x, "page", "pageNumber", "pageNum")
		if (ms != "" && docID != "") || fn != "" {
			return CitationRef{
				Kind:       "document",
				Raw:        raw,
				MediaSet:   ms,
				DocumentID: docID,
				Filename:   fn,
				Page:       page,
			}, true
		}
	}
	return CitationRef{}, false
}

func processTextWithPolicy(text string, allowed *AllowedCitationSet, strip bool, verified, unverified *[]CitationRef, stripped *int) string {
	matches := extractTextCitations(text)
	if len(matches) == 0 {
		return text
	}
	// Evaluate every match and track unverified spans for optional stripping.
	type span struct{ start, end int }
	var removeSpans []span
	for _, m := range matches {
		if ok, reason := verifyCitationRef(m.ref, allowed); ok {
			*verified = append(*verified, m.ref)
		} else {
			bad := m.ref
			bad.Reason = reason
			*unverified = append(*unverified, bad)
			if strip {
				removeSpans = append(removeSpans, span{start: m.start, end: m.end})
				*stripped++
			}
		}
	}
	if !strip || len(removeSpans) == 0 {
		return text
	}
	// Sort spans descending by start offset so slicing never invalidates earlier indices.
	for i := 0; i < len(removeSpans); i++ {
		for j := i + 1; j < len(removeSpans); j++ {
			if removeSpans[j].start > removeSpans[i].start {
				removeSpans[i], removeSpans[j] = removeSpans[j], removeSpans[i]
			}
		}
	}
	out := text
	for _, sp := range removeSpans {
		out = out[:sp.start] + out[sp.end:]
	}
	// Collapse redundant double spaces left by stripped inline tokens without breaking newlines.
	for strings.Contains(out, "  ") {
		out = strings.ReplaceAll(out, "  ", " ")
	}
	return strings.TrimSpace(out)
}

func processStructuredWithPolicy(v any, allowed *AllowedCitationSet, strip bool, verified, unverified *[]CitationRef, stripped *int) any {
	switch x := v.(type) {
	case string:
		return processTextWithPolicy(x, allowed, strip, verified, unverified, stripped)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = processStructuredWithPolicy(item, allowed, strip, verified, unverified, stripped)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if strings.EqualFold(k, "citations") {
				if arr, ok := val.([]any); ok {
					kept := make([]any, 0, len(arr))
					for _, item := range arr {
						ref, isCit := parseStructuredCitationItem(item)
						if !isCit {
							kept = append(kept, item)
							continue
						}
						if ok, reason := verifyCitationRef(ref, allowed); ok {
							*verified = append(*verified, ref)
							kept = append(kept, item)
						} else {
							ref.Reason = reason
							*unverified = append(*unverified, ref)
							if strip {
								*stripped++
							} else {
								kept = append(kept, item)
							}
						}
					}
					out[k] = kept
					continue
				}
			}
			out[k] = processStructuredWithPolicy(val, allowed, strip, verified, unverified, stripped)
		}
		return out
	default:
		return v
	}
}

// VerifyAndApplyCitationPolicy deterministically verifies every citation in text and/or structured output
// strictly against allowed (zero DB or service probes) and applies AUDIT_ONLY, STRIP_UNVERIFIED, or BLOCK_ON_UNVERIFIED.
func VerifyAndApplyCitationPolicy(
	policy string,
	text string,
	structured any,
	allowed *AllowedCitationSet,
) (string, any, CitationVerification, *UnverifiedCitationsBlockedError) {
	effPolicy := EffectiveCitationPolicy(policy)
	strip := effPolicy == spec.CitationPolicyStripUnverified
	verified := []CitationRef{}
	unverified := []CitationRef{}
	strippedCount := 0

	cleanedText := text
	if text != "" {
		cleanedText = processTextWithPolicy(text, allowed, strip, &verified, &unverified, &strippedCount)
	}
	cleanedStructured := structured
	if structured != nil {
		cleanedStructured = processStructuredWithPolicy(structured, allowed, strip, &verified, &unverified, &strippedCount)
	}

	total := len(verified) + len(unverified)
	ratio := 1.0
	if total > 0 {
		ratio = float64(len(verified)) / float64(total)
	}
	report := CitationVerification{
		Policy:        effPolicy,
		TotalCount:    total,
		Verified:      verified,
		Unverified:    unverified,
		VerifiedRatio: ratio,
		StrippedCount: strippedCount,
	}
	if effPolicy == spec.CitationPolicyBlockOnUnverified && len(unverified) > 0 {
		return cleanedText, cleanedStructured, report, &UnverifiedCitationsBlockedError{Verification: report}
	}
	return cleanedText, cleanedStructured, report, nil
}
