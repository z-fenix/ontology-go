package query

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
)

// Limits and defaults for deterministic subgraph context assembly.
const (
	DefaultContextMaxHops     = 1
	MaxContextHops            = 3
	DefaultContextMaxTokens   = 4000
	MinContextTokens          = 32
	MaxContextTokens          = 32768
	DefaultContextMaxObjects  = 50
	MaxContextObjects         = 200
	MaxContextSeeds           = 32
	MaxContextPerLink         = 25
	MaxContextLogsPerObject   = 5
	MaxAttachmentExcerptRunes = 400
)

// ContextRequest specifies anchor objects, BFS hop depth, and token budget for deterministic subgraph assembly.
type ContextRequest struct {
	Seeds              []objstore.ObjectRef `json:"seeds"`
	MaxHops            *int                 `json:"maxHops,omitempty"`
	MaxTokens          int                  `json:"maxTokens,omitempty"`
	MaxObjects         int                  `json:"maxObjects,omitempty"`
	IncludeLogs        *bool                `json:"includeLogs,omitempty"`
	IncludeAttachments *bool                `json:"includeAttachments,omitempty"`
	OntologyVersion    *int64               `json:"ontologyVersion,omitempty"`
}

// ContextLogEntry summarizes one recent zero-copy virtual [Log] entry touching an object.
type ContextLogEntry struct {
	RID        string `json:"rid"`
	PK         string `json:"pk"`
	ActionType string `json:"actionType,omitempty"`
	Status     string `json:"status,omitempty"`
	Actor      string `json:"actor,omitempty"`
	CreatedAt  string `json:"createdAt,omitempty"`
}

// ContextAttachment summarizes a bound attachment property and an optional extracted text excerpt.
type ContextAttachment struct {
	Property     string   `json:"property"`
	AttachmentID string   `json:"attachmentId"`
	Filename     string   `json:"filename"`
	ContentType  string   `json:"contentType"`
	SizeBytes    int64    `json:"sizeBytes"`
	Markings     []string `json:"markings,omitempty"`
	Excerpt      string   `json:"excerpt,omitempty"`
}

// ContextNode is one permission-checked, clearance- and marking-redacted object in the assembled subgraph.
type ContextNode struct {
	Type        string              `json:"type"`
	PK          string              `json:"pk"`
	RID         string              `json:"rid"`
	Version     int64               `json:"version"`
	Hop         int                 `json:"hop"`
	Title       string              `json:"title,omitempty"`
	Markings    []string            `json:"markings,omitempty"`
	Properties  map[string]any      `json:"properties"`
	Redacted    []string            `json:"__redacted,omitempty"`
	Logs        []ContextLogEntry   `json:"logs,omitempty"`
	Attachments []ContextAttachment `json:"attachments,omitempty"`
}

// ContextEdgeEnd identifies an endpoint of a traversed relationship edge.
type ContextEdgeEnd struct {
	Type string `json:"type"`
	PK   string `json:"pk"`
	RID  string `json:"rid,omitempty"`
}

// ContextEdge connects two objects included in the assembled subgraph.
type ContextEdge struct {
	From ContextEdgeEnd `json:"from"`
	Link string         `json:"link"`
	To   ContextEdgeEnd `json:"to"`
}

// ContextCitation provides exact RID grounding metadata for AI agents.
type ContextCitation struct {
	RID   string `json:"rid"`
	Type  string `json:"type"`
	PK    string `json:"pk"`
	Hop   int    `json:"hop"`
	Title string `json:"title,omitempty"`
}

// ContextResult is the deterministic, token-budgeted subgraph context package.
type ContextResult struct {
	Nodes           []ContextNode     `json:"nodes"`
	Edges           []ContextEdge     `json:"edges"`
	Citations       []ContextCitation `json:"citations"`
	Markings        []string          `json:"markings,omitempty"`
	Markdown        string            `json:"markdown"`
	UsedTokens      int               `json:"usedTokens"`
	MaxTokens       int               `json:"maxTokens"`
	Truncated       bool              `json:"truncated"`
	OntologyVersion int64             `json:"ontologyVersion"`
}

