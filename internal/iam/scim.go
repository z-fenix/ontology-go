package iam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/acme/ontology/internal/platform/metrics"
	"github.com/acme/ontology/internal/tenant"
)

// RFC 7643 / RFC 7644 SCIM 2.0 constants.
const (
	SCIMContentType              = "application/scim+json; charset=utf-8"
	SCIMSchemaUser               = "urn:ietf:params:scim:schemas:core:2.0:User"
	SCIMSchemaEnterpriseUser     = "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"
	SCIMSchemaGroup              = "urn:ietf:params:scim:schemas:core:2.0:Group"
	SCIMSchemaListResponse       = "urn:ietf:params:scim:api:messages:2.0:ListResponse"
	SCIMSchemaPatchOp            = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
	SCIMSchemaError              = "urn:ietf:params:scim:api:messages:2.0:Error"
	SCIMSchemaServiceProviderCfg = "urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"
	SCIMSchemaSchema             = "urn:ietf:params:scim:schemas:core:2.0:Schema"
	SCIMSchemaResourceType       = "urn:ietf:params:scim:schemas:core:2.0:ResourceType"
)

type scimCallerKey struct{}

func scimCallerFrom(ctx context.Context) *SCIMToken {
	if ctx == nil {
		return nil
	}
	tok, _ := ctx.Value(scimCallerKey{}).(*SCIMToken)
	return tok
}

func (h *Handler) mountSCIMRoutes(r chi.Router) {
	r.Route("/scim/v2", func(r chi.Router) {
		// RFC 7644 discovery & metadata endpoints (discoverable by Okta / Entra ID / Feishu / DingTalk).
		r.Get("/ServiceProviderConfig", h.handleSCIMServiceProviderConfig)
		r.Get("/Schemas", h.handleSCIMSchemas)
		r.Get("/Schemas/{id}", h.handleSCIMSchemaByID)
		r.Get("/ResourceTypes", h.handleSCIMResourceTypes)

		// Tenant-locked SCIM Bearer authenticated provisioning endpoints.
		r.Group(func(r chi.Router) {
			r.Use(h.requireSCIMBearer)

			r.Get("/Users", h.handleSCIMListUsers)
			r.Post("/Users", h.handleSCIMCreateUser)
			r.Get("/Users/{id}", h.handleSCIMGetUser)
			r.Put("/Users/{id}", h.handleSCIMReplaceUser)
			r.Patch("/Users/{id}", h.handleSCIMPatchUser)
			r.Delete("/Users/{id}", h.handleSCIMDeleteUser)

			r.Get("/Groups", h.handleSCIMListGroups)
			r.Post("/Groups", h.handleSCIMCreateGroup)
			r.Get("/Groups/{id}", h.handleSCIMGetGroup)
			r.Put("/Groups/{id}", h.handleSCIMReplaceGroup)
			r.Patch("/Groups/{id}", h.handleSCIMPatchGroup)
			r.Delete("/Groups/{id}", h.handleSCIMDeleteGroup)
		})
	})
}

func (h *Handler) requireSCIMBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authzHdr := strings.TrimSpace(r.Header.Get("Authorization"))
		if len(authzHdr) < 8 || !strings.EqualFold(authzHdr[:7], "Bearer ") {
			writeSCIMError(w, http.StatusUnauthorized, "", "Missing or malformed SCIM Bearer token")
			return
		}
		raw := strings.TrimSpace(authzHdr[7:])
		tok, err := h.Svc.AuthenticateSCIMToken(r.Context(), raw)
		if err != nil {
			writeSCIMError(w, http.StatusUnauthorized, "", err.Error())
			return
		}
		ctx := context.WithValue(r.Context(), scimCallerKey{}, tok)
		ctx = tenant.WithOrg(ctx, tok.OrgID)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func writeSCIMJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", SCIMContentType)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeSCIMError(w http.ResponseWriter, status int, scimType, detail string) {
	body := map[string]any{
		"schemas": []string{SCIMSchemaError},
		"status":  strconv.Itoa(status),
		"detail":  detail,
	}
	if scimType != "" {
		body["scimType"] = scimType
	}
	writeSCIMJSON(w, status, body)
}

func (h *Handler) scimBaseURL(r *http.Request) string {
	return strings.TrimRight(h.issuerFor(r), "/") + "/scim/v2"
}

// ---------- Discovery & Schema Endpoints (RFC 7643 §5–§7, RFC 7644 §4) ----------

