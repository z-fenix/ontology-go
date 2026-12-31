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

	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/tenant"
)

// IAMEventsChannel is the PostgreSQL LISTEN/NOTIFY channel published by iam-service
// whenever clearances change, a user is disabled, or a JTI/PAT is revoked.
const IAMEventsChannel = "iam_events"

// TenantQuota mirrors iam.OrganizationQuota synchronized into microservice RuntimePolicy.
type TenantQuota struct {
	OrgID              string  `json:"orgId"`
	MaxObjects         int64   `json:"maxObjects"`
	MaxStorageBytes    int64   `json:"maxStorageBytes"`
	MaxAPIQPS          int     `json:"maxApiQps"`
	MaxUsers           int     `json:"maxUsers"`
	MaxDailyLLMCostCny float64 `json:"maxDailyLlmCostCny"`
	WarnThresholdPct   int     `json:"warnThresholdPct"`
}

type orgTokenBucket struct {
	mu       sync.Mutex
	qps      int
	tokens   float64
	lastTick time.Time
}

func (b *orgTokenBucket) allow(now time.Time, qps int) bool {
	if qps <= 0 {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.qps != qps || b.lastTick.IsZero() {
		b.qps = qps
		b.tokens = float64(qps)
		b.lastTick = now
	}
	elapsed := now.Sub(b.lastTick).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * float64(qps)
		if b.tokens > float64(qps) {
			b.tokens = float64(qps)
		}
		b.lastTick = now
	}
	if b.tokens < 1.0 {
		return false
	}
	b.tokens -= 1.0
	return true
}

// PurposePolicyEntry mirrors iam.PurposePolicyEntry synchronized into microservice RuntimePolicy.
type PurposePolicyEntry struct {
	OrgID             string   `json:"orgId"`
	Code              string   `json:"code"`
	Status            string   `json:"status"`
	AllowedOntologies []string `json:"allowedOntologies,omitempty"`
	AllowedMarkings   []string `json:"allowedMarkings,omitempty"`
}

// EmergencySessionRuntime mirrors iam.EmergencySessionRuntime synchronized into microservice RuntimePolicy.
type EmergencySessionRuntime struct {
	SessionID       string    `json:"sessionId"`
	OrgID           string    `json:"orgId"`
	Username        string    `json:"username"`
	GrantedMarkings []string  `json:"grantedMarkings,omitempty"`
	GrantedRoles    []string  `json:"grantedRoles,omitempty"`
	GrantedPurposes []string  `json:"grantedPurposes,omitempty"`
	ExpiresAt       time.Time `json:"expiresAt"`
}

type runtimePolicySnapshot struct {
	GroupClearances         map[string]string                  `json:"groupClearances"` // by "<organization>:<group>", see EffectiveClearance
	UserClearances          map[string]string                  `json:"userClearances"`
	GroupMarkings           map[string][]string                `json:"groupMarkings"`
	UserMarkings            map[string][]string                `json:"userMarkings"`
	UserDeclassifyMarkings  map[string][]string                `json:"userDeclassifyMarkings,omitempty"`
	GroupDeclassifyMarkings map[string][]string                `json:"groupDeclassifyMarkings,omitempty"`
	RoleDeclassifyMarkings  map[string][]string                `json:"roleDeclassifyMarkings,omitempty"`
	PurposeCatalog          map[string]PurposePolicyEntry      `json:"purposeCatalog"`
	GroupPurposes           map[string][]string                `json:"groupPurposes"`
	UserPurposes            map[string][]string                `json:"userPurposes"`
	EmergencySessions       map[string]EmergencySessionRuntime `json:"emergencySessions"`
	DisabledUsers           []string                           `json:"disabledUsers"`
	RevokedJTIs             []string                           `json:"revokedJtis"`
	SuspendedOrgs           []string                           `json:"suspendedOrgs"`
	OrgQuotas               map[string]TenantQuota             `json:"orgQuotas"`
}

type cachedPAT struct {
	Principal Principal
	ExpiresAt time.Time
}