// EstimateTokens computes a 100% deterministic token count estimate for mixed ASCII/JSON and CJK text
// (~4 ASCII bytes per token, ~1.5 non-ASCII runes per token).
func EstimateTokens(s string) int {
	if s == "" {
		return 0
	}
	var asciiBytes, nonASCII int
	for _, r := range s {
		if r < 0x80 {
			asciiBytes++
		} else {
			nonASCII++
		}
	}
	n := (asciiBytes+3)/4 + (nonASCII*2+2)/3
	if n < 1 {
		return 1
	}
	return n
}

// ObjectsContext assembles a deterministic, permission-filtered, token-budgeted subgraph around req.Seeds.
// No LLM inference or non-deterministic sampling runs here.
func (s *Service) ObjectsContext(ctx context.Context, c Caller, req ContextRequest) (*ContextResult, error) {
	ctx = callerCtx(ctx, c)
	ont, err := s.ontology(ctx, req.OntologyVersion)
	if err != nil {
		return nil, err
	}
	if len(req.Seeds) == 0 || len(req.Seeds) > MaxContextSeeds {
		return nil, apperr.BadRequest("INVALID_SEEDS", "seeds must contain 1..%d object references", MaxContextSeeds)
	}
	maxHops := DefaultContextMaxHops
	if req.MaxHops != nil {
		maxHops = *req.MaxHops
	}
	if maxHops < 0 || maxHops > MaxContextHops {
		return nil, apperr.BadRequest("INVALID_MAX_HOPS", "maxHops must be between 0 and %d", MaxContextHops)
	}
	maxTokens := req.MaxTokens
	if maxTokens == 0 {
		maxTokens = DefaultContextMaxTokens
	}
	if maxTokens < MinContextTokens || maxTokens > MaxContextTokens {
		return nil, apperr.BadRequest("INVALID_MAX_TOKENS", "maxTokens must be between %d and %d", MinContextTokens, MaxContextTokens)
	}
	maxObjects := req.MaxObjects
	if maxObjects == 0 {
		maxObjects = DefaultContextMaxObjects
	}
	if maxObjects < 1 || maxObjects > MaxContextObjects {
		return nil, apperr.BadRequest("INVALID_MAX_OBJECTS", "maxObjects must be between 1 and %d", MaxContextObjects)
	}
	includeLogs := true
	if req.IncludeLogs != nil {
		includeLogs = *req.IncludeLogs
	}
	includeAttachments := true
	if req.IncludeAttachments != nil {
		includeAttachments = *req.IncludeAttachments
	}

	type queueItem struct {
		view ObjectView
		hop  int
	}
	visited := map[objstore.ObjectRef]bool{}
	var queue []queueItem

	for i, seed := range req.Seeds {
		seed.Type = strings.TrimSpace(seed.Type)
		seed.PK = strings.TrimSpace(seed.PK)
		if seed.Type == "" || seed.PK == "" {
			return nil, apperr.BadRequest("INVALID_SEEDS", "seeds[%d] requires non-empty type and pk", i)
		}
		if _, err := objectType(ont, seed.Type); err != nil {
			return nil, err
		}
		if visited[seed] {
			continue
		}
		view, _, gerr := s.Get(ctx, c, &ont.Version, seed.Type, seed.PK)
		if gerr != nil {
			return nil, gerr
		}
		visited[seed] = true
		queue = append(queue, queueItem{view: *view, hop: 0})
	}

	header := fmt.Sprintf("# Ontology Context (%s v%d)\n", ont.APIName, ont.Version)
	if ov := objstore.ScenarioOverlayFromContext(ctx); ov != nil && ov.ScenarioID != "" {
		header = fmt.Sprintf("# Ontology Context (%s v%d, scenario=%s)\n", ont.APIName, ont.Version, ov.ScenarioID)
	}
	var mdBuilder strings.Builder
	mdBuilder.WriteString(header)

	nodes := make([]ContextNode, 0, len(queue))
	includedRID := map[objstore.ObjectRef]string{}
	citations := make([]ContextCitation, 0, len(queue))
	var rawEdges []ContextEdge
	var contextMarkings []string
	truncated := false

	for idx := 0; idx < len(queue); idx++ {
		item := queue[idx]
		ref := objstore.ObjectRef{Type: item.view.Type, PK: item.view.PK}
		if len(nodes) >= maxObjects {
			truncated = true
			break
		}
		ot := ont.ObjectTypes[item.view.Type]
		node := s.buildContextNode(ctx, c, ont, ot, item.view, item.hop, includeLogs, includeAttachments)

		section, fits, partTrunc := fitNodeMarkdown(ot, &node, mdBuilder.String(), maxTokens, item.hop == 0 && len(nodes) == 0)
		if partTrunc {
			truncated = true
		}
		if !fits {
			truncated = true
			break
		}
		mdBuilder.WriteString(section)
		nodes = append(nodes, node)
		contextMarkings = authz.UnionMarkings(contextMarkings, node.Markings)
		for _, att := range node.Attachments {
			contextMarkings = authz.UnionMarkings(contextMarkings, att.Markings)
		}
		if ot != nil {
			redSet := make(map[string]bool, len(node.Redacted))
			for _, r := range node.Redacted {
				redSet[r] = true
			}
			for pn := range node.Properties {
				if redSet[pn] {
					continue
				}
				if p := ot.Properties[pn]; p != nil && len(p.Markings) > 0 {
					contextMarkings = authz.UnionMarkings(contextMarkings, p.Markings)
				}
			}
		}
		includedRID[ref] = node.RID
		citations = append(citations, ContextCitation{
			RID:   node.RID,
			Type:  node.Type,
			PK:    node.PK,
			Hop:   node.Hop,
			Title: node.Title,
		})

		if item.hop >= maxHops || ot == nil {
			continue
		}
		// Expand deterministic sorted navigation names.
		for _, nav := range ont.NavigationNames(item.view.Type) {
			n, ok := ont.Navigate(item.view.Type, nav)
			if !ok {
				continue
			}
			targetOT := ont.ObjectTypes[n.Target]
			if targetOT != nil && targetOT.Virtual != nil && targetOT.Virtual.Kind == spec.VirtualActionLog {
				// Virtual [Log] entries are already summarized under node.Logs when includeLogs=true.
				continue
			}
			page, lerr := s.Links(ctx, c, &ont.Version, item.view.Type, item.view.PK, nav, MaxContextPerLink)
			if lerr != nil {
				truncated = true // the rest of the context is still useful, but it is not complete
				continue
			}
			// Sort neighbors deterministically by (Type, PK).
			neighbors := append([]ObjectView(nil), page.Data...)
			sort.Slice(neighbors, func(i, j int) bool {
				if neighbors[i].Type != neighbors[j].Type {
					return neighbors[i].Type < neighbors[j].Type
				}
				return neighbors[i].PK < neighbors[j].PK
			})
			for _, nb := range neighbors {
				nbRef := objstore.ObjectRef{Type: nb.Type, PK: nb.PK}
				rawEdges = append(rawEdges, ContextEdge{
					From: ContextEdgeEnd{Type: ref.Type, PK: ref.PK, RID: node.RID},
					Link: nav,
					To:   ContextEdgeEnd{Type: nb.Type, PK: nb.PK, RID: nb.RID},
				})
				if !visited[nbRef] {
					visited[nbRef] = true
					queue = append(queue, queueItem{view: nb, hop: item.hop + 1})
				}
			}
		}
	}

	// Keep only edges whose endpoints both made it into the final budgeted node set, deduplicated & sorted.
	edges := filterAndSortEdges(rawEdges, includedRID)
	if len(edges) > 0 {
		edgeSection := renderEdgesMarkdown(edges)
		if EstimateTokens(mdBuilder.String()+edgeSection) <= maxTokens {
			mdBuilder.WriteString(edgeSection)
		} else {
			truncated = true
		}
	}

	finalMD := mdBuilder.String()
	used := EstimateTokens(finalMD)
	if used > maxTokens {
		finalMD = hardTrimToTokenBudget(finalMD, maxTokens)
		used = EstimateTokens(finalMD)
		truncated = true
	}

	return &ContextResult{
		Nodes:           nodes,
		Edges:           edges,
		Citations:       citations,
		Markings:        contextMarkings,
		Markdown:        finalMD,
		UsedTokens:      used,
		MaxTokens:       maxTokens,
		Truncated:       truncated,
		OntologyVersion: ont.Version,
	}, nil
}