func (h *Handler) handleSCIMServiceProviderConfig(w http.ResponseWriter, r *http.Request) {
	base := h.scimBaseURL(r)
	writeSCIMJSON(w, http.StatusOK, map[string]any{
		"schemas": []string{SCIMSchemaServiceProviderCfg},
		"patch":   map[string]any{"supported": true},
		"bulk":    map[string]any{"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
		"filter":  map[string]any{"supported": true, "maxResults": 200},
		"changePassword": map[string]any{
			"supported": false,
		},
		"sort": map[string]any{"supported": false},
		"etag": map[string]any{"supported": false},
		"authenticationSchemes": []map[string]any{
			{
				"type":        "oauthbearertoken",
				"name":        "SCIM Tenant Bearer Token",
				"description": "Tenant-locked opaque SCIM 2.0 Bearer Token issued via IAM console",
				"specUri":     "https://www.rfc-editor.org/rfc/rfc6750",
				"primary":     true,
			},
		},
		"meta": map[string]any{
			"resourceType": "ServiceProviderConfig",
			"location":     base + "/ServiceProviderConfig",
		},
	})
}

func scimSchemaDefinitions(base string) []map[string]any {
	return []map[string]any{
		{
			"schemas":     []string{SCIMSchemaSchema},
			"id":          SCIMSchemaUser,
			"name":        "User",
			"description": "SCIM 2.0 Core User Account",
			"attributes": []map[string]any{
				{"name": "userName", "type": "string", "multiValued": false, "required": true, "uniqueness": "server", "mutability": "readWrite"},
				{"name": "externalId", "type": "string", "multiValued": false, "required": false, "uniqueness": "server", "mutability": "readWrite"},
				{"name": "displayName", "type": "string", "multiValued": false, "required": false, "mutability": "readWrite"},
				{"name": "name", "type": "complex", "multiValued": false, "required": false, "mutability": "readWrite"},
				{"name": "emails", "type": "complex", "multiValued": true, "required": false, "mutability": "readWrite"},
				{"name": "phoneNumbers", "type": "complex", "multiValued": true, "required": false, "mutability": "readWrite"},
				{"name": "title", "type": "string", "multiValued": false, "required": false, "mutability": "readWrite"},
				{"name": "active", "type": "boolean", "multiValued": false, "required": false, "mutability": "readWrite"},
				{"name": "groups", "type": "complex", "multiValued": true, "required": false, "mutability": "readOnly"},
			},
			"meta": map[string]any{"resourceType": "Schema", "location": base + "/Schemas/" + SCIMSchemaUser},
		},
		{
			"schemas":     []string{SCIMSchemaSchema},
			"id":          SCIMSchemaEnterpriseUser,
			"name":        "EnterpriseUser",
			"description": "SCIM 2.0 Enterprise User Extension mapped into IAM user attributes",
			"attributes": []map[string]any{
				{"name": "employeeNumber", "type": "string", "multiValued": false, "required": false, "mutability": "readWrite"},
				{"name": "costCenter", "type": "string", "multiValued": false, "required": false, "mutability": "readWrite"},
				{"name": "organization", "type": "string", "multiValued": false, "required": false, "mutability": "readWrite"},
				{"name": "division", "type": "string", "multiValued": false, "required": false, "mutability": "readWrite"},
				{"name": "department", "type": "string", "multiValued": false, "required": false, "mutability": "readWrite"},
				{"name": "manager", "type": "complex", "multiValued": false, "required": false, "mutability": "readWrite"},
			},
			"meta": map[string]any{"resourceType": "Schema", "location": base + "/Schemas/" + SCIMSchemaEnterpriseUser},
		},
		{
			"schemas":     []string{SCIMSchemaSchema},
			"id":          SCIMSchemaGroup,
			"name":        "Group",
			"description": "SCIM 2.0 Core Group synchronized with IAM groups and OpenFGA",
			"attributes": []map[string]any{
				{"name": "displayName", "type": "string", "multiValued": false, "required": true, "uniqueness": "server", "mutability": "readWrite"},
				{"name": "externalId", "type": "string", "multiValued": false, "required": false, "uniqueness": "server", "mutability": "readWrite"},
				{"name": "members", "type": "complex", "multiValued": true, "required": false, "mutability": "readWrite"},
			},
			"meta": map[string]any{"resourceType": "Schema", "location": base + "/Schemas/" + SCIMSchemaGroup},
		},
	}
}

func (h *Handler) handleSCIMSchemas(w http.ResponseWriter, r *http.Request) {
	defs := scimSchemaDefinitions(h.scimBaseURL(r))
	writeSCIMJSON(w, http.StatusOK, map[string]any{
		"schemas":      []string{SCIMSchemaListResponse},
		"totalResults": len(defs),
		"startIndex":   1,
		"itemsPerPage": len(defs),
		"Resources":    defs,
	})
}

func (h *Handler) handleSCIMSchemaByID(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	for _, s := range scimSchemaDefinitions(h.scimBaseURL(r)) {
		if s["id"] == id {
			writeSCIMJSON(w, http.StatusOK, s)
			return
		}
	}
	writeSCIMError(w, http.StatusNotFound, "", "Schema not found")
}

func (h *Handler) handleSCIMResourceTypes(w http.ResponseWriter, r *http.Request) {
	base := h.scimBaseURL(r)
	rts := []map[string]any{
		{
			"schemas":     []string{SCIMSchemaResourceType},
			"id":          "User",
			"name":        "User",
			"endpoint":    "/Users",
			"description": "User Account",
			"schema":      SCIMSchemaUser,
			"schemaExtensions": []map[string]any{
				{"schema": SCIMSchemaEnterpriseUser, "required": false},
			},
			"meta": map[string]any{"resourceType": "ResourceType", "location": base + "/ResourceTypes/User"},
		},
		{
			"schemas":     []string{SCIMSchemaResourceType},
			"id":          "Group",
			"name":        "Group",
			"endpoint":    "/Groups",
			"description": "Group",
			"schema":      SCIMSchemaGroup,
			"meta":        map[string]any{"resourceType": "ResourceType", "location": base + "/ResourceTypes/Group"},
		},
	}
	writeSCIMJSON(w, http.StatusOK, map[string]any{
		"schemas":      []string{SCIMSchemaListResponse},
		"totalResults": len(rts),
		"startIndex":   1,
		"itemsPerPage": len(rts),
		"Resources":    rts,
	})
}

// ---------- SCIM 2.0 Data Models ----------

type scimName struct {
	Formatted  string `json:"formatted,omitempty"`
	FamilyName string `json:"familyName,omitempty"`
	GivenName  string `json:"givenName,omitempty"`
}

type scimMultiVal struct {
	Value   string `json:"value"`
	Type    string `json:"type,omitempty"`
	Primary bool   `json:"primary,omitempty"`
}

type scimGroupRef struct {
	Value   string `json:"value"`
	Display string `json:"display,omitempty"`
	Ref     string `json:"$ref,omitempty"`
}

type scimEnterpriseExt struct {
	EmployeeNumber string `json:"employeeNumber,omitempty"`
	CostCenter     string `json:"costCenter,omitempty"`
	Organization   string `json:"organization,omitempty"`
	Division       string `json:"division,omitempty"`
	Department     string `json:"department,omitempty"`
	Manager        *struct {
		Value       string `json:"value,omitempty"`
		DisplayName string `json:"displayName,omitempty"`
	} `json:"manager,omitempty"`
}

type scimMeta struct {
	ResourceType string `json:"resourceType"`
	Created      string `json:"created,omitempty"`
	LastModified string `json:"lastModified,omitempty"`
	Location     string `json:"location,omitempty"`
}

type scimUserResource struct {
	Schemas      []string           `json:"schemas"`
	ID           string             `json:"id,omitempty"`
	ExternalID   string             `json:"externalId,omitempty"`
	UserName     string             `json:"userName"`
	Name         *scimName          `json:"name,omitempty"`
	DisplayName  string             `json:"displayName,omitempty"`
	Title        string             `json:"title,omitempty"`
	Active       *bool              `json:"active,omitempty"`
	Emails       []scimMultiVal     `json:"emails,omitempty"`
	PhoneNumbers []scimMultiVal     `json:"phoneNumbers,omitempty"`
	Groups       []scimGroupRef     `json:"groups,omitempty"`
	Enterprise   *scimEnterpriseExt `json:"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User,omitempty"`
	Meta         *scimMeta          `json:"meta,omitempty"`
}

type scimMemberRef struct {
	Value   string `json:"value"`
	Display string `json:"display,omitempty"`
	Ref     string `json:"$ref,omitempty"`
}

type scimGroupResource struct {
	Schemas     []string        `json:"schemas"`
	ID          string          `json:"id,omitempty"`
	ExternalID  string          `json:"externalId,omitempty"`
	DisplayName string          `json:"displayName"`
	Members     []scimMemberRef `json:"members,omitempty"`
	Meta        *scimMeta       `json:"meta,omitempty"`
}

type scimPatchRequest struct {
	Schemas    []string            `json:"schemas"`
	Operations []scimPatchOpDetail `json:"Operations"`
}

type scimPatchOpDetail struct {
	Op    string          `json:"op"`
	Path  string          `json:"path,omitempty"`
	Value json.RawMessage `json:"value,omitempty"`
}

func (h *Handler) userToSCIM(ctx context.Context, r *http.Request, u *User) scimUserResource {
	active := u.Status == UserStatusActive
	schemas := []string{SCIMSchemaUser}
	res := scimUserResource{
		Schemas:     schemas,
		ID:          u.ID,
		ExternalID:  u.ExternalID,
		UserName:    u.Username,
		DisplayName: u.DisplayName,
		Active:      &active,
		Name:        &scimName{Formatted: u.DisplayName},
		Meta: &scimMeta{
			ResourceType: "User",
			Created:      u.CreatedAt.UTC().Format(time.RFC3339),
			LastModified: u.UpdatedAt.UTC().Format(time.RFC3339),
			Location:     h.scimBaseURL(r) + "/Users/" + u.ID,
		},
	}
	if u.Email != "" {
		res.Emails = []scimMultiVal{{Value: u.Email, Type: "work", Primary: true}}
	}
	if u.Phone != "" {
		res.PhoneNumbers = []scimMultiVal{{Value: u.Phone, Type: "work", Primary: true}}
	}
	if u.Attributes != nil {
		if title, _ := u.Attributes["title"].(string); title != "" {
			res.Title = title
		}
		if given, _ := u.Attributes["givenName"].(string); given != "" {
			res.Name.GivenName = given
		}
		if family, _ := u.Attributes["familyName"].(string); family != "" {
			res.Name.FamilyName = family
		}
		ext := &scimEnterpriseExt{}
		hasExt := false
		if v, _ := u.Attributes["employeeNumber"].(string); v != "" {
			ext.EmployeeNumber = v
			hasExt = true
		}
		if v, _ := u.Attributes["costCenter"].(string); v != "" {
			ext.CostCenter = v
			hasExt = true
		}
		if v, _ := u.Attributes["organization"].(string); v != "" {
			ext.Organization = v
			hasExt = true
		}
		if v, _ := u.Attributes["division"].(string); v != "" {
			ext.Division = v
			hasExt = true
		}
		if v, _ := u.Attributes["department"].(string); v != "" {
			ext.Department = v
			hasExt = true
		}
		if v, _ := u.Attributes["manager"].(string); v != "" {
			ext.Manager = &struct {
				Value       string `json:"value,omitempty"`
				DisplayName string `json:"displayName,omitempty"`
			}{Value: v}
			hasExt = true
		}
		if hasExt {
			res.Schemas = append(res.Schemas, SCIMSchemaEnterpriseUser)
			res.Enterprise = ext
		}
	}
	if grps, err := h.Svc.Store.GetUserGroups(ctx, u.ID); err == nil && len(grps) > 0 {
		base := h.scimBaseURL(r)
		for _, g := range grps {
			res.Groups = append(res.Groups, scimGroupRef{
				Value:   g.ID,
				Display: firstNonEmpty(g.DisplayName, g.Name),
				Ref:     base + "/Groups/" + g.ID,
			})
		}
	}
	return res
}

func (h *Handler) groupToSCIM(ctx context.Context, r *http.Request, g *Group) scimGroupResource {
	base := h.scimBaseURL(r)
	res := scimGroupResource{
		Schemas:     []string{SCIMSchemaGroup},
		ID:          g.ID,
		ExternalID:  g.ExternalID,
		DisplayName: firstNonEmpty(g.DisplayName, g.Name),
		Members:     []scimMemberRef{},
		Meta: &scimMeta{
			ResourceType: "Group",
			Created:      g.CreatedAt.UTC().Format(time.RFC3339),
			LastModified: g.UpdatedAt.UTC().Format(time.RFC3339),
			Location:     base + "/Groups/" + g.ID,
		},
	}
	if members, err := h.Svc.Store.ListGroupMembers(ctx, g.ID); err == nil {
		for _, u := range members {
			res.Members = append(res.Members, scimMemberRef{
				Value:   u.ID,
				Display: firstNonEmpty(u.DisplayName, u.Username),
				Ref:     base + "/Users/" + u.ID,
			})
		}
	}
	return res
}

func applySCIMUserFields(u *User, in *scimUserResource) {
	if u.Attributes == nil {
		u.Attributes = map[string]any{}
	}
	if strings.TrimSpace(in.UserName) != "" {
		u.Username = strings.TrimSpace(in.UserName)
	}
	u.ExternalID = strings.TrimSpace(in.ExternalID)
	display := strings.TrimSpace(in.DisplayName)
	if in.Name != nil {
		if strings.TrimSpace(in.Name.GivenName) != "" {
			u.Attributes["givenName"] = strings.TrimSpace(in.Name.GivenName)
		}
		if strings.TrimSpace(in.Name.FamilyName) != "" {
			u.Attributes["familyName"] = strings.TrimSpace(in.Name.FamilyName)
		}
		if display == "" {
			display = strings.TrimSpace(in.Name.Formatted)
		}
		if display == "" {
			display = strings.TrimSpace(strings.TrimSpace(in.Name.GivenName) + " " + strings.TrimSpace(in.Name.FamilyName))
		}
	}
	if display != "" {
		u.DisplayName = display
	} else if u.DisplayName == "" {
		u.DisplayName = u.Username
	}
	if len(in.Emails) > 0 {
		u.Email = pickPrimaryMultiVal(in.Emails)
	}
	if len(in.PhoneNumbers) > 0 {
		u.Phone = pickPrimaryMultiVal(in.PhoneNumbers)
	}
	if strings.TrimSpace(in.Title) != "" {
		u.Attributes["title"] = strings.TrimSpace(in.Title)
	}
	if in.Active != nil {
		if *in.Active {
			u.Status = UserStatusActive
		} else {
			u.Status = UserStatusDisabled
		}
	} else if u.Status == "" {
		u.Status = UserStatusActive
	}
	if in.Enterprise != nil {
		setAttrIfNonEmpty(u.Attributes, "employeeNumber", in.Enterprise.EmployeeNumber)
		setAttrIfNonEmpty(u.Attributes, "costCenter", in.Enterprise.CostCenter)
		setAttrIfNonEmpty(u.Attributes, "organization", in.Enterprise.Organization)
		setAttrIfNonEmpty(u.Attributes, "division", in.Enterprise.Division)
		setAttrIfNonEmpty(u.Attributes, "department", in.Enterprise.Department)
		if in.Enterprise.Manager != nil {
			setAttrIfNonEmpty(u.Attributes, "manager", in.Enterprise.Manager.Value)
		}
	}
}

func pickPrimaryMultiVal(vals []scimMultiVal) string {
	for _, v := range vals {
		if v.Primary && strings.TrimSpace(v.Value) != "" {
			return strings.TrimSpace(v.Value)
		}
	}
	for _, v := range vals {
		if strings.TrimSpace(v.Value) != "" {
			return strings.TrimSpace(v.Value)
		}
	}
	return ""
}

func setAttrIfNonEmpty(m map[string]any, k, v string) {
	if s := strings.TrimSpace(v); s != "" {
		m[k] = s
	}
}

// revokeUserCredentialsImmediately revokes all active browser/OIDC sessions, refresh tokens,
// and Personal Access Tokens belonging to userID (used on SCIM active=false and DELETE).
func (s *Service) revokeUserCredentialsImmediately(ctx context.Context, userID, reason string) int {
	revokedCount := 0
	if sessions, err := s.Store.ListSessions(ctx, userID, true); err == nil {
		revokedCount += len(sessions)
	}
	_ = s.Store.RevokeAllUserSessions(ctx, userID)
	if pats, err := s.Store.ListPATs(ctx, userID); err == nil {
		for _, p := range pats {
			if p.RevokedAt == nil {
				if err := s.Store.RevokePAT(ctx, p.ID); err == nil {
					revokedCount++
				}
			}
		}
	}
	if revokedCount > 0 {
		metrics.CountIAMTokenRevoked(reason)
	}
	return revokedCount
}

// ---------- RFC 7644 Filter Parser (eq, co, sw, pr, and) ----------

type scimFilterTerm struct {
	Attr  string
	Op    string // eq | co | sw | pr
	Value string
}

var scimClauseRe = regexp.MustCompile(`(?i)^\s*\(*\s*([a-zA-Z0-9_.:/\[\]"' =\-]+?)\s+(eq|co|sw|pr)(?:\s+("([^"]*)"|'([^']*)'|([^\s)]+)))?\s*\)*\s*$`)

func parseSCIMFilter(raw string) ([]scimFilterTerm, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	// Split top-level " and " outside quotes.
	parts := splitSCIMAnd(raw)
	terms := make([]scimFilterTerm, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		m := scimClauseRe.FindStringSubmatch(part)
		if m == nil {
			return nil, fmt.Errorf("unsupported SCIM filter expression %q", part)
		}
		op := strings.ToLower(m[2])
		val := ""
		switch {
		case m[4] != "":
			val = m[4]
		case m[5] != "":
			val = m[5]
		case m[6] != "":
			val = m[6]
		}
		if op != "pr" && m[3] == "" {
			return nil, fmt.Errorf("missing value for operator %q in filter %q", op, part)
		}
		terms = append(terms, scimFilterTerm{
			Attr:  normalizeSCIMAttrPath(m[1]),
			Op:    op,
			Value: val,
		})
	}
	return terms, nil
}

func splitSCIMAnd(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := byte(0)
	inBracket := 0
	lower := strings.ToLower(s)
	for i := 0; i < len(s); {
		ch := s[i]
		if inQuote != 0 {
			cur.WriteByte(ch)
			if ch == inQuote {
				inQuote = 0
			}
			i++
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			cur.WriteByte(ch)
			i++
			continue
		}
		if ch == '[' {
			inBracket++
			cur.WriteByte(ch)
			i++
			continue
		}
		if ch == ']' && inBracket > 0 {
			inBracket--
			cur.WriteByte(ch)
			i++
			continue
		}
		if inBracket == 0 && i+5 <= len(s) && lower[i:i+5] == " and " {
			out = append(out, cur.String())
			cur.Reset()
			i += 5
			continue
		}
		cur.WriteByte(ch)
		i++
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func normalizeSCIMAttrPath(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, SCIMSchemaUser+":")
	s = strings.TrimPrefix(s, SCIMSchemaEnterpriseUser+":")
	s = strings.TrimPrefix(s, SCIMSchemaGroup+":")
	// Normalize value-path filters like emails[type eq "work"].value -> emails.value
	if idx := strings.Index(s, "["); idx >= 0 {
		if end := strings.Index(s[idx:], "]"); end >= 0 {
			s = s[:idx] + s[idx+end+1:]
		}
	}
	return strings.ToLower(strings.TrimSpace(s))
}

func matchSCIMTerm(actual string, term scimFilterTerm) bool {
	switch term.Op {
	case "pr":
		return strings.TrimSpace(actual) != ""
	case "eq":
		return strings.EqualFold(strings.TrimSpace(actual), strings.TrimSpace(term.Value))
	case "co":
		return strings.Contains(strings.ToLower(actual), strings.ToLower(term.Value))
	case "sw":
		return strings.HasPrefix(strings.ToLower(actual), strings.ToLower(term.Value))
	default:
		return false
	}
}

func userMatchesSCIMFilter(u *User, terms []scimFilterTerm) bool {
	for _, t := range terms {
		var actual string
		switch t.Attr {
		case "id":
			actual = u.ID
		case "username":
			actual = u.Username
		case "externalid":
			actual = u.ExternalID
		case "displayname", "name.formatted":
			actual = u.DisplayName
		case "emails.value", "emails":
			actual = u.Email
		case "phonenumbers.value", "phonenumbers":
			actual = u.Phone
		case "active":
			actual = strconv.FormatBool(u.Status == UserStatusActive)
		case "title":
			actual, _ = u.Attributes["title"].(string)
		case "department":
			actual, _ = u.Attributes["department"].(string)
		case "employeenumber":
			actual, _ = u.Attributes["employeeNumber"].(string)
		case "organization":
			actual, _ = u.Attributes["organization"].(string)
		case "costcenter":
			actual, _ = u.Attributes["costCenter"].(string)
		default:
			if u.Attributes != nil {
				if v, ok := u.Attributes[t.Attr]; ok {
					actual = fmt.Sprint(v)
				}
			}
		}
		if !matchSCIMTerm(actual, t) {
			return false
		}
	}
	return true
}

func groupMatchesSCIMFilter(g *Group, terms []scimFilterTerm) bool {
	for _, t := range terms {
		var actual string
		switch t.Attr {
		case "id":
			actual = g.ID
		case "displayname", "name":
			actual = firstNonEmpty(g.DisplayName, g.Name)
		case "externalid":
			actual = g.ExternalID
		default:
			actual = ""
		}
		if !matchSCIMTerm(actual, t) {
			return false
		}
	}
	return true
}

func parseSCIMPagination(r *http.Request) (startIndex, count int) {
	startIndex = 1
	if v, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("startIndex"))); err == nil && v >= 1 {
		startIndex = v
	}
	count = 100
	if v, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("count"))); err == nil && v >= 0 {
		count = v
	}
	if count > 200 {
		count = 200
	}
	return startIndex, count
}

