package objstore

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/acme/ontology/internal/spec"
)

// MediaReference is the canonical JSONB envelope stored in a `mediaReference` property.
type MediaReference struct {
	MediaSet   string         `json:"mediaSet,omitempty"`
	DocumentID string         `json:"documentId,omitempty"`
	VersionNum int            `json:"versionNum,omitempty"`
	Page       int            `json:"page,omitempty"`
	MimeType   string         `json:"mimeType,omitempty"`
	Filename   string         `json:"filename,omitempty"`
	SHA256     string         `json:"sha256,omitempty"`
	Locator    string         `json:"locator,omitempty"`
	BBox       map[string]any `json:"bbox,omitempty"`
	Erased     bool           `json:"_erased,omitempty"`
}

// ParseMediaReference parses and canonicalizes a `mediaReference` value from a map, struct, or JSON string.
func ParseMediaReference(v any) (*MediaReference, map[string]any, error) {
	if v == nil {
		return nil, nil, fmt.Errorf("mediaReference value is nil")
	}
	var m map[string]any
	switch x := v.(type) {
	case *MediaReference:
		if x == nil {
			return nil, nil, fmt.Errorf("mediaReference value is nil")
		}
		b, err := json.Marshal(x)
		if err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(b, &m); err != nil {
			return nil, nil, err
		}
	case MediaReference:
		b, err := json.Marshal(x)
		if err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(b, &m); err != nil {
			return nil, nil, err
		}
	case map[string]any:
		m = x
	case string:
		trimmed := strings.TrimSpace(x)
		if !strings.HasPrefix(trimmed, "{") {
			return nil, nil, fmt.Errorf("mediaReference must be a JSON object with mediaSet and documentId")
		}
		if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
			return nil, nil, fmt.Errorf("invalid mediaReference JSON: %w", err)
		}
	default:
		return nil, nil, fmt.Errorf("expected mediaReference object, got %T", v)
	}

	if erased, _ := m["_erased"].(bool); erased {
		ref := &MediaReference{Erased: true}
		return ref, map[string]any{"_erased": true}, nil
	}

	mediaSet, _ := m["mediaSet"].(string)
	mediaSet = strings.TrimSpace(mediaSet)
	docID, _ := m["documentId"].(string)
	docID = strings.TrimSpace(docID)
	if mediaSet == "" {
		return nil, nil, fmt.Errorf("mediaReference requires non-empty mediaSet")
	}
	if docID == "" {
		return nil, nil, fmt.Errorf("mediaReference requires non-empty documentId")
	}

	ref := &MediaReference{
		MediaSet:   mediaSet,
		DocumentID: docID,
	}
	canon := map[string]any{
		"mediaSet":   mediaSet,
		"documentId": docID,
	}
	if rawVer, ok := m["versionNum"]; ok && rawVer != nil {
		ver, ok := toInt64(rawVer)
		if !ok || ver < 0 {
			return nil, nil, fmt.Errorf("mediaReference versionNum must be a non-negative integer")
		}
		if ver > 0 {
			ref.VersionNum = int(ver)
			canon["versionNum"] = int(ver)
		}
	}
	if rawPage, ok := m["page"]; ok && rawPage != nil {
		pg, ok := toInt64(rawPage)
		if !ok || pg < 0 {
			return nil, nil, fmt.Errorf("mediaReference page must be a non-negative integer")
		}
		if pg > 0 {
			ref.Page = int(pg)
			canon["page"] = int(pg)
		}
	}
	if mt, _ := m["mimeType"].(string); strings.TrimSpace(mt) != "" {
		ref.MimeType = strings.TrimSpace(mt)
		canon["mimeType"] = ref.MimeType
	}
	if fn, _ := m["filename"].(string); strings.TrimSpace(fn) != "" {
		ref.Filename = strings.TrimSpace(fn)
		canon["filename"] = ref.Filename
	}
	if sum, _ := m["sha256"].(string); strings.TrimSpace(sum) != "" {
		ref.SHA256 = strings.TrimSpace(sum)
		canon["sha256"] = ref.SHA256
	}
	if loc, _ := m["locator"].(string); strings.TrimSpace(loc) != "" {
		ref.Locator = strings.TrimSpace(loc)
		canon["locator"] = ref.Locator
	}
	if bbox, ok := m["bbox"].(map[string]any); ok && len(bbox) > 0 {
		ref.BBox = bbox
		canon["bbox"] = bbox
	}
	return ref, canon, nil
}

// MatchMimeType reports whether mime matches at least one MIME pattern (exact or `type/*`).
func MatchMimeType(mime string, patterns []string) bool {
	if len(patterns) == 0 {
		return true
	}
	base := strings.ToLower(strings.TrimSpace(mime))
	if semi := strings.IndexByte(base, ';'); semi >= 0 {
		base = strings.TrimSpace(base[:semi])
	}
	if base == "" {
		return false
	}
	for _, pat := range patterns {
		p := strings.ToLower(strings.TrimSpace(pat))
		if p == "" {
			continue
		}
		if p == "*/*" || p == base {
			return true
		}
		if strings.HasSuffix(p, "/*") {
			prefix := strings.TrimSuffix(p, "*")
			if strings.HasPrefix(base, prefix) {
				return true
			}
		}
	}
	return false
}

// ValidateMediaReferenceValue validates v against the canonical envelope and optional MediaConstraint.
func ValidateMediaReferenceValue(v any, mc *spec.MediaConstraint) (map[string]any, error) {
	ref, canon, err := ParseMediaReference(v)
	if err != nil {
		return nil, err
	}
	if ref.Erased || mc == nil {
		return canon, nil
	}
	if len(mc.AllowedMediaSets) > 0 {
		matched := false
		for _, allowed := range mc.AllowedMediaSets {
			if strings.TrimSpace(allowed) == ref.MediaSet {
				matched = true
				break
			}
		}
		if !matched {
			return nil, fmt.Errorf("mediaSet %q is not in allowedMediaSets %v", ref.MediaSet, mc.AllowedMediaSets)
		}
	}
	if len(mc.AcceptMimeTypes) > 0 && ref.MimeType != "" {
		if !MatchMimeType(ref.MimeType, mc.AcceptMimeTypes) {
			return nil, fmt.Errorf("mimeType %q is not accepted by %v", ref.MimeType, mc.AcceptMimeTypes)
		}
	}
	return canon, nil
}
