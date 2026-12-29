package iam

import (
	"context"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/acme/ontology/internal/audit"
	ontocrypto "github.com/acme/ontology/internal/crypto"
)

// MemStore is a thread-safe in-memory Store for unit tests.
type MemStore struct {
	mu             sync.RWMutex
	orgs           map[string]Organization
	groups         map[string]Group
	users          map[string]User
	userGroups     map[string][]string
	roles          map[string]Role
	roleAssigns    []RoleAssignment
	grants         map[string]PermissionGrant
	markings       map[string]Marking
	markingAssigns []MarkingAssignment
	apps           map[string]Application
	keys           map[string]SigningKey
	authCodes      map[string]AuthCode
	deviceCodes    map[string]DeviceCode
	fedStates      map[string]FederationState
	sessions       map[string]Session
	pats           map[string]PersonalAccessToken
	revoked        map[string]RevokedToken
	idps           map[string]IdentityProvider
	identities     map[string]UserIdentity
	scimTokens     map[string]SCIMToken
	samlConsumed   map[string]time.Time
	orgQuotas      map[string]OrganizationQuota
	orgReceipts    []OrganizationLifecycleReceipt
	audits         []AuditLog
	auditSeq       int64
	Notifications  []struct{ Channel, Payload string }
}

// NewMemStore creates an empty in-memory Store.
func NewMemStore() *MemStore {
	return &MemStore{
		orgs:         map[string]Organization{},
		groups:       map[string]Group{},
		users:        map[string]User{},
		userGroups:   map[string][]string{},
		roles:        map[string]Role{},
		grants:       map[string]PermissionGrant{},
		markings:     map[string]Marking{},
		apps:         map[string]Application{},
		keys:         map[string]SigningKey{},
		authCodes:    map[string]AuthCode{},
		deviceCodes:  map[string]DeviceCode{},
		fedStates:    map[string]FederationState{},
		sessions:     map[string]Session{},
		pats:         map[string]PersonalAccessToken{},
		revoked:      map[string]RevokedToken{},
		idps:         map[string]IdentityProvider{},
		identities:   map[string]UserIdentity{},
		scimTokens:   map[string]SCIMToken{},
		samlConsumed: map[string]time.Time{},
		orgQuotas:    map[string]OrganizationQuota{},
	}
}

func (m *MemStore) Notify(_ context.Context, ch, payload string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Notifications = append(m.Notifications, struct{ Channel, Payload string }{ch, payload})
	return nil
}

func (m *MemStore) ListOrganizations(_ context.Context) ([]Organization, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Organization, 0, len(m.orgs))
	for _, o := range m.orgs {
		out = append(out, o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *MemStore) GetOrganization(_ context.Context, id string) (*Organization, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if o, ok := m.orgs[id]; ok {
		return &o, nil
	}
	for _, o := range m.orgs {
		if o.Name == id {
			c := o
			return &c, nil
		}
	}
	return nil, ErrNotFound
}

// stored returns a copy of the row with the ID, or nil.
func stored[T any](rows map[string]T, id string) *T {
	if row, ok := rows[id]; ok {
		return &row
	}
	return nil
}

func (m *MemStore) UpsertOrganization(_ context.Context, o *Organization) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := checkOrganization(o, stored(m.orgs, o.ID)); err != nil {
		return err
	}
	now := time.Now().UTC()
	c := *o
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	c.UpdatedAt = now
	if c.AccessTokenTTLS <= 0 {
		c.AccessTokenTTLS = 900
	}
	if c.RefreshTokenTTLS <= 0 {
		c.RefreshTokenTTLS = 604800
	}
	m.orgs[c.ID] = c
	return nil
}

func (m *MemStore) DeleteOrganization(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.orgs[id]; !ok {
		return ErrNotFound
	}
	m.eraseOrganizationData(id)
	delete(m.orgs, id)
	return nil
}

// deleteAssigned deletes the roles, grants and markings given to a user, group or role.
func (m *MemStore) deleteAssigned(subjectType, id string) {
	m.roleAssigns = slices.DeleteFunc(m.roleAssigns, func(a RoleAssignment) bool {
		return a.SubjectType == subjectType && a.SubjectID == id || subjectType == "role" && a.RoleID == id
	})
	maps.DeleteFunc(m.grants, func(_ string, g PermissionGrant) bool { return g.SubjectType == subjectType && g.SubjectID == id })
	m.markingAssigns = slices.DeleteFunc(m.markingAssigns, func(a MarkingAssignment) bool { return a.SubjectType == subjectType && a.SubjectID == id })
}