// ---------- SCIM 2.0 /Users Handlers ----------

func (h *Handler) handleSCIMListUsers(w http.ResponseWriter, r *http.Request) {
	tok := scimCallerFrom(r.Context())
	terms, err := parseSCIMFilter(r.URL.Query().Get("filter"))
	if err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidFilter", err.Error())
		return
	}
	users, err := h.Svc.Store.ListUsers(r.Context(), tok.OrgID)
	if err != nil {
		writeSCIMError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	matched := make([]User, 0, len(users))
	for _, u := range users {
		if u.Status == UserStatusErased {
			continue
		}
		if userMatchesSCIMFilter(&u, terms) {
			matched = append(matched, u)
		}
	}
	startIdx, count := parseSCIMPagination(r)
	total := len(matched)
	begin := startIdx - 1
	if begin > total {
		begin = total
	}
	end := begin + count
	if end > total {
		end = total
	}
	resources := make([]scimUserResource, 0, end-begin)
	for i := begin; i < end; i++ {
		resources = append(resources, h.userToSCIM(r.Context(), r, &matched[i]))
	}
	writeSCIMJSON(w, http.StatusOK, map[string]any{
		"schemas":      []string{SCIMSchemaListResponse},
		"totalResults": total,
		"startIndex":   startIdx,
		"itemsPerPage": len(resources),
		"Resources":    resources,
	})
}

