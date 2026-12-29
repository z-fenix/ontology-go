package iam

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/tenant"
)

// FGABridge synchronizes IAM entities (Organizations, tree Groups, Roles, PermissionGrants)
// directly into OpenFGA as the single authorization engine and exposes inspection/debugging APIs.
type FGABridge struct {
	Client       *authz.OpenFGA
	NotifyTuples func(ctx context.Context, payload string)
	MirroredOnts []string // optional ontology names for multi-store group#member mirroring
	HTTP         *http.Client
}

func (b *FGABridge) enabled() bool {
	return b != nil && b.Client != nil && b.Client.APIURL != "" && b.Client.StoreID != ""
}

func (b *FGABridge) httpClient() *http.Client {
	if b.HTTP != nil {
		return b.HTTP
	}
	if b.Client != nil && b.Client.HTTP != nil {
		return b.Client.HTTP
	}
	return &http.Client{Timeout: 5 * time.Second}
}

func (b *FGABridge) notify(ctx context.Context, payload string) {
	if b != nil && b.NotifyTuples != nil {
		b.NotifyTuples(ctx, payload)
	}
}

// WriteTuples writes/deletes tuples in the primary platform OpenFGA store, mirrors any
// `group#member` tuples into multi-store ontology overrides (ONTO_FGA_STORES), and fires NOTIFY fga_tuples.
func (b *FGABridge) WriteTuples(ctx context.Context, writes, deletes []authz.Tuple) error {
	if !b.enabled() {
		return nil
	}
	if len(writes) == 0 && len(deletes) == 0 {
		return nil
	}
	if err := b.Client.WriteTuples(ctx, writes, deletes); err != nil {
		return err
	}
	// Mirror group#member tuples into any ontology-specific OpenFGA stores so domain ReBAC stays in sync.
	if len(b.Client.StoreOverrides) > 0 {
		var mw, md []authz.Tuple
		for _, t := range writes {
			if strings.HasPrefix(t.Object, "group:") && t.Relation == "member" {
				mw = append(mw, t)
			}
		}
		for _, t := range deletes {
			if strings.HasPrefix(t.Object, "group:") && t.Relation == "member" {
				md = append(md, t)
			}
		}
		if len(mw) > 0 || len(md) > 0 {
			for _, ont := range b.ontologyStores() {
				if err := b.Client.WriteTuples(omsclient.WithOntology(ctx, ont), mw, md); err != nil {
					slog.ErrorContext(ctx, "group members not copied to the OpenFGA store of an ontology", "ontology", ont, "err", err)
				}
			}
		}
	}
	b.notify(ctx, "iam_sync")
	return nil
}

// ontologyStores names one ontology for every store besides the primary one.
func (b *FGABridge) ontologyStores() []string {
	seen := map[string]bool{"": true, b.Client.StoreID: true}
	var out []string
	for _, ont := range slices.Sorted(maps.Keys(b.Client.StoreOverrides)) {
		if sid := b.Client.StoreOverrides[ont]; !seen[sid] {
			seen[sid] = true
			out = append(out, ont)
		}
	}
	return out
}

// Check asks OpenFGA whether user has relation on object.
func (b *FGABridge) Check(ctx context.Context, user, relation, object string) (bool, error) {
	if !b.enabled() {
		return false, nil
	}
	return b.Client.Check(ctx, user, relation, object)
}

// ListObjects asks OpenFGA which objects of typ user has relation on.
func (b *FGABridge) ListObjects(ctx context.Context, user, relation, typ string) ([]string, error) {
	if !b.enabled() {
		return nil, nil
	}
	res, err := b.Client.ListObjects(ctx, user, relation, typ)
	if err != nil {
		return nil, err
	}
	return res.IDs, nil
}