func (s *Service) buildContextNode(ctx context.Context, c Caller, ont *spec.CompiledOntology, ot *spec.ObjectType,
	view ObjectView, hop int, includeLogs, includeAttachments bool) ContextNode {

	title := ""
	if ot != nil && ot.TitleProperty != "" {
		if tv := view.Properties[ot.TitleProperty]; tv != nil {
			title = fmt.Sprint(tv)
		}
	}
	propsCopy := make(map[string]any, len(view.Properties))
	for k, v := range view.Properties {
		propsCopy[k] = v
	}
	node := ContextNode{
		Type:       view.Type,
		PK:         view.PK,
		RID:        view.RID,
		Version:    view.Version,
		Hop:        hop,
		Title:      title,
		Markings:   append([]string(nil), view.Markings...),
		Properties: propsCopy,
		Redacted:   append([]string(nil), view.Redacted...),
	}

	redactedSet := map[string]bool{}
	for _, r := range view.Redacted {
		redactedSet[r] = true
	}

	if includeAttachments && s.Attachments != nil && ot != nil {
		for _, pn := range ot.PropertyOrder {
			p := ot.Properties[pn]
			if p == nil || p.Type.Base != spec.TAttachment || redactedSet[pn] {
				continue
			}
			attID, _ := view.Properties[pn].(string)
			if strings.TrimSpace(attID) == "" {
				continue
			}
			rec, _, err := s.GetAttachment(ctx, c, &ont.Version, attID)
			if err != nil || rec == nil {
				continue
			}
			excerpt := ""
			if txt, terr := s.Attachments.ExtractText(ctx, ont.APIName, attID, false); terr == nil && strings.TrimSpace(txt) != "" {
				excerpt = truncateRunes(strings.Join(strings.Fields(txt), " "), MaxAttachmentExcerptRunes)
			}
			node.Attachments = append(node.Attachments, ContextAttachment{
				Property:     pn,
				AttachmentID: rec.AttachmentID,
				Filename:     rec.Filename,
				ContentType:  rec.ContentType,
				SizeBytes:    rec.SizeBytes,
				Markings:     append([]string(nil), rec.Markings...),
				Excerpt:      excerpt,
			})
		}
	}

	if includeLogs && ot != nil {
		var logs []ContextLogEntry
		seenLog := map[string]bool{}
		for _, nav := range ont.NavigationNames(view.Type) {
			n, ok := ont.Navigate(view.Type, nav)
			if !ok {
				continue
			}
			targetOT := ont.ObjectTypes[n.Target]
			if targetOT == nil || targetOT.Virtual == nil || targetOT.Virtual.Kind != spec.VirtualActionLog {
				continue
			}
			page, err := s.Links(ctx, c, &ont.Version, view.Type, view.PK, nav, MaxContextLogsPerObject)
			if err != nil {
				continue
			}
			for _, lv := range page.Data {
				if seenLog[lv.PK] {
					continue
				}
				seenLog[lv.PK] = true
				entry := ContextLogEntry{
					RID:        lv.RID,
					PK:         lv.PK,
					ActionType: strProp(lv.Properties, "actionType"),
					Status:     strProp(lv.Properties, "status"),
					Actor:      strProp(lv.Properties, "actorId"),
					CreatedAt:  strProp(lv.Properties, "startedAt"),
				}
				if entry.CreatedAt == "" {
					entry.CreatedAt = strProp(lv.Properties, "createdAt")
				}
				logs = append(logs, entry)
			}
		}
		sort.Slice(logs, func(i, j int) bool {
			if logs[i].CreatedAt != logs[j].CreatedAt {
				return logs[i].CreatedAt > logs[j].CreatedAt
			}
			return logs[i].PK < logs[j].PK
		})
		if len(logs) > MaxContextLogsPerObject {
			logs = logs[:MaxContextLogsPerObject]
		}
		node.Logs = logs
	}
	return node
}

