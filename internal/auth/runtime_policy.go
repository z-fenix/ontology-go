package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/tenant"
)

// IAMEventsChannel is the PostgreSQL LISTEN/NOTIFY channel published by iam-service
// whenever clearances change, a user is disabled, or a JTI/PAT is revoked.
const IAMEventsChannel = "iam_events"

type runtimePolicySnapshot struct {
	GroupClearances map[string]string   `json:"groupClearances"`
	UserClearances  map[string]string   `json:"userClearances"`
	GroupMarkings   map[string][]string `json:"groupMarkings"`
	UserMarkings    map[string][]string `json:"userMarkings"`
	DisabledUsers   []string            `json:"disabledUsers"`
	RevokedJTIs     []string            `json:"revokedJtis"`
}

type cachedPAT struct {
	Principal Principal
	ExpiresAt time.Time
}

// RuntimePolicy maintains a zero-RTT local cache of dynamic group/user clearances and markings,
// disabled accounts, revoked JTIs, and verified PATs synchronized via `LISTEN iam_events`.
type RuntimePolicy struct {
	IAMURL       string
	ServiceToken string // credential of platform services for the IAM policy endpoints
	HTTP         *http.Client

	mu              sync.RWMutex
	groupClearances map[string]string
	userClearances  map[string]string
	groupMarkings   map[string][]string
	userMarkings    map[string][]string
	markingsSynced  bool
	disabledUsers   map[string]bool
	revokedJTIs     map[string]bool
	patCache        map[string]cachedPAT
}

// NewRuntimePolicy fetches the initial IAM runtime policy and launches background sync
// (periodic refresh + optional PostgreSQL `LISTEN iam_events` for <1s cluster propagation).
func NewRuntimePolicy(ctx context.Context, iamURL, serviceToken, pgDSN string) *RuntimePolicy {
	rp := &RuntimePolicy{
		IAMURL:          strings.TrimRight(strings.TrimSpace(iamURL), "/"),
		ServiceToken:    serviceToken,
		HTTP:            &http.Client{Timeout: 5 * time.Second},
		groupClearances: map[string]string{},
		userClearances:  map[string]string{},
		groupMarkings:   map[string][]string{},
		userMarkings:    map[string][]string{},
		disabledUsers:   map[string]bool{},
		revokedJTIs:     map[string]bool{},
		patCache:        map[string]cachedPAT{},
	}
	if rp.IAMURL == "" {
		return rp
	}
	if err := rp.Refresh(ctx); err != nil {
		slog.Warn("initial IAM runtime-policy fetch failed (will retry)", "iam", rp.IAMURL, "err", err)
	}
	go rp.loopRefresh(ctx)
	if strings.TrimSpace(pgDSN) != "" {
		go rp.loopListen(ctx, pgDSN)
	}
	return rp
}

// Refresh reloads dynamic clearances & active revocations from iam-service.
func (rp *RuntimePolicy) Refresh(ctx context.Context) error {
	if rp == nil || rp.IAMURL == "" {
		return nil
	}
	rctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, rp.IAMURL+"/api/v1/iam/runtime-policy", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+rp.ServiceToken)
	resp, err := rp.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("iam runtime-policy HTTP %d", resp.StatusCode)
	}
	var snap runtimePolicySnapshot
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&snap); err != nil {
		return err
	}
	dis := make(map[string]bool, len(snap.DisabledUsers))
	for _, u := range snap.DisabledUsers {
		dis[u] = true
	}
	rev := make(map[string]bool, len(snap.RevokedJTIs))
	for _, j := range snap.RevokedJTIs {
		rev[j] = true
	}
	gc := snap.GroupClearances
	if gc == nil {
		gc = map[string]string{}
	}
	uc := snap.UserClearances
	if uc == nil {
		uc = map[string]string{}
	}
	gm := snap.GroupMarkings
	if gm == nil {
		gm = map[string][]string{}
	}
	um := snap.UserMarkings
	if um == nil {
		um = map[string][]string{}
	}
	rp.mu.Lock()
	rp.groupClearances = gc
	rp.userClearances = uc
	rp.groupMarkings = gm
	rp.userMarkings = um
	rp.markingsSynced = snap.GroupMarkings != nil || snap.UserMarkings != nil
	rp.disabledUsers = dis
	rp.revokedJTIs = rev
	rp.patCache = map[string]cachedPAT{} // invalidate cached PATs immediately on any IAM event
	rp.mu.Unlock()
	return nil
}

func (rp *RuntimePolicy) loopRefresh(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = rp.Refresh(ctx)
		}
	}
}