// ReadTuples queries OpenFGA POST /stores/{id}/read with optional filter tuple_key.
func (b *FGABridge) ReadTuples(ctx context.Context, filter *authz.Tuple, pageSize int) ([]authz.Tuple, error) {
	if !b.enabled() {
		return nil, nil
	}
	if pageSize <= 0 || pageSize > 200 {
		pageSize = 100
	}
	body := map[string]any{"page_size": pageSize}
	if filter != nil && (filter.User != "" || filter.Relation != "" || filter.Object != "") {
		tk := map[string]string{}
		if filter.User != "" {
			tk["user"] = filter.User
		}
		if filter.Relation != "" {
			tk["relation"] = filter.Relation
		}
		if filter.Object != "" {
			tk["object"] = filter.Object
		}
		body["tuple_key"] = tk
	}
	raw, err := b.doFGA(ctx, http.MethodPost, fmt.Sprintf("/stores/%s/read", b.Client.StoreID), body)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Tuples []struct {
			Key authz.Tuple `json:"key"`
		} `json:"tuples"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	out := make([]authz.Tuple, 0, len(resp.Tuples))
	for _, t := range resp.Tuples {
		out = append(out, t.Key)
	}
	return out, nil
}

// Expand queries OpenFGA POST /stores/{id}/expand to inspect the permission tree for debugging.
func (b *FGABridge) Expand(ctx context.Context, relation, object string) (json.RawMessage, error) {
	if !b.enabled() {
		return json.RawMessage(`{}`), nil
	}
	body := map[string]any{
		"tuple_key": map[string]string{
			"relation": relation,
			"object":   object,
		},
	}
	if b.Client.ModelID != "" {
		body["authorization_model_id"] = b.Client.ModelID
	}
	return b.doFGA(ctx, http.MethodPost, fmt.Sprintf("/stores/%s/expand", b.Client.StoreID), body)
}

// LatestModel returns the active OpenFGA authorization model JSON and ID.
func (b *FGABridge) LatestModel(ctx context.Context) (string, json.RawMessage, error) {
	if !b.enabled() {
		return "", nil, nil
	}
	adm := &authz.Admin{APIURL: b.Client.APIURL, Token: b.Client.Token, HTTP: b.httpClient()}
	return adm.LatestModel(ctx, b.Client.StoreID)
}

func (b *FGABridge) doFGA(ctx context.Context, method, path string, in any) (json.RawMessage, error) {
	var rdr io.Reader
	if in != nil {
		jb, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(jb)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(b.Client.APIURL, "/")+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if b.Client.Token != "" {
		req.Header.Set("Authorization", "Bearer "+b.Client.Token)
	}
	resp, err := b.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("openfga %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(raw)))
	}
	return json.RawMessage(raw), nil
}

// AccountToFGA names an account in OpenFGA. The name is the same for people, services and agents, because usernames are
// unique among all of them and the services that check permissions ask for user:<username> without knowing the kind.
func AccountToFGA(username string) string {
	return authz.AccountName(username)
}

// identityToFGA names whoever signed in: an account, or an application or automation, which have none.
func identityToFGA(ctx context.Context, u *User) string {
	return authz.UserName(tenant.WithOrg(ctx, u.OrgID), u.Username)
}

// SubjectToFGA formats a user/group/role subject into OpenFGA user notation.
func SubjectToFGA(subjectType, subjectKey string) string {
	switch strings.ToLower(subjectType) {
	case "user":
		return AccountToFGA(subjectKey)
	case "group":
		return "group:" + subjectKey + "#member"
	case "role":
		return "role:" + subjectKey + "#assignee"
	default:
		return subjectType + ":" + subjectKey
	}
}

// GrantToTuple converts a PermissionGrant (with resolved subjectKey) to an OpenFGA tuple.
func GrantToTuple(subjectType, subjectKey, objectType, objectID, relation string) authz.Tuple {
	return authz.Tuple{
		User:     SubjectToFGA(subjectType, subjectKey),
		Relation: relation,
		Object:   objectType + ":" + objectID,
	}
}