// fitNodeMarkdown renders node into Markdown and trims optional sections (logs -> excerpts -> extra properties)
// if needed to fit within maxTokens when appended to prefix.
func fitNodeMarkdown(ot *spec.ObjectType, node *ContextNode, prefix string, maxTokens int, mustIncludeHeader bool) (section string, fits bool, trimmed bool) {
	full := renderNodeMarkdown(ot, *node, -1)
	if EstimateTokens(prefix+full) <= maxTokens {
		return full, true, false
	}

	// Step 1: drop virtual logs if present.
	if len(node.Logs) > 0 {
		saved := node.Logs
		node.Logs = nil
		cand := renderNodeMarkdown(ot, *node, -1)
		if EstimateTokens(prefix+cand) <= maxTokens {
			return cand, true, true
		}
		_ = saved
	}

	// Step 2: drop attachment excerpts, then attachments.
	if len(node.Attachments) > 0 {
		for i := range node.Attachments {
			node.Attachments[i].Excerpt = ""
		}
		cand := renderNodeMarkdown(ot, *node, -1)
		if EstimateTokens(prefix+cand) <= maxTokens {
			return cand, true, true
		}
		node.Attachments = nil
		cand = renderNodeMarkdown(ot, *node, -1)
		if EstimateTokens(prefix+cand) <= maxTokens {
			return cand, true, true
		}
	}

	// Step 3: progressively keep fewer properties.
	for keep := 4; keep >= 0; keep -= 2 {
		cand := renderNodeMarkdown(ot, *node, keep)
		if EstimateTokens(prefix+cand) <= maxTokens {
			trimNodeProperties(ot, node, keep)
			return cand, true, true
		}
	}

	if mustIncludeHeader {
		trimNodeProperties(ot, node, 0)
		cand := renderNodeMarkdown(ot, *node, 0)
		return cand, true, true
	}
	return "", false, true
}