func (h *Handler) handleSCIMCreateUser(w http.ResponseWriter, r *http.Request) {
	tok := scimCallerFrom(r.Context())
	var in scimUserResource
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", err.Error())
		return
	}
	username := strings.TrimSpace(in.UserName)
	if username == "" {
		writeSCIMError(w, http.StatusBadRequest, "invalidValue", "userName is required")
		return
	}
	if _, err := h.Svc.Store.GetUserByUsername(r.Context(), username); err == nil {
		writeSCIMError(w, http.StatusConflict, "uniqueness", fmt.Sprintf("userName %q already exists", username))
		return
	}
	if extID := strings.TrimSpace(in.ExternalID); extID != "" {
		if _, err := h.Svc.Store.GetUserByExternalID(r.Context(), tok.OrgID, extID); err == nil {
			writeSCIMError(w, http.StatusConflict, "uniqueness", fmt.Sprintf("externalId %q already exists in organization", extID))
			return
		}
	}

	u := &User{
		ID:           "usr_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16],
		OrgID:        tok.OrgID,
		Username:     username,
		Kind:         "USER",
		Status:       UserStatusActive,
		PasswordHash: "", // SCIM-provisioned users have no local plaintext password.
		Clearance:    ClearanceInternal,
		Attributes:   map[string]any{"scimManaged": true},
		CreatedAt:    time.Now().UTC(),
		UpdatedAt:    time.Now().UTC(),
	}
	applySCIMUserFields(u, &in)
	if err := h.Svc.Store.UpsertUser(r.Context(), u); err != nil {
		if refusedNameCode(err) != "" {
			writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
			return
		}
		if isUniqueViolation(err) {
			writeSCIMError(w, http.StatusConflict, "uniqueness", err.Error())
			return
		}
		writeSCIMError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	h.Svc.notifyIAM(r.Context(), "scim_user_created:"+u.Username)
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), tok.OrgID, "scim:"+tok.Name, "scim.user_created", "user", u.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{
		"username":   u.Username,
		"externalId": u.ExternalID,
		"status":     u.Status,
		"tokenId":    tok.ID,
	})
	res := h.userToSCIM(r.Context(), r, u)
	w.Header().Set("Location", res.Meta.Location)
	writeSCIMJSON(w, http.StatusCreated, res)
}

