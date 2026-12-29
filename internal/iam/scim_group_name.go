package iam

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// A directory knows its groups by display name. OpenFGA, clearances and shares know them by Group.Name, so whatever refers
// to a group is lost when its name changes. The functions here choose the name when a group is created or gets another
// display name. Other updates must not touch it: an administrator may have changed it.

// errSCIMGroupExists means that another group of the organization has the same display name.
var errSCIMGroupExists = errors.New("already exists")

var (
	notInGroupNames = regexp.MustCompile(`[^\p{L}\p{M}\p{N}_.-]+`)
	letterOrNumber  = regexp.MustCompile(`[\p{L}\p{N}]`)
)

// renameSCIMGroup gives g the display name, and a name that follows from it if that is another display name than before.
func (h *Handler) renameSCIMGroup(ctx context.Context, g *Group, display string) error {
	if comparableDisplayName(display) != comparableDisplayName(displayNameInSCIM(g)) {
		name, err := h.newSCIMGroupName(ctx, g.OrgID, g.ID, display)
		if err != nil {
			return err
		}
		g.Name = name
	}
	g.DisplayName = display
	return nil
}

// newSCIMGroupName returns the name for a group with the display name. id is the ID of the group, or "" if it is new.
func (h *Handler) newSCIMGroupName(ctx context.Context, orgID, id, display string) (string, error) {
	groups, err := h.Svc.Store.ListGroups(ctx, orgID)
	if err != nil {
		return "", err
	}
	taken := map[string]bool{}
	for _, g := range groups {
		if g.ID == id {
			continue
		}
		if comparableDisplayName(displayNameInSCIM(&g)) == comparableDisplayName(display) {
			return "", fmt.Errorf("group %q %w", display, errSCIMGroupExists)
		}
		taken[g.Name] = true
	}
	for _, name := range scimGroupNames(display) {
		if !taken[name] {
			return name, nil
		}
	}
	return "", fmt.Errorf("group %q %w", display, errSCIMGroupExists)
}

// scimGroupNames returns the names that a group with the display name can have, the preferred one first. The last one has a
// hash of the display name and not a counter: a group must not get the name, and with it the rights, of a deleted group
// that was called something else.
func scimGroupNames(display string) []string {
	display = comparableDisplayName(display)
	hash := sha256.Sum256([]byte(display))
	suffix := "_" + hex.EncodeToString(hash[:4])

	name := strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Variation_Selector, r) { // invisible
			return -1
		}
		return r
	}, display)
	name = strings.Trim(notInGroupNames.ReplaceAllString(name, "_"), "_-.")
	if !letterOrNumber.MatchString(name) {
		return []string{"group" + suffix}
	}
	return []string{name, name + suffix}
}

// comparableDisplayName returns the same for display names that only differ in upper and lower case, in spaces around them
// or in how their characters are encoded.
func comparableDisplayName(display string) string {
	return norm.NFC.String(strings.ToLower(strings.TrimSpace(display)))
}

// displayNameInSCIM returns what the directory gets as the display name of g.
func displayNameInSCIM(g *Group) string { return firstNonEmpty(g.DisplayName, g.Name) }

func writeSCIMGroupNameError(w http.ResponseWriter, err error) {
	if errors.Is(err, errSCIMGroupExists) {
		writeSCIMError(w, http.StatusConflict, "uniqueness", err.Error())
		return
	}
	writeSCIMError(w, http.StatusInternalServerError, "", err.Error())
}