// RuntimePolicy maintains a zero-RTT local cache of dynamic group/user clearances and markings,
// disabled accounts, revoked JTIs, suspended organizations, tenant quotas, and verified PATs
// synchronized via `LISTEN iam_events`.
type RuntimePolicy struct {
	IAMURL       string
	ServiceToken string // credential of platform services for the IAM policy endpoints
	HTTP         *http.Client

	mu                      sync.RWMutex
	groupClearances         map[string]string
	userClearances          map[string]string
	groupMarkings           map[string][]string
	userMarkings            map[string][]string
	markingsSynced          bool
	userDeclassifyMarkings  map[string][]string
	groupDeclassifyMarkings map[string][]string
	roleDeclassifyMarkings  map[string][]string
	declassifySynced        bool
	purposeCatalog          map[string]PurposePolicyEntry
	groupPurposes           map[string][]string
	userPurposes            map[string][]string
	purposesSynced          bool
	emergencySessions       map[string]EmergencySessionRuntime
	emergencySynced         bool
	disabledUsers           map[string]bool
	revokedJTIs             map[string]bool
	suspendedOrgs           map[string]bool
	orgQuotas               map[string]TenantQuota
	orgBuckets              map[string]*orgTokenBucket
	patCache                map[string]cachedPAT
}