func (h *Handler) handleSCIMGetUser(w http.ResponseWriter, r *http.Request) {
	tok := scimCallerFrom(r.Context())
	u, err := h.Svc.Store.GetUser(r.Context(), chi.URLParam(r, "id"))
	if err != nil || u.OrgID != tok.OrgID || u.Status == UserStatusErased {
		writeSCIMError(w, http.StatusNotFound, "", "User not found")
		return
	}
	writeSCIMJSON(w, http.StatusOK, h.userToSCIM(r.Context(), r, u))
}

func (h *Handler) handleSCIMReplaceUser(w http.ResponseWriter, r *http.Request) {
	tok := scimCallerFrom(r.Context())
	u, err := h.Svc.Store.GetUser(r.Context(), chi.URLParam(r, "id"))
	if err != nil || u.OrgID != tok.OrgID || u.Status == UserStatusErased {
		writeSCIMError(w, http.StatusNotFound, "", "User not found")
		return
	}
	var in scimUserResource
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", err.Error())
		return
	}
	if strings.TrimSpace(in.UserName) == "" {
		writeSCIMError(w, http.StatusBadRequest, "invalidValue", "userName is required")
		return
	}
	if in.UserName != u.Username {
		if other, err := h.Svc.Store.GetUserByUsername(r.Context(), in.UserName); err == nil && other.ID != u.ID {
			writeSCIMError(w, http.StatusConflict, "uniqueness", fmt.Sprintf("userName %q already exists", in.UserName))
			return
		}
	}
	if extID := strings.TrimSpace(in.ExternalID); extID != "" && extID != u.ExternalID {
		if other, err := h.Svc.Store.GetUserByExternalID(r.Context(), tok.OrgID, extID); err == nil && other.ID != u.ID {
			writeSCIMError(w, http.StatusConflict, "uniqueness", fmt.Sprintf("externalId %q already exists", extID))
			return
		}
	}

	prevStatus := u.Status
	u.Email = ""
	u.Phone = ""
	applySCIMUserFields(u, &in)
	u.UpdatedAt = time.Now().UTC()
	if err := h.Svc.Store.UpsertUser(r.Context(), u); err != nil {
		if refusedNameCode(err) != "" {
			writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
			return
		}
		if isUniqueViolation(err) {
			writeSCIMError(w, http.StatusConflict, "uniqueness", err.Error())
			return
		}
		writeSCIMError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	revoked := 0
	if u.Status == UserStatusDisabled && prevStatus != UserStatusDisabled {
		revoked = h.Svc.revokeUserCredentialsImmediately(r.Context(), u.ID, "scim_user_disabled")
	}
	h.Svc.notifyIAM(r.Context(), "scim_user_updated:"+u.Username)
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), tok.OrgID, "scim:"+tok.Name, "scim.user_replaced", "user", u.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{
		"username":           u.Username,
		"status":             u.Status,
		"revokedCredentials": revoked,
		"tokenId":            tok.ID,
	})
	writeSCIMJSON(w, http.StatusOK, h.userToSCIM(r.Context(), r, u))
}

func (h *Handler) handleSCIMPatchUser(w http.ResponseWriter, r *http.Request) {
	tok := scimCallerFrom(r.Context())
	u, err := h.Svc.Store.GetUser(r.Context(), chi.URLParam(r, "id"))
	if err != nil || u.OrgID != tok.OrgID || u.Status == UserStatusErased {
		writeSCIMError(w, http.StatusNotFound, "", "User not found")
		return
	}
	var req scimPatchRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", err.Error())
		return
	}
	if len(req.Operations) == 0 {
		writeSCIMError(w, http.StatusBadRequest, "invalidValue", "Operations must not be empty")
		return
	}
	if u.Attributes == nil {
		u.Attributes = map[string]any{}
	}
	prevStatus := u.Status
	origUsername := u.Username
	origExternalID := u.ExternalID

	for _, op := range req.Operations {
		verb := strings.ToLower(strings.TrimSpace(op.Op))
		if verb != "add" && verb != "replace" && verb != "remove" {
			writeSCIMError(w, http.StatusBadRequest, "invalidValue", fmt.Sprintf("unsupported patch op %q", op.Op))
			return
		}
		if err := applySCIMUserPatchOp(u, verb, op.Path, op.Value); err != nil {
			writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
			return
		}
	}
	if u.Username != origUsername {
		if other, err := h.Svc.Store.GetUserByUsername(r.Context(), u.Username); err == nil && other.ID != u.ID {
			writeSCIMError(w, http.StatusConflict, "uniqueness", fmt.Sprintf("userName %q already exists", u.Username))
			return
		}
	}
	if u.ExternalID != "" && u.ExternalID != origExternalID {
		if other, err := h.Svc.Store.GetUserByExternalID(r.Context(), tok.OrgID, u.ExternalID); err == nil && other.ID != u.ID {
			writeSCIMError(w, http.StatusConflict, "uniqueness", fmt.Sprintf("externalId %q already exists", u.ExternalID))
			return
		}
	}
	u.UpdatedAt = time.Now().UTC()
	if err := h.Svc.Store.UpsertUser(r.Context(), u); err != nil {
		if refusedNameCode(err) != "" {
			writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
			return
		}
		if isUniqueViolation(err) {
			writeSCIMError(w, http.StatusConflict, "uniqueness", err.Error())
			return
		}
		writeSCIMError(w, http.StatusInternalServerError, "", err.Error())
		return
	}

	revoked := 0
	if u.Status == UserStatusDisabled && prevStatus != UserStatusDisabled {
		revoked = h.Svc.revokeUserCredentialsImmediately(r.Context(), u.ID, "scim_user_disabled")
	}
	h.Svc.notifyIAM(r.Context(), "scim_user_patched:"+u.Username)
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), tok.OrgID, "scim:"+tok.Name, "scim.user_patched", "user", u.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{
		"username":           u.Username,
		"status":             u.Status,
		"revokedCredentials": revoked,
		"tokenId":            tok.ID,
	})
	writeSCIMJSON(w, http.StatusOK, h.userToSCIM(r.Context(), r, u))
}