func (rp *RuntimePolicy) loopListen(ctx context.Context, pgDSN string) {
	for {
		if ctx.Err() != nil {
			return
		}
		if err := rp.listenOnce(ctx, pgDSN); err != nil && ctx.Err() == nil {
			slog.Warn("iam_events LISTEN disconnected; reconnecting", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func (rp *RuntimePolicy) listenOnce(ctx context.Context, pgDSN string) error {
	conn, err := pgx.Connect(ctx, pgDSN)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "LISTEN "+IAMEventsChannel); err != nil {
		return err
	}
	for {
		if _, err := conn.WaitForNotification(ctx); err != nil {
			return err
		}
		_ = rp.Refresh(ctx)
	}
}

// CheckRevoked returns an error if jti is revoked or user/subject is disabled.
func (rp *RuntimePolicy) CheckRevoked(jti, userID, onBehalfOf string) error {
	if rp == nil {
		return nil
	}
	rp.mu.RLock()
	defer rp.mu.RUnlock()
	if jti != "" && rp.revokedJTIs[jti] {
		return errors.New("token has been revoked")
	}
	if userID != "" && rp.disabledUsers[userID] {
		return errors.New("account is disabled")
	}
	if onBehalfOf != "" && rp.disabledUsers[onBehalfOf] {
		return errors.New("delegating user account is disabled")
	}
	return nil
}

// EffectiveClearance returns the live sensitivity clearance for userID/groups from IAM runtime policy,
// overriding stale JWT claims when live IAM clearance was changed.
func (rp *RuntimePolicy) EffectiveClearance(userID string, groups []string, claimClearance string) string {
	if rp == nil {
		return claimClearance
	}
	rp.mu.RLock()
	defer rp.mu.RUnlock()
	if len(rp.groupClearances) == 0 && len(rp.userClearances) == 0 {
		return claimClearance
	}
	rank := map[string]int{"PUBLIC": 0, "INTERNAL": 1, "CONFIDENTIAL": 2, "RESTRICTED": 3}
	best := "INTERNAL"
	promote := func(lv string) {
		lv = strings.ToUpper(strings.TrimSpace(lv))
		if r, ok := rank[lv]; ok && r > rank[best] {
			best = lv
		}
	}
	if ucl, ok := rp.userClearances[userID]; ok {
		promote(ucl)
	}
	for _, g := range groups {
		if gcl, ok := rp.groupClearances[g]; ok {
			promote(gcl)
		}
	}
	return best
}

// EffectiveMarkings returns the live CBAC markings held by userID/groups in orgID from IAM runtime policy,
// falling back to JWT claimMarkings when markings have not yet been published by IAM.
func (rp *RuntimePolicy) EffectiveMarkings(orgID, userID string, groups []string, claimMarkings []string) []string {
	if rp == nil {
		return dedupSorted(claimMarkings)
	}
	rp.mu.RLock()
	defer rp.mu.RUnlock()
	if !rp.markingsSynced {
		return dedupSorted(claimMarkings)
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	seen := map[string]bool{}
	add := func(list []string) {
		for _, m := range list {
			m = strings.TrimSpace(m)
			if m != "" {
				seen[m] = true
			}
		}
	}
	add(rp.userMarkings[orgID+":"+userID])
	if orgID == tenant.DefaultOrgID {
		add(rp.userMarkings[userID])
	}
	for _, g := range groups {
		add(rp.groupMarkings[orgID+":"+g])
		if orgID == tenant.DefaultOrgID {
			add(rp.groupMarkings[g])
		}
	}
	out := make([]string, 0, len(seen))
	for m := range seen {
		out = append(out, m)
	}
	sort.Strings(out)
	return out
}

func dedupSorted(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out
}

// VerifyPAT validates an `onto_pat_*` Personal Access Token against iam-service with short-lived caching.
func (rp *RuntimePolicy) VerifyPAT(ctx context.Context, rawToken string) (Principal, error) {
	if rp == nil || rp.IAMURL == "" {
		return Principal{}, errors.New("IAM URL not configured for PAT verification")
	}
	now := time.Now()
	rp.mu.RLock()
	if c, ok := rp.patCache[rawToken]; ok && now.Before(c.ExpiresAt) {
		rp.mu.RUnlock()
		return c.Principal, nil
	}
	rp.mu.RUnlock()

	body, _ := json.Marshal(map[string]string{"token": rawToken})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rp.IAMURL+"/api/v1/iam/verify-pat", bytes.NewReader(body))
	if err != nil {
		return Principal{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+rp.ServiceToken)
	resp, err := rp.HTTP.Do(req)
	if err != nil {
		return Principal{}, fmt.Errorf("PAT verification failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Principal{}, errors.New("invalid or revoked personal access token")
	}
	var out struct {
		Active    bool     `json:"active"`
		Username  string   `json:"username"`
		OrgID     string   `json:"orgId"`
		Kind      string   `json:"kind"`
		Groups    []string `json:"groups"`
		Roles     []string `json:"roles"`
		Clearance string   `json:"clearance"`
		Markings  []string `json:"markings"`
		Claims    Claims   `json:"claims"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil || !out.Active {
		return Principal{}, errors.New("invalid personal access token")
	}
	kind := out.Kind
	if kind == "" {
		kind = KindUser
	}
	orgID := out.OrgID
	if orgID == "" {
		orgID = out.Claims.String("org_id")
	}
	if orgID == "" {
		orgID = out.Claims.String("org")
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	roles := out.Roles
	if len(roles) == 0 {
		roles = out.Claims.Strings("roles")
	}
	markings := out.Markings
	if len(markings) == 0 {
		markings = out.Claims.Strings("markings")
	}
	attrs, _ := out.Claims["attributes"].(map[string]any)
	p := Principal{
		ID:         out.Username,
		Kind:       kind,
		OrgID:      orgID,
		Groups:     out.Groups,
		Roles:      roles,
		Scopes:     scopes(out.Claims),
		Clearance:  out.Clearance,
		Markings:   dedupSorted(markings),
		Email:      out.Claims.String("email"),
		Department: out.Claims.String("department"),
		Attributes: attrs,
	}
	rp.mu.Lock()
	rp.patCache[rawToken] = cachedPAT{Principal: p, ExpiresAt: now.Add(15 * time.Second)}
	rp.mu.Unlock()
	return p, nil
}
