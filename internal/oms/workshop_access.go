package oms

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/compassguard"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/httpx"
	"github.com/acme/ontology/internal/spec"
)

// PrincipalSatisfiesWorkshopAccess checks whether p meets all required CBAC markings and
// at least one allowed group or role declared on a WorkshopApp or WorkshopPage.
// An empty or nil policy allows every authenticated user who already has ontology access.
func PrincipalSatisfiesWorkshopAccess(p auth.Principal, pol *spec.WorkshopAccessPolicy) bool {
	if pol == nil || !pol.IsRestricted() {
		return true
	}
	// Mandatory CBAC markings are strictly enforced as a full intersection (no group/role bypass).
	if len(pol.RequiredMarkings) > 0 {
		held := make(map[string]bool, len(p.Markings))
		for _, m := range p.Markings {
			held[strings.TrimSpace(m)] = true
		}
		for _, req := range pol.RequiredMarkings {
			if !held[strings.TrimSpace(req)] {
				return false
			}
		}
	}
	if len(pol.AllowedGroups) == 0 && len(pol.AllowedRoles) == 0 {
		return true
	}
	for _, g := range pol.AllowedGroups {
		if slices.Contains(p.Groups, g) {
			return true
		}
	}
	for _, r := range pol.AllowedRoles {
		if slices.Contains(p.Roles, r) {
			return true
		}
	}
	return false
}

// FilterWorkshopAppForPrincipal clones app and strips any pages the principal cannot access.
// Returns (nil, false) when the app itself is forbidden or when all declared pages are filtered out.
func FilterWorkshopAppForPrincipal(p auth.Principal, app *spec.WorkshopApp) (*spec.WorkshopApp, bool) {
	if app == nil {
		return nil, false
	}
	if !PrincipalSatisfiesWorkshopAccess(p, app.Access) {
		return nil, false
	}
	cp := *app
	if len(app.Pages) > 0 {
		visible := make([]spec.WorkshopPage, 0, len(app.Pages))
		for _, pg := range app.Pages {
			if PrincipalSatisfiesWorkshopAccess(p, pg.Access) {
				visible = append(visible, pg)
			}
		}
		if len(visible) == 0 {
			return nil, false
		}
		cp.Pages = visible
	}
	return &cp, true
}

// FilterObjectViewForPrincipal clones ov and strips any ObjectViewTab whose access policy
// the principal does not satisfy. Top-level legacy blocks remain untouched.
func FilterObjectViewForPrincipal(p auth.Principal, ov *spec.ObjectView) *spec.ObjectView {
	if ov == nil {
		return nil
	}
	cp := *ov
	if len(ov.Tabs) > 0 {
		visible := make([]spec.ObjectViewTab, 0, len(ov.Tabs))
		for _, tab := range ov.Tabs {
			if PrincipalSatisfiesWorkshopAccess(p, tab.Access) {
				visible = append(visible, tab)
			}
		}
		cp.Tabs = visible
	}
	return &cp
}

// FilterCompiledWorkshopApps returns a shallow clone of ont whose WorkshopApps and ObjectViews
// contain only apps, pages, and ObjectView tabs visible to p, plus a short deterministic
// fingerprint for ETag isolation.
func FilterCompiledWorkshopApps(p auth.Principal, ont *spec.CompiledOntology) (*spec.CompiledOntology, string) {
	return FilterCompiledWorkshopAppsWithCompass(p, ont, nil, compassguard.Subject{})
}