func applySCIMUserPatchOp(u *User, verb, rawPath string, rawVal json.RawMessage) error {
	path := normalizeSCIMAttrPath(rawPath)
	if path == "" {
		// Pathless PatchOp value object (common in Microsoft Entra ID and Okta).
		var kv map[string]json.RawMessage
		if err := json.Unmarshal(rawVal, &kv); err != nil {
			return fmt.Errorf("pathless patch op requires JSON object value: %w", err)
		}
		for k, v := range kv {
			if err := applySCIMUserPatchOp(u, verb, k, v); err != nil {
				return err
			}
		}
		return nil
	}

	// Nested enterprise extension object e.g. path == "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"
	if strings.EqualFold(strings.TrimSpace(rawPath), SCIMSchemaEnterpriseUser) {
		var ext map[string]json.RawMessage
		if err := json.Unmarshal(rawVal, &ext); err != nil {
			return err
		}
		for k, v := range ext {
			if err := applySCIMUserPatchOp(u, verb, k, v); err != nil {
				return err
			}
		}
		return nil
	}

	if verb == "remove" {
		switch path {
		case "externalid":
			u.ExternalID = ""
		case "emails", "emails.value":
			u.Email = ""
		case "phonenumbers", "phonenumbers.value":
			u.Phone = ""
		case "title", "department", "employeenumber", "costcenter", "organization", "division", "manager":
			delete(u.Attributes, canonicalAttrKey(path))
		}
		return nil
	}

	switch path {
	case "active":
		var b bool
		if err := json.Unmarshal(rawVal, &b); err != nil {
			// Some IdPs send "true"/"false" as string.
			var s string
			if serr := json.Unmarshal(rawVal, &s); serr == nil {
				if parsed, perr := strconv.ParseBool(strings.TrimSpace(s)); perr == nil {
					b = parsed
					err = nil
				}
			}
			if err != nil {
				return fmt.Errorf("invalid boolean for active: %w", err)
			}
		}
		if b {
			u.Status = UserStatusActive
		} else {
			u.Status = UserStatusDisabled
		}
	case "username":
		var s string
		if err := json.Unmarshal(rawVal, &s); err != nil || strings.TrimSpace(s) == "" {
			return errors.New("userName must be a non-empty string")
		}
		u.Username = strings.TrimSpace(s)
	case "externalid":
		var s string
		if err := json.Unmarshal(rawVal, &s); err != nil {
			return err
		}
		u.ExternalID = strings.TrimSpace(s)
	case "displayname", "name.formatted":
		var s string
		if err := json.Unmarshal(rawVal, &s); err != nil {
			return err
		}
		u.DisplayName = strings.TrimSpace(s)
	case "name.givenname":
		var s string
		if err := json.Unmarshal(rawVal, &s); err != nil {
			return err
		}
		u.Attributes["givenName"] = strings.TrimSpace(s)
	case "name.familyname":
		var s string
		if err := json.Unmarshal(rawVal, &s); err != nil {
			return err
		}
		u.Attributes["familyName"] = strings.TrimSpace(s)
	case "emails":
		var list []scimMultiVal
		if err := json.Unmarshal(rawVal, &list); err == nil {
			u.Email = pickPrimaryMultiVal(list)
			return nil
		}
		var s string
		if err := json.Unmarshal(rawVal, &s); err != nil {
			return err
		}
		u.Email = strings.TrimSpace(s)
	case "emails.value":
		var s string
		if err := json.Unmarshal(rawVal, &s); err != nil {
			return err
		}
		u.Email = strings.TrimSpace(s)
	case "phonenumbers":
		var list []scimMultiVal
		if err := json.Unmarshal(rawVal, &list); err == nil {
			u.Phone = pickPrimaryMultiVal(list)
			return nil
		}
		var s string
		if err := json.Unmarshal(rawVal, &s); err != nil {
			return err
		}
		u.Phone = strings.TrimSpace(s)
	case "phonenumbers.value":
		var s string
		if err := json.Unmarshal(rawVal, &s); err != nil {
			return err
		}
		u.Phone = strings.TrimSpace(s)
	case "title", "department", "employeenumber", "costcenter", "organization", "division":
		var s string
		if err := json.Unmarshal(rawVal, &s); err != nil {
			return err
		}
		u.Attributes[canonicalAttrKey(path)] = strings.TrimSpace(s)
	case "manager", "manager.value":
		var s string
		if err := json.Unmarshal(rawVal, &s); err == nil {
			u.Attributes["manager"] = strings.TrimSpace(s)
			return nil
		}
		var obj struct {
			Value string `json:"value"`
		}
		if err := json.Unmarshal(rawVal, &obj); err != nil {
			return err
		}
		u.Attributes["manager"] = strings.TrimSpace(obj.Value)
	}
	return nil
}

func canonicalAttrKey(lower string) string {
	switch lower {
	case "employeenumber":
		return "employeeNumber"
	case "costcenter":
		return "costCenter"
	default:
		return lower
	}
}

func (h *Handler) handleSCIMDeleteUser(w http.ResponseWriter, r *http.Request) {
	tok := scimCallerFrom(r.Context())
	u, err := h.Svc.Store.GetUser(r.Context(), chi.URLParam(r, "id"))
	if err != nil || u.OrgID != tok.OrgID || u.Status == UserStatusErased {
		writeSCIMError(w, http.StatusNotFound, "", "User not found")
		return
	}
	// Soft-disable user to preserve immutable compliance audit attribution, and immediately revoke all active tokens.
	u.Status = UserStatusDisabled
	u.UpdatedAt = time.Now().UTC()
	if err := h.Svc.Store.UpsertUser(r.Context(), u); err != nil {
		writeSCIMError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	revoked := h.Svc.revokeUserCredentialsImmediately(r.Context(), u.ID, "scim_user_deleted")
	h.Svc.notifyIAM(r.Context(), "scim_user_disabled:"+u.Username)
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), tok.OrgID, "scim:"+tok.Name, "scim.user_deactivated", "user", u.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{
		"username":           u.Username,
		"revokedCredentials": revoked,
		"tokenId":            tok.ID,
	})
	w.WriteHeader(http.StatusNoContent)
}

// ---------- SCIM 2.0 /Groups Handlers ----------

func (h *Handler) handleSCIMListGroups(w http.ResponseWriter, r *http.Request) {
	tok := scimCallerFrom(r.Context())
	terms, err := parseSCIMFilter(r.URL.Query().Get("filter"))
	if err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidFilter", err.Error())
		return
	}
	groups, err := h.Svc.Store.ListGroups(r.Context(), tok.OrgID)
	if err != nil {
		writeSCIMError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	matched := make([]Group, 0, len(groups))
	for _, g := range groups {
		if groupMatchesSCIMFilter(&g, terms) {
			matched = append(matched, g)
		}
	}
	startIdx, count := parseSCIMPagination(r)
	total := len(matched)
	begin := startIdx - 1
	if begin > total {
		begin = total
	}
	end := begin + count
	if end > total {
		end = total
	}
	resources := make([]scimGroupResource, 0, end-begin)
	for i := begin; i < end; i++ {
		resources = append(resources, h.groupToSCIM(r.Context(), r, &matched[i]))
	}
	writeSCIMJSON(w, http.StatusOK, map[string]any{
		"schemas":      []string{SCIMSchemaListResponse},
		"totalResults": total,
		"startIndex":   startIdx,
		"itemsPerPage": len(resources),
		"Resources":    resources,
	})
}