func trimNodeProperties(ot *spec.ObjectType, node *ContextNode, maxProps int) {
	order := sortedMapKeys(node.Properties)
	if ot != nil && len(ot.PropertyOrder) > 0 {
		order = ot.PropertyOrder
	}
	kept := map[string]any{}
	count := 0
	for _, k := range order {
		v, ok := node.Properties[k]
		if !ok {
			continue
		}
		if ot != nil && (k == ot.PrimaryKey || k == ot.TitleProperty) {
			kept[k] = v
			continue
		}
		if count < maxProps {
			kept[k] = v
			count++
		}
	}
	node.Properties = kept
}

func renderNodeMarkdown(ot *spec.ObjectType, node ContextNode, maxExtraProps int) string {
	var b strings.Builder
	b.WriteString("\n## ")
	if node.Title != "" && node.Title != node.PK {
		fmt.Fprintf(&b, "%s %s — %s", node.Type, node.PK, node.Title)
	} else {
		fmt.Fprintf(&b, "%s %s", node.Type, node.PK)
	}
	fmt.Fprintf(&b, " [%s] (hop %d)\n", node.RID, node.Hop)

	order := sortedMapKeys(node.Properties)
	if ot != nil && len(ot.PropertyOrder) > 0 {
		order = ot.PropertyOrder
	}
	redactedSet := map[string]bool{}
	for _, r := range node.Redacted {
		redactedSet[r] = true
	}

	extra := 0
	for _, pn := range order {
		if redactedSet[pn] {
			continue
		}
		val, ok := node.Properties[pn]
		if !ok || val == nil {
			continue
		}
		isCore := ot != nil && (pn == ot.PrimaryKey || pn == ot.TitleProperty)
		if !isCore && maxExtraProps >= 0 && extra >= maxExtraProps {
			continue
		}
		if !isCore {
			extra++
		}
		fmt.Fprintf(&b, "- %s: %s\n", pn, formatContextValue(val))
	}
	if len(node.Redacted) > 0 {
		fmt.Fprintf(&b, "- __redacted: %s\n", strings.Join(node.Redacted, ", "))
	}
	for _, att := range node.Attachments {
		fmt.Fprintf(&b, "- attachment[%s]: %s (%s, %d bytes, id=%s)",
			att.Property, att.Filename, att.ContentType, att.SizeBytes, att.AttachmentID)
		if att.Excerpt != "" {
			fmt.Fprintf(&b, " — %q", att.Excerpt)
		}
		b.WriteByte('\n')
	}
	for _, lg := range node.Logs {
		fmt.Fprintf(&b, "- log[%s]: action=%s status=%s actor=%s at=%s\n",
			lg.RID, lg.ActionType, lg.Status, lg.Actor, lg.CreatedAt)
	}
	return b.String()
}