// FilterCompiledWorkshopAppsWithCompass applies WorkshopApp/ObjectViewTab access policies and
// Compass folder effectiveMarkings / trash enforcement (when snap is non-nil).
func FilterCompiledWorkshopAppsWithCompass(
	p auth.Principal,
	ont *spec.CompiledOntology,
	snap *compassguard.Snapshot,
	subj compassguard.Subject,
) (*spec.CompiledOntology, string) {
	if ont == nil || (len(ont.WorkshopApps) == 0 && len(ont.ObjectViews) == 0) {
		return ont, "all"
	}
	names := make([]string, 0, len(ont.WorkshopApps))
	for name := range ont.WorkshopApps {
		names = append(names, name)
	}
	sort.Strings(names)

	filtered := make(map[string]*spec.WorkshopApp, len(ont.WorkshopApps))
	h := sha256.New()
	for _, name := range names {
		if snap != nil {
			if dec := snap.Evaluate(subj, compassguard.KindWorkshopApp, ont.APIName, name, ""); !dec.Allowed {
				continue
			}
		}
		if app, ok := FilterWorkshopAppForPrincipal(p, ont.WorkshopApps[name]); ok {
			filtered[name] = app
			_, _ = h.Write([]byte(name))
			_, _ = h.Write([]byte{':'})
			for _, pg := range app.Pages {
				_, _ = h.Write([]byte(pg.ID))
				_, _ = h.Write([]byte{','})
			}
			_, _ = h.Write([]byte{';'})
		}
	}

	viewNames := make([]string, 0, len(ont.ObjectViews))
	for vn := range ont.ObjectViews {
		viewNames = append(viewNames, vn)
	}
	sort.Strings(viewNames)
	filteredViews := make(map[string]*spec.ObjectView, len(ont.ObjectViews))
	for _, vn := range viewNames {
		fv := FilterObjectViewForPrincipal(p, ont.ObjectViews[vn])
		if fv == nil {
			continue
		}
		filteredViews[vn] = fv
		if len(ont.ObjectViews[vn].Tabs) > 0 {
			_, _ = h.Write([]byte("ov:"))
			_, _ = h.Write([]byte(vn))
			_, _ = h.Write([]byte{':'})
			for _, tab := range fv.Tabs {
				_, _ = h.Write([]byte(tab.ID))
				_, _ = h.Write([]byte{','})
			}
			_, _ = h.Write([]byte{';'})
		}
	}

	cp := *ont
	if len(ont.WorkshopApps) > 0 {
		cp.WorkshopApps = filtered
	}
	if len(ont.ObjectViews) > 0 {
		cp.ObjectViews = filteredViews
	}
	return &cp, hex.EncodeToString(h.Sum(nil))[:12]
}

func (h *Handler) listWorkshopApps(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p := principalFrom(r)
	includeAll := strings.EqualFold(r.URL.Query().Get("includeRestrictedApps"), "true") && (h.isOwner(r) || strings.EqualFold(p.Kind, "SERVICE"))
	var snap *compassguard.Snapshot
	if !strings.EqualFold(p.Kind, "SERVICE") {
		if g := h.compassGuard(); g != nil {
			snap, _ = g.LoadSnapshot(r.Context(), compassguard.KindWorkshopApp)
		}
	}
	subj := h.compassSubject(r)

	names := make([]string, 0, len(c.WorkshopApps))
	for k := range c.WorkshopApps {
		names = append(names, k)
	}
	sort.Strings(names)

	apps := make([]*spec.WorkshopApp, 0, len(names))
	for _, name := range names {
		raw := c.WorkshopApps[name]
		if snap != nil {
			if dec := snap.Evaluate(subj, compassguard.KindWorkshopApp, c.APIName, name, ""); !dec.Allowed {
				continue
			}
		}
		if includeAll {
			cp := *raw
			apps = append(apps, &cp)
			continue
		}
		if visible, ok := FilterWorkshopAppForPrincipal(p, raw); ok {
			apps = append(apps, visible)
		}
	}
	setVersionHeader(w, c.Version)
	w.Header().Add("Vary", "Authorization")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"ontology":        c.APIName,
		"ontologyVersion": c.Version,
		"workshopApps":    apps,
	})
}

func (h *Handler) getWorkshopApp(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadForRead(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	appName := chi.URLParam(r, "appName")
	raw, exists := c.WorkshopApps[appName]
	if !exists || raw == nil {
		httpx.WriteError(w, r, apperr.NotFound("workshop app %q not found", appName))
		return
	}
	p := principalFrom(r)
	if !strings.EqualFold(p.Kind, "SERVICE") {
		if g := h.compassGuard(); g != nil {
			dec, cerr := g.Evaluate(r.Context(), h.compassSubject(r), compassguard.KindWorkshopApp, c.APIName, appName, "")
			if cerr != nil {
				httpx.WriteError(w, r, cerr)
				return
			}
			if !dec.Allowed {
				httpx.WriteError(w, r, dec.Err())
				return
			}
		}
	}
	includeAll := strings.EqualFold(r.URL.Query().Get("includeRestrictedApps"), "true") && (h.isOwner(r) || strings.EqualFold(p.Kind, "SERVICE"))
	if includeAll {
		cp := *raw
		setVersionHeader(w, c.Version)
		httpx.WriteJSON(w, http.StatusOK, &cp)
		return
	}
	visible, ok := FilterWorkshopAppForPrincipal(p, raw)
	if !ok {
		httpx.WriteError(w, r, apperr.New(http.StatusForbidden, "APP_ACCESS_DENIED",
			"you do not satisfy the access policy for workshop app %q", appName))
		return
	}
	setVersionHeader(w, c.Version)
	w.Header().Add("Vary", "Authorization")
	httpx.WriteJSON(w, http.StatusOK, visible)
}
