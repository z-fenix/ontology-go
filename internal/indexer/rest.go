package indexer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/spec"
)

const (
	defaultRESTMaxPages = 100
	defaultRESTPageSize = 100
	maxRESTResponseSize = 16 << 20 // 16 MiB per page
)

var reLinkNext = regexp.MustCompile(`<([^>]+)>\s*;\s*[^,]*rel\s*=\s*"?next"?`)

// FetchRESTPages retrieves all paginated JSON records from an HTTP REST endpoint, supporting
// cursor, page, offset, and RFC 8288 Link header pagination modes with safety maxPages caps.
func FetchRESTPages(
	ctx context.Context,
	client *http.Client,
	base connector.BaseURL,
	endpoint string,
	authHeader string,
	headers map[string]string,
	pag *spec.ConnectorPagination,
	extraQuery url.Values,
	itemsPath string,
) ([]map[string]any, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	mode := "none"
	pageSize := defaultRESTPageSize
	maxPages := defaultRESTMaxPages
	pageParam := "page"
	pageSizeParam := "pageSize"
	cursorParam := "cursor"
	cursorPath := "nextCursor"
	offsetParam := "offset"
	if pag != nil {
		if m := strings.TrimSpace(pag.Mode); m != "" {
			mode = m
		}
		if pag.PageSize > 0 {
			pageSize = pag.PageSize
		}
		if pag.MaxPages > 0 {
			maxPages = pag.MaxPages
		}
		if pag.PageParam != "" {
			pageParam = pag.PageParam
		}
		if pag.PageSizeParam != "" {
			pageSizeParam = pag.PageSizeParam
		}
		if pag.CursorParam != "" {
			cursorParam = pag.CursorParam
		}
		if pag.CursorPath != "" {
			cursorPath = pag.CursorPath
		}
		if pag.OffsetParam != "" {
			offsetParam = pag.OffsetParam
		}
	}
	if mode == "none" {
		maxPages = 1
	}

	var all []map[string]any
	nextCursor := ""
	nextLinkURL := ""
	offset := 0

	for page := 1; page <= maxPages; page++ {
		var reqURL *url.URL
		var err error
		if nextLinkURL != "" {
			reqURL, err = url.Parse(nextLinkURL)
			if err != nil {
				return nil, fmt.Errorf("invalid Link rel=next URL: %w", err)
			}
		} else {
			reqURL, err = base.Join(endpoint)
			if err != nil {
				return nil, err
			}
			qp := reqURL.Query()
			for k, vals := range extraQuery {
				for _, v := range vals {
					qp.Set(k, v)
				}
			}
			switch mode {
			case "cursor":
				if pageSize > 0 && pag != nil && (pag.PageSize > 0 || pag.PageSizeParam != "") {
					qp.Set(pageSizeParam, strconv.Itoa(pageSize))
				}
				if nextCursor != "" {
					qp.Set(cursorParam, nextCursor)
				}
			case "page":
				qp.Set(pageParam, strconv.Itoa(page))
				qp.Set(pageSizeParam, strconv.Itoa(pageSize))
			case "offset":
				qp.Set(offsetParam, strconv.Itoa(offset))
				qp.Set(pageSizeParam, strconv.Itoa(pageSize))
			}
			reqURL.RawQuery = qp.Encode()
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL.String(), nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}

		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxRESTResponseSize))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("rest endpoint returned HTTP %d", resp.StatusCode)
		}

		var decoded any
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if err := dec.Decode(&decoded); err != nil {
			return nil, fmt.Errorf("decode rest JSON response: %w", err)
		}
		items, err := extractJSONArray(decoded, itemsPath)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				all = append(all, m)
			}
		}

		switch mode {
		case "none":
			return all, nil
		case "cursor":
			cVal := extractJSONPathString(decoded, cursorPath)
			if cVal == "" || cVal == nextCursor || len(items) == 0 {
				return all, nil
			}
			nextCursor = cVal
		case "page":
			if len(items) == 0 || len(items) < pageSize {
				return all, nil
			}
		case "offset":
			if len(items) == 0 || len(items) < pageSize {
				return all, nil
			}
			offset += len(items)
		case "linkHeader":
			m := reLinkNext.FindStringSubmatch(resp.Header.Get("Link"))
			if len(m) < 2 || strings.TrimSpace(m[1]) == "" {
				return all, nil
			}
			nextLinkURL = strings.TrimSpace(m[1])
		default:
			return all, nil
		}
	}
	return all, nil
}

func extractJSONArray(decoded any, path string) ([]any, error) {
	if path == "" {
		switch x := decoded.(type) {
		case []any:
			return x, nil
		case map[string]any:
			for _, k := range []string{"data", "items", "records", "results"} {
				if arr, ok := x[k].([]any); ok {
					return arr, nil
				}
			}
		}
		return nil, errors.New("REST response is not a JSON array (specify datasource.itemsPath)")
	}
	cur := decoded
	for _, seg := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("itemsPath %q missing segment %q", path, seg)
		}
		cur = m[seg]
	}
	arr, ok := cur.([]any)
	if !ok {
		return nil, fmt.Errorf("itemsPath %q did not resolve to a JSON array", path)
	}
	return arr, nil
}

func extractJSONPathString(decoded any, path string) string {
	if path == "" {
		return ""
	}
	cur := decoded
	for _, seg := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = m[seg]
	}
	if cur == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(cur))
}