func (h *Handler) handleSCIMCreateGroup(w http.ResponseWriter, r *http.Request) {
	tok := scimCallerFrom(r.Context())
	var in scimGroupResource
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", err.Error())
		return
	}
	display := strings.TrimSpace(in.DisplayName)
	if display == "" {
		writeSCIMError(w, http.StatusBadRequest, "invalidValue", "displayName is required")
		return
	}
	slug := slugifySCIMGroupName(display)
	if _, err := h.Svc.Store.GetGroupByName(r.Context(), tok.OrgID, slug); err == nil {
		writeSCIMError(w, http.StatusConflict, "uniqueness", fmt.Sprintf("group %q already exists", display))
		return
	}
	if extID := strings.TrimSpace(in.ExternalID); extID != "" {
		if _, err := h.Svc.Store.GetGroupByExternalID(r.Context(), tok.OrgID, extID); err == nil {
			writeSCIMError(w, http.StatusConflict, "uniqueness", fmt.Sprintf("group externalId %q already exists", extID))
			return
		}
	}

	memberIDs, err := h.validateOrgMemberIDs(r.Context(), tok.OrgID, in.Members)
	if err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
		return
	}
	g := &Group{
		ID:          "grp_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16],
		OrgID:       tok.OrgID,
		Name:        slug,
		DisplayName: display,
		Path:        "/" + slug,
		Clearance:   ClearanceInternal,
		ExternalID:  strings.TrimSpace(in.ExternalID),
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	if err := h.Svc.Store.UpsertGroup(r.Context(), g); err != nil {
		if refusedNameCode(err) != "" {
			writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
			return
		}
		if isUniqueViolation(err) {
			writeSCIMError(w, http.StatusConflict, "uniqueness", err.Error())
			return
		}
		writeSCIMError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	if len(memberIDs) > 0 {
		if err := h.Svc.Store.SetGroupMembers(r.Context(), g.ID, memberIDs); err != nil {
			writeSCIMError(w, http.StatusInternalServerError, "", err.Error())
			return
		}
	}
	h.Svc.notifyIAM(r.Context(), "scim_group_created:"+g.Name)
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), tok.OrgID, "scim:"+tok.Name, "scim.group_created", "group", g.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{
		"name":        g.Name,
		"displayName": g.DisplayName,
		"memberCount": len(memberIDs),
		"tokenId":     tok.ID,
	})
	res := h.groupToSCIM(r.Context(), r, g)
	w.Header().Set("Location", res.Meta.Location)
	writeSCIMJSON(w, http.StatusCreated, res)
}

func (h *Handler) handleSCIMGetGroup(w http.ResponseWriter, r *http.Request) {
	tok := scimCallerFrom(r.Context())
	g, err := h.Svc.Store.GetGroup(r.Context(), chi.URLParam(r, "id"))
	if err != nil || g.OrgID != tok.OrgID {
		writeSCIMError(w, http.StatusNotFound, "", "Group not found")
		return
	}
	writeSCIMJSON(w, http.StatusOK, h.groupToSCIM(r.Context(), r, g))
}

func (h *Handler) handleSCIMReplaceGroup(w http.ResponseWriter, r *http.Request) {
	tok := scimCallerFrom(r.Context())
	g, err := h.Svc.Store.GetGroup(r.Context(), chi.URLParam(r, "id"))
	if err != nil || g.OrgID != tok.OrgID {
		writeSCIMError(w, http.StatusNotFound, "", "Group not found")
		return
	}
	var in scimGroupResource
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", err.Error())
		return
	}
	display := strings.TrimSpace(in.DisplayName)
	if display == "" {
		writeSCIMError(w, http.StatusBadRequest, "invalidValue", "displayName is required")
		return
	}
	slug := slugifySCIMGroupName(display)
	if slug != g.Name {
		if other, err := h.Svc.Store.GetGroupByName(r.Context(), tok.OrgID, slug); err == nil && other.ID != g.ID {
			writeSCIMError(w, http.StatusConflict, "uniqueness", fmt.Sprintf("group %q already exists", display))
			return
		}
	}
	memberIDs, err := h.validateOrgMemberIDs(r.Context(), tok.OrgID, in.Members)
	if err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
		return
	}
	g.Name = slug
	g.DisplayName = display
	g.ExternalID = strings.TrimSpace(in.ExternalID)
	g.UpdatedAt = time.Now().UTC()
	if err := h.Svc.Store.UpsertGroup(r.Context(), g); err != nil {
		if refusedNameCode(err) != "" {
			writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
			return
		}
		writeSCIMError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	if err := h.Svc.Store.SetGroupMembers(r.Context(), g.ID, memberIDs); err != nil {
		writeSCIMError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	h.Svc.notifyIAM(r.Context(), "scim_group_updated:"+g.Name)
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), tok.OrgID, "scim:"+tok.Name, "scim.group_replaced", "group", g.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{
		"displayName": g.DisplayName,
		"memberCount": len(memberIDs),
		"tokenId":     tok.ID,
	})
	writeSCIMJSON(w, http.StatusOK, h.groupToSCIM(r.Context(), r, g))
}

var scimMemberFilterValRe = regexp.MustCompile(`(?i)members\[\s*value\s+eq\s+(?:"([^"]+)"|'([^']+)'|([^\s\]]+))\s*\]`)