// NewRuntimePolicy fetches the initial IAM runtime policy and launches background sync
// (periodic refresh + optional PostgreSQL `LISTEN iam_events` for <1s cluster propagation).
func NewRuntimePolicy(ctx context.Context, iamURL, serviceToken, pgDSN string) *RuntimePolicy {
	rp := &RuntimePolicy{
		IAMURL:                  strings.TrimRight(strings.TrimSpace(iamURL), "/"),
		ServiceToken:            serviceToken,
		HTTP:                    &http.Client{Timeout: 5 * time.Second},
		groupClearances:         map[string]string{},
		userClearances:          map[string]string{},
		groupMarkings:           map[string][]string{},
		userMarkings:            map[string][]string{},
		userDeclassifyMarkings:  map[string][]string{},
		groupDeclassifyMarkings: map[string][]string{},
		roleDeclassifyMarkings:  map[string][]string{},
		purposeCatalog:          map[string]PurposePolicyEntry{},
		groupPurposes:           map[string][]string{},
		userPurposes:            map[string][]string{},
		emergencySessions:       map[string]EmergencySessionRuntime{},
		disabledUsers:           map[string]bool{},
		revokedJTIs:             map[string]bool{},
		suspendedOrgs:           map[string]bool{},
		orgQuotas:               map[string]TenantQuota{},
		orgBuckets:              map[string]*orgTokenBucket{},
		patCache:                map[string]cachedPAT{},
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
	ud := snap.UserDeclassifyMarkings
	if ud == nil {
		ud = map[string][]string{}
	}
	gd := snap.GroupDeclassifyMarkings
	if gd == nil {
		gd = map[string][]string{}
	}
	rd := snap.RoleDeclassifyMarkings
	if rd == nil {
		rd = map[string][]string{}
	}
	susp := make(map[string]bool, len(snap.SuspendedOrgs))
	for _, oid := range snap.SuspendedOrgs {
		susp[oid] = true
	}
	quotas := snap.OrgQuotas
	if quotas == nil {
		quotas = map[string]TenantQuota{}
	}
	pc := snap.PurposeCatalog
	if pc == nil {
		pc = map[string]PurposePolicyEntry{}
	}
	gp := snap.GroupPurposes
	if gp == nil {
		gp = map[string][]string{}
	}
	up := snap.UserPurposes
	if up == nil {
		up = map[string][]string{}
	}
	emg := snap.EmergencySessions
	if emg == nil {
		emg = map[string]EmergencySessionRuntime{}
	}
	rp.mu.Lock()
	rp.groupClearances = gc
	rp.userClearances = uc
	rp.groupMarkings = gm
	rp.userMarkings = um
	rp.markingsSynced = snap.GroupMarkings != nil || snap.UserMarkings != nil
	rp.userDeclassifyMarkings = ud
	rp.groupDeclassifyMarkings = gd
	rp.roleDeclassifyMarkings = rd
	rp.declassifySynced = snap.UserDeclassifyMarkings != nil || snap.GroupDeclassifyMarkings != nil || snap.RoleDeclassifyMarkings != nil
	rp.purposeCatalog = pc
	rp.groupPurposes = gp
	rp.userPurposes = up
	rp.purposesSynced = snap.PurposeCatalog != nil || snap.GroupPurposes != nil || snap.UserPurposes != nil
	rp.emergencySessions = emg
	rp.emergencySynced = snap.EmergencySessions != nil || rp.purposesSynced
	rp.disabledUsers = dis
	rp.revokedJTIs = rev
	rp.suspendedOrgs = susp
	rp.orgQuotas = quotas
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

// EffectiveClearance returns the live sensitivity clearance of userID and its groups in orgID from IAM runtime policy,
// overriding stale JWT claims when live IAM clearance was changed. An iam-service up to 1.2.0 names groups without their
// organization; such a clearance only counts in the default organization.
func (rp *RuntimePolicy) EffectiveClearance(orgID, userID string, groups []string, claimClearance string) string {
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
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	for _, g := range groups {
		gcl, ok := rp.groupClearances[orgID+":"+g]
		if !ok && orgID == tenant.DefaultOrgID {
			gcl = rp.groupClearances[g]
		}
		promote(gcl)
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

// EffectiveDeclassifyMarkings returns the live per-marking DECLASSIFY grants held by userID/groups/roles
// in orgID from IAM runtime policy, falling back to JWT claimDeclassify when not yet published by IAM.
func (rp *RuntimePolicy) EffectiveDeclassifyMarkings(orgID, userID string, groups, roles, claimDeclassify []string) []string {
	if rp == nil {
		return dedupSorted(claimDeclassify)
	}
	rp.mu.RLock()
	defer rp.mu.RUnlock()
	if !rp.declassifySynced {
		return dedupSorted(claimDeclassify)
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	seen := map[string]bool{}
	add := func(list []string) {
		for _, m := range list {
			m = strings.ToUpper(strings.TrimSpace(m))
			if m != "" {
				seen[m] = true
			}
		}
	}
	add(rp.userDeclassifyMarkings[orgID+":"+userID])
	if orgID == tenant.DefaultOrgID {
		add(rp.userDeclassifyMarkings[userID])
	}
	for _, g := range groups {
		add(rp.groupDeclassifyMarkings[orgID+":"+g])
		if orgID == tenant.DefaultOrgID {
			add(rp.groupDeclassifyMarkings[g])
		}
	}
	for _, r := range roles {
		add(rp.roleDeclassifyMarkings[orgID+":"+r])
		if orgID == tenant.DefaultOrgID {
			add(rp.roleDeclassifyMarkings[r])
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

// IsOrgSuspended reports whether orgID is currently SUSPENDED, DISABLED, or OFFBOARDED.
func (rp *RuntimePolicy) IsOrgSuspended(orgID string) bool {
	if rp == nil || orgID == "" {
		return false
	}
	rp.mu.RLock()
	defer rp.mu.RUnlock()
	return rp.suspendedOrgs[orgID]
}

// QuotaForOrg returns the active tenant quota ceiling for orgID, if configured.
func (rp *RuntimePolicy) QuotaForOrg(orgID string) (TenantQuota, bool) {
	if rp == nil || orgID == "" {
		return TenantQuota{}, false
	}
	rp.mu.RLock()
	defer rp.mu.RUnlock()
	q, ok := rp.orgQuotas[orgID]
	return q, ok
}

// AllowOrgQPS enforces the per-organization API QPS token bucket from iam.organization_quota.
func (rp *RuntimePolicy) AllowOrgQPS(orgID string) bool {
	if rp == nil || orgID == "" {
		return true
	}
	rp.mu.RLock()
	q, hasQuota := rp.orgQuotas[orgID]
	bucket := rp.orgBuckets[orgID]
	rp.mu.RUnlock()
	if !hasQuota || q.MaxAPIQPS <= 0 {
		return true
	}
	if bucket == nil {
		rp.mu.Lock()
		if rp.orgBuckets == nil {
			rp.orgBuckets = map[string]*orgTokenBucket{}
		}
		bucket = rp.orgBuckets[orgID]
		if bucket == nil {
			bucket = &orgTokenBucket{}
			rp.orgBuckets[orgID] = bucket
		}
		rp.mu.Unlock()
	}
	return bucket.allow(time.Now(), q.MaxAPIQPS)
}

// CheckQuotaDimension validates a tenant numeric quota dimension and returns 402 TENANT_QUOTA_EXCEEDED on breach.
func (rp *RuntimePolicy) CheckQuotaDimension(orgID, dimension string, current, delta, limit float64) error {
	if limit <= 0 || current+delta <= limit {
		return nil
	}
	metrics.CountTenantQuotaExceeded(orgID, dimension)
	return apperr.New(http.StatusPaymentRequired, "TENANT_QUOTA_EXCEEDED",
		"organization %q exceeded %s quota (%.2f + %.2f > %.2f)", orgID, dimension, current, delta, limit).
		WithDetails(map[string]any{
			"orgId":     orgID,
			"dimension": dimension,
			"current":   current,
			"delta":     delta,
			"limit":     limit,
		})
}

// EmergencySynced reports whether RuntimePolicy has received an emergency-session snapshot from IAM.
func (rp *RuntimePolicy) EmergencySynced() bool {
	if rp == nil {
		return false
	}
	rp.mu.RLock()
	defer rp.mu.RUnlock()
	return rp.emergencySynced
}

// ActiveEmergency returns the caller's active unexpired Break-Glass session, enforcing sub-second expiry locally.
func (rp *RuntimePolicy) ActiveEmergency(orgID, userID string) (EmergencySessionRuntime, bool) {
	if rp == nil || strings.TrimSpace(userID) == "" {
		return EmergencySessionRuntime{}, false
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	now := time.Now().UTC()
	rp.mu.RLock()
	defer rp.mu.RUnlock()
	sess, ok := rp.emergencySessions[orgID+":"+userID]
	if !ok || !sess.ExpiresAt.After(now) {
		return EmergencySessionRuntime{}, false
	}
	return sess, true
}

// VerifyRequestedPurposes intersects requested purpose codes against live IAM purpose grants,
// active purpose catalog entries, and any active unexpired Break-Glass emergency session.
func (rp *RuntimePolicy) VerifyRequestedPurposes(orgID, userID string, groups []string, requested []string) ([]string, map[string][]string) {
	req := dedupSorted(requested)
	if len(req) == 0 {
		return nil, nil
	}
	if rp == nil {
		return req, nil
	}
	if orgID == "" {
		orgID = tenant.DefaultOrgID
	}
	now := time.Now().UTC()
	rp.mu.RLock()
	defer rp.mu.RUnlock()
	if !rp.purposesSynced {
		return req, nil
	}
	granted := map[string]bool{}
	for _, code := range rp.userPurposes[orgID+":"+userID] {
		granted[code] = true
	}
	for _, g := range groups {
		for _, code := range rp.groupPurposes[orgID+":"+g] {
			granted[code] = true
		}
	}
	if emg, ok := rp.emergencySessions[orgID+":"+userID]; ok && emg.ExpiresAt.After(now) {
		for _, code := range emg.GrantedPurposes {
			granted[code] = true
		}
	}
	var verified []string
	var ontMap map[string][]string
	for _, code := range req {
		if !granted[code] {
			continue
		}
		if entry, exists := rp.purposeCatalog[orgID+":"+code]; exists {
			if !strings.EqualFold(entry.Status, "ACTIVE") {
				continue
			}
			if len(entry.AllowedOntologies) > 0 {
				if ontMap == nil {
					ontMap = map[string][]string{}
				}
				ontMap[code] = append([]string(nil), entry.AllowedOntologies...)
			}
		} else {
			// Fail closed if purpose is missing from the synced catalog.
			continue
		}
		verified = append(verified, code)
	}
	sort.Strings(verified)
	return verified, ontMap
}

// SetPurposeAndEmergencyForTest seeds PBAC purpose catalog, grants, and Break-Glass sessions in unit tests.
func (rp *RuntimePolicy) SetPurposeAndEmergencyForTest(
	catalog map[string]PurposePolicyEntry,
	userPurposes, groupPurposes map[string][]string,
	emergencySessions map[string]EmergencySessionRuntime,
) {
	if rp == nil {
		return
	}
	rp.mu.Lock()
	defer rp.mu.Unlock()
	rp.purposeCatalog = catalog
	if rp.purposeCatalog == nil {
		rp.purposeCatalog = map[string]PurposePolicyEntry{}
	}
	rp.userPurposes = userPurposes
	if rp.userPurposes == nil {
		rp.userPurposes = map[string][]string{}
	}
	rp.groupPurposes = groupPurposes
	if rp.groupPurposes == nil {
		rp.groupPurposes = map[string][]string{}
	}
	rp.emergencySessions = emergencySessions
	if rp.emergencySessions == nil {
		rp.emergencySessions = map[string]EmergencySessionRuntime{}
	}
	rp.purposesSynced = true
	rp.emergencySynced = true
}

// SetTenantPolicyForTest seeds suspended organizations and tenant quotas directly in unit tests.
func (rp *RuntimePolicy) SetTenantPolicyForTest(suspendedOrgs []string, quotas map[string]TenantQuota) {
	if rp == nil {
		return
	}
	rp.mu.Lock()
	defer rp.mu.Unlock()
	rp.suspendedOrgs = map[string]bool{}
	for _, oid := range suspendedOrgs {
		rp.suspendedOrgs[oid] = true
	}
	rp.orgQuotas = map[string]TenantQuota{}
	for k, v := range quotas {
		rp.orgQuotas[k] = v
	}
	rp.orgBuckets = map[string]*orgTokenBucket{}
}
