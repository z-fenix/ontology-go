package usage

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/acme/ontology/internal/spec"
)

// DeprecatedHit identifies one deprecated semantic asset touched during an HTTP request.
type DeprecatedHit struct {
	Kind     string
	Name     string
	Status   spec.SemanticStatus
	SunsetAt string
}

// WriteDeprecationHeaders inspects touched semantic assets and, when any asset has
// status == DEPRECATED, attaches standard RFC 8594 `Deprecation: true` and `Sunset: <HTTP-date>`
// response headers (selecting the earliest valid sunsetAt among hit assets) plus a diagnostic
// `X-Onto-Deprecated-Assets` list. Must be invoked before writing the HTTP response status.
func WriteDeprecationHeaders(w http.ResponseWriter, hits ...DeprecatedHit) {
	if w == nil || len(hits) == 0 {
		return
	}
	seen := map[string]bool{}
	var labels []string
	var earliest time.Time
	hasSunset := false

	for _, h := range hits {
		if h.Status != spec.StatusDeprecated {
			continue
		}
		label := h.Kind + ":" + h.Name
		if h.Kind == "" {
			label = h.Name
		}
		if label != "" && !seen[label] {
			seen[label] = true
			labels = append(labels, label)
		}
		if strings.TrimSpace(h.SunsetAt) != "" {
			if t, err := spec.ParseSunsetAt(h.SunsetAt); err == nil && !t.IsZero() {
				if !hasSunset || t.Before(earliest) {
					earliest = t.UTC()
					hasSunset = true
				}
			}
		}
	}
	if len(labels) == 0 {
		return
	}
	sort.Strings(labels)
	w.Header().Set("Deprecation", "true")
	if hasSunset {
		w.Header().Set("Sunset", earliest.UTC().Format(http.TimeFormat))
	}
	w.Header().Set("X-Onto-Deprecated-Assets", strings.Join(labels, ","))
}

// CollectObjectDeprecatedHits returns DeprecatedHit entries for an ObjectType and any deprecated
// properties among props (or all properties of ot when props is nil, e.g. full-row reads without projection).
func CollectObjectDeprecatedHits(ot *spec.ObjectType, props []string) []DeprecatedHit {
	if ot == nil {
		return nil
	}
	var hits []DeprecatedHit
	if ot.Status == spec.StatusDeprecated {
		hits = append(hits, DeprecatedHit{
			Kind:     KindObjectType,
			Name:     ot.APIName,
			Status:   ot.Status,
			SunsetAt: ot.SunsetAt,
		})
	}
	if props == nil {
		for _, pn := range ot.PropertyOrder {
			if p := ot.Properties[pn]; p != nil && p.Status == spec.StatusDeprecated {
				hits = append(hits, DeprecatedHit{
					Kind:     KindProperty,
					Name:     ot.APIName + "." + pn,
					Status:   p.Status,
					SunsetAt: p.SunsetAt,
				})
			}
		}
		return hits
	}
	seen := map[string]bool{}
	for _, pn := range props {
		if seen[pn] {
			continue
		}
		seen[pn] = true
		if p := ot.Properties[pn]; p != nil && p.Status == spec.StatusDeprecated {
			hits = append(hits, DeprecatedHit{
				Kind:     KindProperty,
				Name:     ot.APIName + "." + pn,
				Status:   p.Status,
				SunsetAt: p.SunsetAt,
			})
		}
	}
	return hits
}