func (m *MemStore) ListGroups(_ context.Context, orgID string) ([]Group, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	counts := map[string]int{}
	for _, gids := range m.userGroups {
		for _, gid := range gids {
			counts[gid]++
		}
	}
	var out []Group
	for _, g := range m.groups {
		if orgID != "" && g.OrgID != orgID {
			continue
		}
		g.MemberCount = counts[g.ID]
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

func (m *MemStore) GetGroup(_ context.Context, id string) (*Group, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	g, ok := m.groups[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &g, nil
}

func (m *MemStore) GetGroupByName(_ context.Context, orgID, name string) (*Group, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, g := range m.groups {
		if g.OrgID == orgID && g.Name == name {
			c := g
			return &c, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemStore) UpsertGroup(_ context.Context, g *Group) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := checkGroup(g, stored(m.groups, g.ID)); err != nil {
		return err
	}
	now := time.Now().UTC()
	c := *g
	if c.Clearance == "" {
		c.Clearance = ClearanceInternal
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	c.UpdatedAt = now
	m.groups[c.ID] = c
	return nil
}

func (m *MemStore) DeleteGroup(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.groups[id]; !ok {
		return ErrNotFound
	}
	delete(m.groups, id)
	m.deleteAssigned("group", id)
	for uid, gids := range m.userGroups {
		var kept []string
		for _, gid := range gids {
			if gid != id {
				kept = append(kept, gid)
			}
		}
		m.userGroups[uid] = kept
	}
	return nil
}

func (m *MemStore) GetGroupByExternalID(_ context.Context, orgID, externalID string) (*Group, error) {
	if strings.TrimSpace(externalID) == "" {
		return nil, ErrNotFound
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, g := range m.groups {
		if g.OrgID == orgID && g.ExternalID == externalID {
			cp := g
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemStore) ListGroupMembers(_ context.Context, groupID string) ([]User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []User
	for uid, gids := range m.userGroups {
		for _, gid := range gids {
			if gid == groupID {
				if u, ok := m.users[uid]; ok {
					out = append(out, u)
				}
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out, nil
}

func (m *MemStore) SetGroupMembers(_ context.Context, groupID string, userIDs []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	wanted := map[string]bool{}
	for _, uid := range userIDs {
		uid = strings.TrimSpace(uid)
		if uid != "" {
			wanted[uid] = true
		}
	}
	for uid, gids := range m.userGroups {
		var kept []string
		for _, gid := range gids {
			if gid != groupID {
				kept = append(kept, gid)
			}
		}
		m.userGroups[uid] = kept
	}
	for uid := range wanted {
		m.userGroups[uid] = append(m.userGroups[uid], groupID)
	}
	return nil
}

func (m *MemStore) GetUserByExternalID(_ context.Context, orgID, externalID string) (*User, error) {
	if strings.TrimSpace(externalID) == "" {
		return nil, ErrNotFound
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, u := range m.users {
		if u.OrgID == orgID && u.ExternalID == externalID {
			cp := u
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemStore) ListUsers(_ context.Context, orgID string) ([]User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []User
	for _, u := range m.users {
		if orgID != "" && u.OrgID != orgID {
			continue
		}
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Username < out[j].Username })
	return out, nil
}

func (m *MemStore) GetUser(_ context.Context, id string) (*User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &u, nil
}

func (m *MemStore) GetUserByUsername(_ context.Context, username string) (*User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, u := range m.users {
		if u.Username == username || (u.Email != "" && strings.EqualFold(u.Email, username)) {
			c := u
			return &c, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemStore) UpsertUser(_ context.Context, u *User) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := checkUser(u, stored(m.users, u.ID)); err != nil {
		return err
	}
	now := time.Now().UTC()
	c := *u
	if c.Kind == "" {
		c.Kind = "USER"
	}
	if c.Status == "" {
		c.Status = UserStatusActive
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	c.UpdatedAt = now
	m.users[c.ID] = c
	return nil
}

func (m *MemStore) DeleteUser(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[id]; !ok {
		return ErrNotFound
	}
	delete(m.users, id)
	delete(m.userGroups, id)
	m.deleteAssigned("user", id)
	return nil
}

func (m *MemStore) SetUserGroups(_ context.Context, userID string, groupIDs []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]string, len(groupIDs))
	copy(cp, groupIDs)
	m.userGroups[userID] = cp
	return nil
}

func (m *MemStore) GetUserGroups(_ context.Context, userID string) ([]Group, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Group
	for _, gid := range m.userGroups[userID] {
		if g, ok := m.groups[gid]; ok {
			out = append(out, g)
		}
	}
	return out, nil
}

func (m *MemStore) ListAllUserGroups(_ context.Context) (map[string][]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string][]string, len(m.userGroups))
	for k, v := range m.userGroups {
		cp := make([]string, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out, nil
}

func (m *MemStore) ListRoles(_ context.Context, orgID string) ([]Role, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Role
	for _, r := range m.roles {
		if orgID != "" && r.OrgID != orgID {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *MemStore) GetRole(_ context.Context, id string) (*Role, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.roles[id]
	if !ok {
		return nil, ErrNotFound
	}
	return &r, nil
}

func (m *MemStore) UpsertRole(_ context.Context, r *Role) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := checkRole(r, stored(m.roles, r.ID)); err != nil {
		return err
	}
	now := time.Now().UTC()
	c := *r
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	c.UpdatedAt = now
	m.roles[c.ID] = c
	return nil
}

func (m *MemStore) DeleteRole(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.roles[id]
	if !ok || r.SystemBuiltin {
		return ErrNotFound
	}
	delete(m.roles, id)
	m.deleteAssigned("role", id)
	return nil
}

func (m *MemStore) ListRoleAssignments(_ context.Context, roleID string) ([]RoleAssignment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []RoleAssignment
	for _, a := range m.roleAssigns {
		if roleID != "" && a.RoleID != roleID {
			continue
		}
		if r, ok := m.roles[a.RoleID]; ok {
			a.RoleName = r.Name
		}
		out = append(out, a)
	}
	return out, nil
}

func (m *MemStore) AddRoleAssignment(_ context.Context, a RoleAssignment) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, cur := range m.roleAssigns {
		if cur.RoleID == a.RoleID && cur.SubjectType == a.SubjectType && cur.SubjectID == a.SubjectID {
			return nil
		}
	}
	a.CreatedAt = time.Now().UTC()
	m.roleAssigns = append(m.roleAssigns, a)
	return nil
}

func (m *MemStore) RemoveRoleAssignment(_ context.Context, roleID, subjectType, subjectID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.roleAssigns[:0]
	for _, a := range m.roleAssigns {
		if a.RoleID == roleID && a.SubjectType == subjectType && a.SubjectID == subjectID {
			continue
		}
		out = append(out, a)
	}
	m.roleAssigns = out
	return nil
}

func (m *MemStore) ListRolesForUser(_ context.Context, userID string, groupIDs []string) ([]Role, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	gset := map[string]bool{}
	for _, g := range groupIDs {
		gset[g] = true
	}
	seen := map[string]bool{}
	var out []Role
	for _, a := range m.roleAssigns {
		match := (a.SubjectType == "user" && a.SubjectID == userID) || (a.SubjectType == "group" && gset[a.SubjectID])
		if match && !seen[a.RoleID] {
			if r, ok := m.roles[a.RoleID]; ok {
				seen[a.RoleID] = true
				out = append(out, r)
			}
		}
	}
	return out, nil
}

func (m *MemStore) ListPermissionGrants(_ context.Context, orgID string) ([]PermissionGrant, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []PermissionGrant
	for _, g := range m.grants {
		if orgID != "" && g.OrgID != orgID {
			continue
		}
		out = append(out, g)
	}
	return out, nil
}

func (m *MemStore) CreatePermissionGrant(_ context.Context, g *PermissionGrant) error {
	if err := checkGrant(g); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, cur := range m.grants {
		if cur.SubjectType == g.SubjectType && cur.SubjectID == g.SubjectID &&
			cur.ObjectType == g.ObjectType && cur.ObjectID == g.ObjectID && cur.Relation == g.Relation {
			return nil
		}
	}
	c := *g
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	m.grants[c.ID] = c
	return nil
}

func (m *MemStore) DeletePermissionGrant(_ context.Context, id string) (*PermissionGrant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.grants[id]
	if !ok {
		return nil, ErrNotFound
	}
	delete(m.grants, id)
	return &g, nil
}

func (m *MemStore) ListApplications(_ context.Context, orgID string) ([]Application, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Application
	for _, a := range m.apps {
		if orgID != "" && a.OrgID != orgID {
			continue
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ClientID < out[j].ClientID })
	return out, nil
}

func (m *MemStore) GetApplication(_ context.Context, clientID string) (*Application, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	a, ok := m.apps[clientID]
	if !ok {
		return nil, ErrNotFound
	}
	return &a, nil
}

func (m *MemStore) UpsertApplication(_ context.Context, a *Application) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := checkApplication(a, stored(m.apps, a.ClientID)); err != nil {
		return err
	}
	now := time.Now().UTC()
	c := *a
	if c.AccessTokenTTLS <= 0 {
		c.AccessTokenTTLS = 900
	}
	if c.RefreshTokenTTLS <= 0 {
		c.RefreshTokenTTLS = 604800
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	c.UpdatedAt = now
	m.apps[c.ClientID] = c
	return nil
}

func (m *MemStore) DeleteApplication(_ context.Context, clientID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.apps[clientID]; !ok {
		return ErrNotFound
	}
	delete(m.apps, clientID)
	return nil
}

func (m *MemStore) ListSigningKeys(_ context.Context) ([]SigningKey, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]SigningKey, 0, len(m.keys))
	for _, sk := range m.keys {
		out = append(out, sk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemStore) CreateSigningKey(_ context.Context, sk *SigningKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keys[sk.KID] = *sk
	return nil
}

func (m *MemStore) UpdateSigningKeyStatus(_ context.Context, kid, status string, rotatedAt *time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	sk, ok := m.keys[kid]
	if !ok {
		return ErrNotFound
	}
	sk.Status = status
	sk.RotatedAt = rotatedAt
	m.keys[kid] = sk
	return nil
}

func (m *MemStore) CreateAuthCode(_ context.Context, ac *AuthCode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *ac
	c.CreatedAt = time.Now().UTC()
	m.authCodes[c.Code] = c
	return nil
}

func (m *MemStore) ConsumeAuthCode(_ context.Context, code string) (*AuthCode, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ac, ok := m.authCodes[code]
	if !ok || ac.UsedAt != nil || time.Now().After(ac.ExpiresAt) {
		return nil, ErrNotFound
	}
	now := time.Now().UTC()
	ac.UsedAt = &now
	m.authCodes[code] = ac
	return &ac, nil
}

func (m *MemStore) CreateFederationState(_ context.Context, st *FederationState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fedStates[st.State] = *st
	return nil
}

func (m *MemStore) ConsumeFederationState(_ context.Context, state string) (*FederationState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.fedStates[state]
	delete(m.fedStates, state)
	if !ok || time.Now().After(st.ExpiresAt) {
		return nil, ErrNotFound
	}
	return &st, nil
}

func (m *MemStore) CreateDeviceCode(_ context.Context, dc *DeviceCode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *dc
	c.CreatedAt = time.Now().UTC()
	m.deviceCodes[c.DeviceCode] = c
	return nil
}

func (m *MemStore) GetDeviceCode(_ context.Context, deviceCode string) (*DeviceCode, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	dc, ok := m.deviceCodes[deviceCode]
	if !ok {
		return nil, ErrNotFound
	}
	return &dc, nil
}

func (m *MemStore) GetDeviceCodeByUserCode(_ context.Context, userCode string) (*DeviceCode, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, dc := range m.deviceCodes {
		if strings.EqualFold(dc.UserCode, strings.TrimSpace(userCode)) {
			c := dc
			return &c, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemStore) UpdateDeviceCode(_ context.Context, dc *DeviceCode) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.deviceCodes[dc.DeviceCode]; !ok {
		return ErrNotFound
	}
	m.deviceCodes[dc.DeviceCode] = *dc
	return nil
}

func (m *MemStore) CreateSession(_ context.Context, s *Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *s
	now := time.Now().UTC()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	c.LastSeenAt = now
	if u, ok := m.users[c.UserID]; ok {
		c.Username = u.Username
	}
	m.sessions[c.ID] = c
	return nil
}

func (m *MemStore) GetSession(_ context.Context, id string) (*Session, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.sessions[id]
	if !ok {
		return nil, ErrNotFound
	}
	if u, ok := m.users[s.UserID]; ok {
		s.Username = u.Username
	}
	return &s, nil
}

func (m *MemStore) GetSessionByRefreshHash(_ context.Context, hash string) (*Session, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, s := range m.sessions {
		if s.RefreshTokenHash == hash {
			c := s
			if u, ok := m.users[c.UserID]; ok {
				c.Username = u.Username
			}
			return &c, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemStore) ListSessions(_ context.Context, userID string, activeOnly bool) ([]Session, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now := time.Now().UTC()
	var out []Session
	for _, s := range m.sessions {
		if userID != "" && s.UserID != userID {
			continue
		}
		if activeOnly && (s.RevokedAt != nil || now.After(s.ExpiresAt)) {
			continue
		}
		if u, ok := m.users[s.UserID]; ok {
			s.Username = u.Username
		}
		out = append(out, s)
	}
	return out, nil
}

func (m *MemStore) UpdateSessionRefresh(_ context.Context, id, newRefreshHash string, expiresAt time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok {
		return ErrNotFound
	}
	s.RefreshTokenHash = newRefreshHash
	s.ExpiresAt = expiresAt
	s.LastSeenAt = time.Now().UTC()
	m.sessions[id] = s
	return nil
}

func (m *MemStore) RevokeSession(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[id]; ok {
		now := time.Now().UTC()
		s.RevokedAt = &now
		m.sessions[id] = s
	}
	return nil
}

func (m *MemStore) RevokeSessionFamily(_ context.Context, familyID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for id, s := range m.sessions {
		if s.TokenFamilyID == familyID && s.RevokedAt == nil {
			s.RevokedAt = &now
			m.sessions[id] = s
		}
	}
	return nil
}

func (m *MemStore) RevokeAllUserSessions(_ context.Context, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for id, s := range m.sessions {
		if s.UserID == userID && s.RevokedAt == nil {
			s.RevokedAt = &now
			m.sessions[id] = s
		}
	}
	return nil
}

func (m *MemStore) CreatePAT(_ context.Context, p *PersonalAccessToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *p
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	if u, ok := m.users[c.UserID]; ok {
		c.Username = u.Username
	}
	m.pats[c.ID] = c
	return nil
}

func (m *MemStore) ListPATs(_ context.Context, userID string) ([]PersonalAccessToken, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []PersonalAccessToken
	for _, p := range m.pats {
		if userID != "" && p.UserID != userID {
			continue
		}
		if u, ok := m.users[p.UserID]; ok {
			p.Username = u.Username
		}
		out = append(out, p)
	}
	return out, nil
}

func (m *MemStore) GetPATByHash(_ context.Context, hash string) (*PersonalAccessToken, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, p := range m.pats {
		if p.TokenHash == hash {
			c := p
			if u, ok := m.users[c.UserID]; ok {
				c.Username = u.Username
			}
			return &c, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemStore) TouchPAT(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p, ok := m.pats[id]; ok {
		now := time.Now().UTC()
		p.LastUsedAt = &now
		m.pats[id] = p
	}
	return nil
}

func (m *MemStore) RevokePAT(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.pats[id]
	if !ok {
		return ErrNotFound
	}
	now := time.Now().UTC()
	p.RevokedAt = &now
	m.pats[id] = p
	return nil
}

func (m *MemStore) AddRevokedToken(_ context.Context, rt RevokedToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rt.RevokedAt.IsZero() {
		rt.RevokedAt = time.Now().UTC()
	}
	m.revoked[rt.JTI] = rt
	return nil
}

func (m *MemStore) ListActiveRevokedTokens(_ context.Context) ([]RevokedToken, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now := time.Now().UTC()
	var out []RevokedToken
	for _, rt := range m.revoked {
		if rt.ExpiresAt.After(now) {
			out = append(out, rt)
		}
	}
	return out, nil
}

func (m *MemStore) ListIdentityProviders(_ context.Context, orgID string) ([]IdentityProvider, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []IdentityProvider
	for _, p := range m.idps {
		if orgID != "" && p.OrgID != orgID {
			continue
		}
		p.HasSecret = len(p.SecretEnc) > 0
		out = append(out, p)
	}
	return out, nil
}

func (m *MemStore) GetIdentityProvider(_ context.Context, id string) (*IdentityProvider, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if p, ok := m.idps[id]; ok {
		p.HasSecret = len(p.SecretEnc) > 0
		return &p, nil
	}
	for _, p := range m.idps {
		if p.Name == id {
			c := p
			c.HasSecret = len(c.SecretEnc) > 0
			return &c, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemStore) UpsertIdentityProvider(_ context.Context, p *IdentityProvider) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *p
	now := time.Now().UTC()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	c.UpdatedAt = now
	m.idps[c.ID] = c
	return nil
}

func (m *MemStore) DeleteIdentityProvider(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.idps[id]; !ok {
		return ErrNotFound
	}
	delete(m.idps, id)
	return nil
}

func (m *MemStore) FindUserIdentity(_ context.Context, providerID, externalSubject string) (*UserIdentity, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ui, ok := m.identities[providerID+"|"+externalSubject]
	if !ok {
		return nil, ErrNotFound
	}
	return &ui, nil
}

func (m *MemStore) UpsertUserIdentity(_ context.Context, ui *UserIdentity) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *ui
	c.LinkedAt = time.Now().UTC()
	m.identities[c.ProviderID+"|"+c.ExternalSubject] = c
	return nil
}

func (m *MemStore) ListUserIdentities(_ context.Context, providerID, userID string) ([]UserIdentity, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []UserIdentity{}
	for _, ui := range m.identities {
		if (providerID == "" || ui.ProviderID == providerID) && (userID == "" || ui.UserID == userID) {
			ui.RawProfile = nil
			out = append(out, ui)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ProviderID+"|"+out[i].ExternalSubject < out[j].ProviderID+"|"+out[j].ExternalSubject
	})
	return out, nil
}

func (m *MemStore) DeleteUserIdentity(_ context.Context, providerID, externalSubject string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := providerID + "|" + externalSubject
	if _, ok := m.identities[key]; !ok {
		return ErrNotFound
	}
	delete(m.identities, key)
	return nil
}

func (m *MemStore) InsertAuditLog(_ context.Context, l *AuditLog) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.auditSeq++
	l.ID = m.auditSeq
	if l.Outcome == "" {
		l.Outcome = "SUCCESS"
	}
	l.CreatedAt = time.Now().UTC().Truncate(time.Microsecond)
	chainOrg := l.OrgID
	if chainOrg == "" {
		chainOrg = "default"
	}
	var prev string
	var prevTime time.Time
	for i := len(m.audits) - 1; i >= 0; i-- {
		aOrg := m.audits[i].OrgID
		if aOrg == "" {
			aOrg = "default"
		}
		if aOrg == chainOrg && m.audits[i].EntryHash != "" {
			prev = m.audits[i].EntryHash
			prevTime = m.audits[i].CreatedAt
			break
		}
	}
	if !prevTime.IsZero() && !l.CreatedAt.After(prevTime) {
		l.CreatedAt = prevTime.Add(time.Microsecond)
	}
	l.PrevHash = prev
	if l.HashAlg == "" {
		l.HashAlg = ontocrypto.DefaultHashAlg()
	} else {
		l.HashAlg = ontocrypto.NormalizeHashAlg(l.HashAlg)
	}
	l.EntryHash = audit.ComputeIAMAuditHashWithAlg(l.HashAlg, l.PrevHash, l.OrgID, l.ActorID, l.Action, l.TargetType, l.TargetID, l.Outcome, l.IPAddr, l.CreatedAt)
	m.audits = append(m.audits, *l)
	return nil
}

func (m *MemStore) ListAuditLogs(_ context.Context, orgID string, limit int, actorID, action string) ([]AuditLog, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []AuditLog
	for i := len(m.audits) - 1; i >= 0; i-- {
		a := m.audits[i]
		if orgID != "" && a.OrgID != orgID {
			continue
		}
		if actorID != "" && a.ActorID != actorID {
			continue
		}
		if action != "" && a.Action != action {
			continue
		}
		out = append(out, a)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (m *MemStore) ListSCIMTokens(_ context.Context, orgID string) ([]SCIMToken, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []SCIMToken{}
	for _, tok := range m.scimTokens {
		if orgID == "" || tok.OrgID == orgID {
			out = append(out, tok)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (m *MemStore) CreateSCIMToken(_ context.Context, tok *SCIMToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if tok.Status == "" {
		tok.Status = SCIMTokenStatusActive
	}
	if tok.CreatedAt.IsZero() {
		tok.CreatedAt = time.Now().UTC()
	}
	cp := *tok
	m.scimTokens[cp.ID] = cp
	return nil
}

func (m *MemStore) GetSCIMTokenByHash(_ context.Context, hash string) (*SCIMToken, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, tok := range m.scimTokens {
		if tok.TokenHash == hash {
			cp := tok
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemStore) TouchSCIMToken(_ context.Context, orgID, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tok, ok := m.scimTokens[id]
	if !ok || (orgID != "" && tok.OrgID != orgID) {
		return ErrNotFound
	}
	now := time.Now().UTC()
	tok.LastUsedAt = &now
	m.scimTokens[id] = tok
	return nil
}

func (m *MemStore) RevokeSCIMToken(_ context.Context, orgID, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tok, ok := m.scimTokens[id]
	if !ok || (orgID != "" && tok.OrgID != orgID) {
		return ErrNotFound
	}
	now := time.Now().UTC()
	tok.Status = SCIMTokenStatusRevoked
	if tok.RevokedAt == nil {
		tok.RevokedAt = &now
	}
	m.scimTokens[id] = tok
	return nil
}

func (m *MemStore) ConsumeSAMLAssertion(_ context.Context, orgID, providerID, assertionID, _ string, expiresAt time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for k, exp := range m.samlConsumed {
		if now.After(exp) {
			delete(m.samlConsumed, k)
		}
	}
	key := orgID + "|" + providerID + "|" + assertionID
	if _, exists := m.samlConsumed[key]; exists {
		return false, nil
	}
	if expiresAt.IsZero() {
		expiresAt = now.Add(15 * time.Minute)
	}
	m.samlConsumed[key] = expiresAt
	return true, nil
}

func (m *MemStore) GetOrganizationQuota(_ context.Context, orgID string) (*OrganizationQuota, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if q, ok := m.orgQuotas[orgID]; ok {
		cp := q
		return &cp, nil
	}
	def := DefaultOrganizationQuota(orgID)
	return &def, nil
}

func (m *MemStore) ListOrganizationQuotas(_ context.Context) ([]OrganizationQuota, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]OrganizationQuota, 0, len(m.orgs))
	for _, o := range m.orgs {
		if q, ok := m.orgQuotas[o.ID]; ok {
			out = append(out, q)
		} else {
			out = append(out, DefaultOrganizationQuota(o.ID))
		}
	}
	return out, nil
}

func (m *MemStore) UpsertOrganizationQuota(_ context.Context, q *OrganizationQuota) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	cp := *q
	if cp.WarnThresholdPct <= 0 || cp.WarnThresholdPct > 100 {
		cp.WarnThresholdPct = 80
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	cp.UpdatedAt = now
	m.orgQuotas[cp.OrgID] = cp
	*q = cp
	return nil
}

func (m *MemStore) InsertOrganizationLifecycleReceipt(_ context.Context, r *OrganizationLifecycleReceipt) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *r
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	m.orgReceipts = append(m.orgReceipts, cp)
	*r = cp
	return nil
}

func (m *MemStore) ListOrganizationLifecycleReceipts(_ context.Context, orgID string, limit int) ([]OrganizationLifecycleReceipt, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if limit <= 0 {
		limit = 50
	}
	var out []OrganizationLifecycleReceipt
	for i := len(m.orgReceipts) - 1; i >= 0; i-- {
		rec := m.orgReceipts[i]
		if orgID != "" && rec.OrgID != orgID {
			continue
		}
		out = append(out, rec)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (m *MemStore) RevokeOrganizationSessionsAndPATs(_ context.Context, orgID string) (int, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	sessCnt, patCnt := 0, 0
	for id, s := range m.sessions {
		if s.OrgID == orgID && s.RevokedAt == nil {
			s.RevokedAt = &now
			m.sessions[id] = s
			sessCnt++
		}
	}
	for id, p := range m.pats {
		if p.OrgID == orgID && p.RevokedAt == nil {
			p.RevokedAt = &now
			m.pats[id] = p
			patCnt++
		}
	}
	return sessCnt, patCnt, nil
}

func (m *MemStore) MeasureOrganizationUsage(_ context.Context, orgID string) (*OrganizationUsage, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	q, ok := m.orgQuotas[orgID]
	if !ok {
		q = DefaultOrganizationQuota(orgID)
	}
	u := &OrganizationUsage{OrgID: orgID, Quota: q}
	now := time.Now().UTC()
	for _, usr := range m.users {
		if usr.OrgID == orgID && usr.Status != UserStatusErased {
			u.Users++
		}
	}
	for _, s := range m.sessions {
		if s.OrgID == orgID && s.RevokedAt == nil && s.ExpiresAt.After(now) {
			u.ActiveSessions++
		}
	}
	for _, p := range m.pats {
		if p.OrgID == orgID && p.RevokedAt == nil && (p.ExpiresAt == nil || p.ExpiresAt.After(now)) {
			u.ActivePATs++
		}
	}
	return u, nil
}

func (m *MemStore) CountOrganizationUsers(ctx context.Context, orgID string) (int64, error) {
	u, err := m.MeasureOrganizationUsage(ctx, orgID)
	if err != nil {
		return 0, err
	}
	return u.Users, nil
}

func (m *MemStore) EraseOrganizationData(_ context.Context, orgID string) OrganizationErasure {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.eraseOrganizationData(orgID)
}

func (m *MemStore) eraseOrganizationData(orgID string) OrganizationErasure {
	out := OrganizationErasure{Erased: map[string]int64{}, Failed: []ErasureFailure{}}
	for _, c := range erasureCategories {
		out.Erased[c.name] = 0 // also for the data of other services, of which there is none in memory
	}
	user := func(id string) bool { return m.users[id].OrgID == orgID }
	group := func(id string) bool { return m.groups[id].OrgID == orgID }
	role := func(id string) bool { return m.roles[id].OrgID == orgID }
	app := func(id string) bool { return m.apps[id].OrgID == orgID }
	provider := func(id string) bool { return m.idps[id].OrgID == orgID }

	// What the database removes together with the row that it refers to
	maps.DeleteFunc(m.authCodes, func(_ string, c AuthCode) bool { return app(c.ClientID) || user(c.UserID) })
	maps.DeleteFunc(m.deviceCodes, func(_ string, c DeviceCode) bool { return app(c.ClientID) || user(c.UserID) })
	maps.DeleteFunc(m.fedStates, func(_ string, s FederationState) bool { return provider(s.ProviderID) })
	maps.DeleteFunc(m.identities, func(_ string, i UserIdentity) bool { return provider(i.ProviderID) || user(i.UserID) })
	maps.DeleteFunc(m.userGroups, func(id string, _ []string) bool { return user(id) })
	for id, groups := range m.userGroups {
		m.userGroups[id] = slices.DeleteFunc(slices.Clone(groups), group)
	}

	before := len(m.roleAssigns)
	m.roleAssigns = slices.DeleteFunc(m.roleAssigns, func(a RoleAssignment) bool {
		return role(a.RoleID) || a.SubjectType == "user" && user(a.SubjectID) || a.SubjectType == "group" && group(a.SubjectID)
	})
	out.Erased["roleAssignments"] = int64(before - len(m.roleAssigns))
	before = len(m.markingAssigns)
	m.markingAssigns = slices.DeleteFunc(m.markingAssigns, func(a MarkingAssignment) bool {
		return a.OrgID == orgID || m.markings[a.MarkingID].OrgID == orgID || a.SubjectType == "user" && user(a.SubjectID) || a.SubjectType == "group" && group(a.SubjectID)
	})
	out.Erased["markings"] = int64(before-len(m.markingAssigns)) + eraseEntries(m.markings, func(_ string, v Marking) bool { return v.OrgID == orgID })
	out.Erased["quotas"] = eraseEntries(m.orgQuotas, func(id string, _ OrganizationQuota) bool { return id == orgID })
	out.Erased["scimTokens"] = eraseEntries(m.scimTokens, func(_ string, v SCIMToken) bool { return v.OrgID == orgID })
	out.Erased["samlAssertions"] = eraseEntries(m.samlConsumed, func(key string, _ time.Time) bool { return strings.HasPrefix(key, orgID+"|") })
	out.Erased["sessions"] = eraseEntries(m.sessions, func(_ string, v Session) bool { return v.OrgID == orgID })
	out.Erased["pats"] = eraseEntries(m.pats, func(_ string, v PersonalAccessToken) bool { return v.OrgID == orgID })
	out.Erased["providers"] = eraseEntries(m.idps, func(_ string, v IdentityProvider) bool { return v.OrgID == orgID })
	out.Erased["applications"] = eraseEntries(m.apps, func(_ string, v Application) bool { return v.OrgID == orgID })
	out.Erased["grants"] = eraseEntries(m.grants, func(_ string, v PermissionGrant) bool {
		return v.OrgID == orgID || v.SubjectType == "user" && user(v.SubjectID) || v.SubjectType == "group" && group(v.SubjectID) || v.SubjectType == "role" && role(v.SubjectID)
	})
	out.Erased["roles"] = eraseEntries(m.roles, func(_ string, v Role) bool { return v.OrgID == orgID })
	out.Erased["users"] = eraseEntries(m.users, func(_ string, v User) bool { return v.OrgID == orgID })
	out.Erased["groups"] = eraseEntries(m.groups, func(_ string, v Group) bool { return v.OrgID == orgID })
	return out
}

// eraseEntries deletes the entries that del selects and returns their number.
func eraseEntries[V any](entries map[string]V, del func(string, V) bool) int64 {
	before := len(entries)
	maps.DeleteFunc(entries, del)
	return int64(before - len(entries))
}