func renderEdgesMarkdown(edges []ContextEdge) string {
	var b strings.Builder
	b.WriteString("\n## Relationships\n")
	for _, e := range edges {
		fmt.Fprintf(&b, "- %s/%s -[%s]-> %s/%s\n", e.From.Type, e.From.PK, e.Link, e.To.Type, e.To.PK)
	}
	return b.String()
}

func filterAndSortEdges(raw []ContextEdge, includedRID map[objstore.ObjectRef]string) []ContextEdge {
	type edgeKey struct{ ft, fp, link, tt, tp string }
	seen := map[edgeKey]bool{}
	out := make([]ContextEdge, 0, len(raw))
	for _, e := range raw {
		fRef := objstore.ObjectRef{Type: e.From.Type, PK: e.From.PK}
		tRef := objstore.ObjectRef{Type: e.To.Type, PK: e.To.PK}
		fRID, okF := includedRID[fRef]
		tRID, okT := includedRID[tRef]
		if !okF || !okT {
			continue
		}
		k := edgeKey{e.From.Type, e.From.PK, e.Link, e.To.Type, e.To.PK}
		if seen[k] {
			continue
		}
		seen[k] = true
		e.From.RID = fRID
		e.To.RID = tRID
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.From.Type != b.From.Type {
			return a.From.Type < b.From.Type
		}
		if a.From.PK != b.From.PK {
			return a.From.PK < b.From.PK
		}
		if a.Link != b.Link {
			return a.Link < b.Link
		}
		if a.To.Type != b.To.Type {
			return a.To.Type < b.To.Type
		}
		return a.To.PK < b.To.PK
	})
	return out
}

func formatContextValue(v any) string {
	switch x := v.(type) {
	case string:
		return truncateRunes(x, 240)
	case map[string]any, []any:
		raw, _ := json.Marshal(x)
		return truncateRunes(string(raw), 240)
	default:
		return fmt.Sprint(x)
	}
}

func strProp(props map[string]any, key string) string {
	if props == nil || props[key] == nil {
		return ""
	}
	return fmt.Sprint(props[key])
}

func sortedMapKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}

func hardTrimToTokenBudget(s string, maxTokens int) string {
	runes := []rune(s)
	lo, hi := 0, len(runes)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		cand := string(runes[:mid]) + "…"
		if EstimateTokens(cand) <= maxTokens {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if lo >= len(runes) {
		return s
	}
	return string(runes[:lo]) + "…"
}
