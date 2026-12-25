package iam

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// rejectingStore does not erase one category, like a database that refuses a statement, until it is repaired.
type rejectingStore struct {
	*MemStore
	category string
}

func (s *rejectingStore) EraseOrganizationData(ctx context.Context, orgID string) OrganizationErasure {
	out := s.MemStore.EraseOrganizationData(ctx, orgID)
	if s.category != "" {
		delete(out.Erased, s.category)
		out.Failed = append(out.Failed, ErasureFailure{Category: s.category, Reason: "permission denied"})
	}
	return out
}

// An organization whose data is not completely erased keeps its status and gets no receipt. The answer lists what is
// erased and what is left, and offboarding can be run again.
func TestOffboardingStaysOpenWhileDataIsLeft(t *testing.T) {
	ctx := context.Background()
	svc, _, srv, mem := newTestIAM(t)
	store := &rejectingStore{MemStore: mem}
	svc.Store = store
	admin := tokenFor(t, svc, "alice")
	for _, status := range []string{OrgStatusActive, OrgStatusSuspended} {
		t.Run(status, func(t *testing.T) {
			org := "org-left-" + strings.ToLower(status)
			if r := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/organizations/onboard", admin,
				`{"id":"`+org+`","name":"`+org+`","adminUsername":"admin_`+org+`","adminPassword":"Password@2026"}`); r.Status != http.StatusCreated {
				t.Fatalf("onboard: %d %v", r.Status, r.Body)
			}
			if status == OrgStatusSuspended {
				if r := callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/organizations/"+org+"/suspend", admin, `{"reason":"contract ended"}`); r.Status != http.StatusOK {
					t.Fatalf("suspend: %d %v", r.Status, r.Body)
				}
			}
			before, err := mem.GetOrganization(ctx, org)
			if err != nil {
				t.Fatal(err)
			}
			offboard := func() apiReply {
				return callAPI(t, http.MethodPost, srv.URL+"/api/v1/iam/organizations/"+org+"/offboard", admin,
					`{"confirmOrgId":"`+org+`","justification":"contract ended"}`)
			}

			store.category = "groups"
			r := offboard()
			if r.Status != http.StatusInternalServerError || r.Body["errorCode"] != "ORG_OFFBOARD_INCOMPLETE" {
				t.Fatalf("with data left: %d %v", r.Status, r.Body)
			}
			if msg, _ := r.Body["message"].(string); !strings.Contains(msg, "groups") {
				t.Errorf("the message does not name what is left: %q", msg)
			}
			details, _ := r.Body["details"].(map[string]any)
			erased, _ := details["erased"].(map[string]any)
			if erased["users"] != 1.0 {
				t.Errorf("erased = %v, want the administrator among them", erased)
			}
			if _, ok := erased["groups"]; ok {
				t.Errorf("groups are listed as erased: %v", erased)
			}
			if want := []any{map[string]any{"category": "groups", "reason": "permission denied"}}; !reflect.DeepEqual(details["failed"], want) {
				t.Errorf("failed = %v, want %v", details["failed"], want)
			}
			after, err := mem.GetOrganization(ctx, org)
			if err != nil {
				t.Fatal(err)
			}
			after.UpdatedAt = before.UpdatedAt
			if !reflect.DeepEqual(after, before) {
				t.Errorf("the organization changed:\n%+v\n%+v", after, before)
			}
			if got := lifecycleActions(t, mem, org); slices.Contains(got, "OFFBOARD") {
				t.Errorf("receipts %v, want none for offboarding", got)
			}
			if got := offboardOutcomes(t, mem, org); !slices.Equal(got, []string{"FAILED"}) {
				t.Errorf("audited outcomes %v, want FAILED", got)
			}

			store.category = ""
			if r := offboard(); r.Status != http.StatusOK {
				t.Fatalf("run again: %d %v", r.Status, r.Body)
			}
			if o, _ := mem.GetOrganization(ctx, org); o.Status != OrgStatusOffboarded || o.OffboardedAt == nil {
				t.Errorf("after the second run: %+v", o)
			}
			if got := lifecycleActions(t, mem, org); !slices.Contains(got, "OFFBOARD") {
				t.Errorf("receipts %v, want one for offboarding", got)
			}
		})
	}
}