// RESTSource reads paginated REST JSON endpoints (with OAuth2 Client Credentials or static Bearer auth)
// into materialized Ontology object tables via RowSource.
type RESTSource struct {
	ConnectorName string
	Connector     spec.Connector
	Addresses     connector.Addresses
	HTTPClient    *http.Client
}

func (s *RESTSource) loadPlanRows(ctx context.Context, p *sourcePlan) ([]objstore.SourceRow, error) {
	base, err := s.Addresses.BaseURL(ctx, s.ConnectorName, s.Connector)
	if err != nil {
		return nil, err
	}
	authHdr, err := s.Addresses.Authorization(ctx, s.Connector)
	if err != nil {
		return nil, err
	}
	endpoint := p.ds.Endpoint
	if endpoint == "" {
		endpoint = p.table
	}
	cli := s.HTTPClient
	if cli == nil {
		cli = &http.Client{Timeout: 30 * time.Second}
	}
	cli, err = s.Addresses.HTTPClientWithTLS(ctx, s.Connector, cli)
	if err != nil {
		return nil, err
	}

	recs, err := FetchRESTPages(ctx, cli, base, endpoint, authHdr, s.Connector.Headers, s.Connector.Pagination, nil, p.ds.ItemsPath)
	if err != nil {
		return nil, err
	}
	byPK := make(map[string]objstore.SourceRow, len(recs))
	for _, rec := range recs {
		ts := time.Now().UTC()
		if p.tsCol != "" && rec[p.tsCol] != nil {
			tv, err := normalize(spec.TTimestamp, rec[p.tsCol])
			if err != nil {
				return nil, fmt.Errorf("rest column %s: %w", p.tsCol, err)
			}
			ts = tv.(time.Time)
		}
		sr, err := rowFromColumns(p, rec, ts)
		if err != nil {
			return nil, err
		}
		if prev, exists := byPK[sr.PK]; !exists || !sr.TS.Before(prev.TS) {
			byPK[sr.PK] = sr
		}
	}
	out := make([]objstore.SourceRow, 0, len(byPK))
	for _, sr := range byPK {
		out = append(out, sr)
	}
	return out, nil
}

// ReadChanges fetches paginated REST records newer than (afterTS, afterPK) sorted by (TS, PK).
func (s *RESTSource) ReadChanges(ctx context.Context, p *sourcePlan, afterTS *time.Time, afterPK string, limit int) ([]objstore.SourceRow, error) {
	rows, err := s.loadPlanRows(ctx, p)
	if err != nil {
		return nil, err
	}
	var filtered []objstore.SourceRow
	for _, r := range rows {
		if afterTS != nil {
			if r.TS.Before(*afterTS) || (r.TS.Equal(*afterTS) && r.PK <= afterPK) {
				continue
			}
		}
		filtered = append(filtered, r)
	}
	sort.Slice(filtered, func(i, j int) bool {
		if !filtered[i].TS.Equal(filtered[j].TS) {
			return filtered[i].TS.Before(filtered[j].TS)
		}
		return filtered[i].PK < filtered[j].PK
	})
	if limit > 0 && len(filtered) > limit {
		filtered = filtered[:limit]
	}
	return filtered, nil
}

// ReadPage fetches paginated REST records ordered by PK after afterPK.
func (s *RESTSource) ReadPage(ctx context.Context, p *sourcePlan, afterPK string, limit int) ([]objstore.SourceRow, error) {
	rows, err := s.loadPlanRows(ctx, p)
	if err != nil {
		return nil, err
	}
	var filtered []objstore.SourceRow
	for _, r := range rows {
		if r.PK > afterPK {
			filtered = append(filtered, r)
		}
	}
	sort.Slice(filtered, func(i, j int) bool { return filtered[i].PK < filtered[j].PK })
	if limit > 0 && len(filtered) > limit {
		filtered = filtered[:limit]
	}
	return filtered, nil
}

// ReadLinks reads join-table links from a paginated REST JSON endpoint.
func (s *RESTSource) ReadLinks(ctx context.Context, p *linkPlan) ([]objstore.LinkRow, error) {
	base, err := s.Addresses.BaseURL(ctx, s.ConnectorName, s.Connector)
	if err != nil {
		return nil, err
	}
	authHdr, err := s.Addresses.Authorization(ctx, s.Connector)
	if err != nil {
		return nil, err
	}
	cli := s.HTTPClient
	if cli == nil {
		cli = &http.Client{Timeout: 30 * time.Second}
	}
	cli, err = s.Addresses.HTTPClientWithTLS(ctx, s.Connector, cli)
	if err != nil {
		return nil, err
	}
	recs, err := FetchRESTPages(ctx, cli, base, p.Table, authHdr, s.Connector.Headers, s.Connector.Pagination, nil, "")
	if err != nil {
		return nil, err
	}
	var out []objstore.LinkRow
	for _, rec := range recs {
		f, t := rec[p.FromColumn], rec[p.ToColumn]
		if f == nil || t == nil {
			continue
		}
		vals := make([]any, len(p.columns))
		for i, c := range p.columns {
			vals[i] = rec[c.col]
		}
		r, err := p.row(fmt.Sprint(f), fmt.Sprint(t), vals)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}