func (h *Handler) handleSCIMPatchGroup(w http.ResponseWriter, r *http.Request) {
	tok := scimCallerFrom(r.Context())
	g, err := h.Svc.Store.GetGroup(r.Context(), chi.URLParam(r, "id"))
	if err != nil || g.OrgID != tok.OrgID {
		writeSCIMError(w, http.StatusNotFound, "", "Group not found")
		return
	}
	var req scimPatchRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", err.Error())
		return
	}
	if len(req.Operations) == 0 {
		writeSCIMError(w, http.StatusBadRequest, "invalidValue", "Operations must not be empty")
		return
	}

	curUsers, err := h.Svc.Store.ListGroupMembers(r.Context(), g.ID)
	if err != nil {
		writeSCIMError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	memberSet := make([]string, 0, len(curUsers))
	for _, u := range curUsers {
		memberSet = append(memberSet, u.ID)
	}
	membersChanged := false

	for _, op := range req.Operations {
		verb := strings.ToLower(strings.TrimSpace(op.Op))
		if verb != "add" && verb != "replace" && verb != "remove" {
			writeSCIMError(w, http.StatusBadRequest, "invalidValue", fmt.Sprintf("unsupported patch op %q", op.Op))
			return
		}
		rawPath := strings.TrimSpace(op.Path)
		normPath := normalizeSCIMAttrPath(rawPath)

		if rawPath == "" {
			var kv map[string]json.RawMessage
			if err := json.Unmarshal(op.Value, &kv); err != nil {
				writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
				return
			}
			for k, v := range kv {
				switch strings.ToLower(k) {
				case "displayname":
					var s string
					if err := json.Unmarshal(v, &s); err == nil && strings.TrimSpace(s) != "" {
						g.DisplayName = strings.TrimSpace(s)
						g.Name = slugifySCIMGroupName(g.DisplayName)
					}
				case "externalid":
					var s string
					if err := json.Unmarshal(v, &s); err == nil {
						g.ExternalID = strings.TrimSpace(s)
					}
				case "members":
					ids, perr := parseSCIMMemberRefs(v)
					if perr != nil {
						writeSCIMError(w, http.StatusBadRequest, "invalidValue", perr.Error())
						return
					}
					valid, verr := h.validateOrgMemberIDStrings(r.Context(), tok.OrgID, ids)
					if verr != nil {
						writeSCIMError(w, http.StatusBadRequest, "invalidValue", verr.Error())
						return
					}
					memberSet = applyMemberPatch(memberSet, verb, valid)
					membersChanged = true
				}
			}
			continue
		}

		// Handle members[value eq "<userId>"] remove syntax.
		if m := scimMemberFilterValRe.FindStringSubmatch(rawPath); m != nil && verb == "remove" {
			target := firstNonEmpty(m[1], m[2], m[3])
			memberSet = applyMemberPatch(memberSet, "remove", []string{target})
			membersChanged = true
			continue
		}

		switch normPath {
		case "displayname":
			var s string
			if err := json.Unmarshal(op.Value, &s); err != nil || strings.TrimSpace(s) == "" {
				writeSCIMError(w, http.StatusBadRequest, "invalidValue", "displayName must be non-empty")
				return
			}
			g.DisplayName = strings.TrimSpace(s)
			g.Name = slugifySCIMGroupName(g.DisplayName)
		case "externalid":
			if verb == "remove" {
				g.ExternalID = ""
			} else {
				var s string
				if err := json.Unmarshal(op.Value, &s); err != nil {
					writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
					return
				}
				g.ExternalID = strings.TrimSpace(s)
			}
		case "members":
			if verb == "remove" && len(op.Value) == 0 {
				memberSet = nil
				membersChanged = true
				continue
			}
			ids, perr := parseSCIMMemberRefs(op.Value)
			if perr != nil {
				writeSCIMError(w, http.StatusBadRequest, "invalidValue", perr.Error())
				return
			}
			if verb != "remove" {
				valid, verr := h.validateOrgMemberIDStrings(r.Context(), tok.OrgID, ids)
				if verr != nil {
					writeSCIMError(w, http.StatusBadRequest, "invalidValue", verr.Error())
					return
				}
				ids = valid
			}
			memberSet = applyMemberPatch(memberSet, verb, ids)
			membersChanged = true
		}
	}

	g.UpdatedAt = time.Now().UTC()
	if err := h.Svc.Store.UpsertGroup(r.Context(), g); err != nil {
		if refusedNameCode(err) != "" {
			writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
			return
		}
		if isUniqueViolation(err) {
			writeSCIMError(w, http.StatusConflict, "uniqueness", err.Error())
			return
		}
		writeSCIMError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	if membersChanged {
		if err := h.Svc.Store.SetGroupMembers(r.Context(), g.ID, memberSet); err != nil {
			writeSCIMError(w, http.StatusInternalServerError, "", err.Error())
			return
		}
	}
	h.Svc.notifyIAM(r.Context(), "scim_group_patched:"+g.Name)
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), tok.OrgID, "scim:"+tok.Name, "scim.group_patched", "group", g.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{
		"displayName": g.DisplayName,
		"memberCount": len(memberSet),
		"tokenId":     tok.ID,
	})
	writeSCIMJSON(w, http.StatusOK, h.groupToSCIM(r.Context(), r, g))
}

func (h *Handler) handleSCIMDeleteGroup(w http.ResponseWriter, r *http.Request) {
	tok := scimCallerFrom(r.Context())
	g, err := h.Svc.Store.GetGroup(r.Context(), chi.URLParam(r, "id"))
	if err != nil || g.OrgID != tok.OrgID {
		writeSCIMError(w, http.StatusNotFound, "", "Group not found")
		return
	}
	if err := h.Svc.Store.DeleteGroup(r.Context(), g.ID); err != nil {
		writeSCIMError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	h.Svc.notifyIAM(r.Context(), "scim_group_deleted:"+g.Name)
	h.Svc.updateOpenFGA(r.Context())
	h.Svc.audit(r.Context(), tok.OrgID, "scim:"+tok.Name, "scim.group_deleted", "group", g.ID, "SUCCESS", clientIP(r), r.UserAgent(), map[string]any{
		"name":    g.Name,
		"tokenId": tok.ID,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) validateOrgMemberIDs(ctx context.Context, orgID string, members []scimMemberRef) ([]string, error) {
	raw := make([]string, 0, len(members))
	for _, m := range members {
		if id := strings.TrimSpace(m.Value); id != "" {
			raw = append(raw, id)
		}
	}
	return h.validateOrgMemberIDStrings(ctx, orgID, raw)
}

func (h *Handler) validateOrgMemberIDStrings(ctx context.Context, orgID string, ids []string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		u, err := h.Svc.Store.GetUser(ctx, id)
		if err != nil || u.OrgID != orgID {
			return nil, fmt.Errorf("member user %q not found in organization %q", id, orgID)
		}
		seen[id] = true
		out = append(out, u.ID)
	}
	return out, nil
}

func parseSCIMMemberRefs(raw json.RawMessage) ([]string, error) {
	var list []scimMemberRef
	if err := json.Unmarshal(raw, &list); err == nil {
		out := make([]string, 0, len(list))
		for _, m := range list {
			if id := strings.TrimSpace(m.Value); id != "" {
				out = append(out, id)
			}
		}
		return out, nil
	}
	var single scimMemberRef
	if err := json.Unmarshal(raw, &single); err == nil && strings.TrimSpace(single.Value) != "" {
		return []string{strings.TrimSpace(single.Value)}, nil
	}
	var strList []string
	if err := json.Unmarshal(raw, &strList); err == nil {
		return strList, nil
	}
	return nil, errors.New("invalid members value in SCIM PatchOp")
}

func applyMemberPatch(current []string, verb string, delta []string) []string {
	switch verb {
	case "replace":
		return append([]string(nil), delta...)
	case "add":
		out := append([]string(nil), current...)
		for _, id := range delta {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
		return out
	case "remove":
		out := make([]string, 0, len(current))
		for _, id := range current {
			if !slices.Contains(delta, id) {
				out = append(out, id)
			}
		}
		return out
	default:
		return current
	}
}

var nonSlugSCIMRe = regexp.MustCompile(`[^a-z0-9_.-]+`)

func slugifySCIMGroupName(display string) string {
	s := strings.ToLower(strings.TrimSpace(display))
	s = nonSlugSCIMRe.ReplaceAllString(s, "_")
	s = strings.Trim(s, "_-.")
	if s == "" {
		return "group_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
	}
	return s
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate key") || strings.Contains(msg, "23505") || strings.Contains(msg, "unique constraint")
}