func lifecycleActions(t *testing.T, store Store, org string) (out []string) {
	t.Helper()
	receipts, err := store.ListOrganizationLifecycleReceipts(context.Background(), org, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range receipts {
		out = append(out, r.Action)
	}
	return out
}

func offboardOutcomes(t *testing.T, mem *MemStore, org string) (out []string) {
	t.Helper()
	for _, l := range mem.audits {
		if l.OrgID == org && l.Action == "org.offboard" {
			out = append(out, l.Outcome)
		}
	}
	return out
}

// The in-memory store erases all it holds of an organization, in the categories that the PostgreSQL store reports,
// and nothing of the others. What must be kept is listed here.
func TestMemStoreErasesEverythingOfAnOrganization(t *testing.T) {
	ctx := context.Background()
	mem := NewMemStore()
	soon := time.Now().Add(time.Hour)
	platformRole := "role-platform"
	mem.roles[platformRole] = Role{ID: platformRole, OrgID: platformOrgID, Name: "auditor"}
	seed := func(org string) {
		id := func(kind string) string { return org + "-" + kind }
		mem.orgs[org] = Organization{ID: org, Status: OrgStatusActive}
		mem.groups[id("group")] = Group{ID: id("group"), OrgID: org}
		mem.users[id("user")] = User{ID: id("user"), OrgID: org}
		mem.userGroups[id("user")] = []string{id("group")}
		mem.roles[id("role")] = Role{ID: id("role"), OrgID: org}
		mem.roleAssigns = append(mem.roleAssigns,
			RoleAssignment{RoleID: id("role"), SubjectType: "group", SubjectID: id("group")},
			RoleAssignment{RoleID: platformRole, SubjectType: "user", SubjectID: id("user")})
		mem.grants[id("grant")] = PermissionGrant{ID: id("grant"), OrgID: org}
		mem.markings[id("marking")] = Marking{ID: id("marking"), OrgID: org}
		mem.markingAssigns = append(mem.markingAssigns, MarkingAssignment{MarkingID: id("marking"), OrgID: org, SubjectType: "user", SubjectID: id("user")})
		mem.apps[id("app")] = Application{ClientID: id("app"), OrgID: org}
		mem.authCodes[id("code")] = AuthCode{Code: id("code"), ClientID: id("app"), UserID: id("user"), ExpiresAt: soon}
		mem.deviceCodes[id("device")] = DeviceCode{DeviceCode: id("device"), ClientID: id("app"), ExpiresAt: soon}
		mem.idps[id("idp")] = IdentityProvider{ID: id("idp"), OrgID: org}
		mem.fedStates[id("state")] = FederationState{State: id("state"), ProviderID: id("idp"), ExpiresAt: soon}
		mem.identities[id("idp")+"|subject"] = UserIdentity{ProviderID: id("idp"), ExternalSubject: "subject", UserID: id("user")}
		mem.sessions[id("session")] = Session{ID: id("session"), OrgID: org, UserID: id("user")}
		mem.pats[id("pat")] = PersonalAccessToken{ID: id("pat"), OrgID: org, UserID: id("user")}
		mem.scimTokens[id("scim")] = SCIMToken{ID: id("scim"), OrgID: org}
		mem.orgQuotas[org] = OrganizationQuota{OrgID: org}
		if _, err := mem.ConsumeSAMLAssertion(ctx, org, id("idp"), "assertion", id("user"), soon); err != nil {
			t.Fatal(err)
		}
		mem.revoked[id("jti")] = RevokedToken{JTI: id("jti"), UserID: id("user"), ExpiresAt: soon}
		mem.audits = append(mem.audits, AuditLog{OrgID: org})
		mem.orgReceipts = append(mem.orgReceipts, OrganizationLifecycleReceipt{OrgID: org, Action: "ONBOARD"})
	}
	seed("gone")
	seed("stays")
	kept := []string{
		"orgs",        // the offboarded organization itself
		"revoked",     // the tokens stay revoked until they expire
		"audits",      // audit ledger
		"orgReceipts", // lifecycle receipts
	}
	count := func(org string) map[string]int {
		out := map[string]int{}
		v := reflect.ValueOf(mem).Elem()
		for i := range v.NumField() {
			name := v.Type().Field(i).Name
			if k := v.Field(i).Kind(); k != reflect.Map && k != reflect.Slice || slices.Contains(kept, name) {
				continue
			}
			if n := strings.Count(fmt.Sprintf("%v", v.Field(i)), org); n > 0 {
				out[name] = n
			}
		}
		return out
	}
	others := count("stays")
	if len(others) < 15 {
		t.Fatalf("only %v are seeded", others)
	}

	erasure := mem.EraseOrganizationData(ctx, "gone")
	if !erasure.Complete() {
		t.Errorf("not erased: %v", erasure.Failed)
	}
	if left := count("gone"); len(left) != 0 {
		t.Errorf("left of the organization: %v", left)
	}
	if got := count("stays"); !reflect.DeepEqual(got, others) {
		t.Errorf("of the other organization: %v, want %v", got, others)
	}
	if erasure.Erased["users"] != 1 || erasure.Erased["roleAssignments"] != 2 || erasure.Erased["quotas"] != 1 {
		t.Errorf("erased = %v", erasure.Erased)
	}
}
