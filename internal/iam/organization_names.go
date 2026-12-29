package iam

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/tenant"
)

// Every organization names its groups and roles itself, so their names in OpenFGA include it: "group:org~acme~ops",
// "role:org~acme~org_admin". Those of the default organization do not: "group:ops". Up to version 1.2.0 none did, and
// groups and roles with the same name had their members and rights in common.

// nameInOpenFGA names a group or role of an organization; typ is "group" or "role".
type nameInOpenFGA func(orgID, typ, name string) string

func nameWithOrganization(orgID, typ, name string) string {
	return authz.ObjectName(tenant.WithOrg(context.Background(), orgID), typ, name)
}

// formerName is the name up to version 1.2.0.
func formerName(_, typ, name string) string { return typ + ":" + name }

// organizationMark starts the names that authz.ObjectName gives for other organizations than the default one.
const organizationMark = "org~"

// SeparatedNames is what SeparateOrganizationNames did.
type SeparatedNames struct {
	// Converted counts the tuples written by hand that got a name with an organization.
	Converted int
	// Deleted counts the tuples with former names that IAM wrote itself. Those with the present names replace them.
	Deleted int
	// Unclear are the tuples written by hand whose group or role exists in several organizations. They stay as they are
	// and so give rights to the default organization only. An administrator has to write those for the others.
	Unclear []UnrecordedTuple
}

// SeparateOrganizationNames removes the names from OpenFGA that several organizations could share. In every store, it
// first writes the tuples that follow from the tables, and then deletes those with former names. Do this at every start, because an iam-service up to version 1.2.0 writes the former names again.
//
// The first time for a store, it also converts the tuples that administrators wrote by hand, if they clearly mean one
// organization (organizationsMeant). Later, a name without an organization means the default organization.
func (s *Service) SeparateOrganizationNames(ctx context.Context) (done SeparatedNames, err error) {
	sync := s.tupleSync()
	if sync == nil {
		return done, nil
	}
	record, unlock, err := sync.lock(ctx)
	if err != nil {
		return done, err
	}
	defer unlock()

	wanted, err := sync.wanted(ctx)
	if err != nil {
		return done, err
	}
	former, err := s.tuplesFromTables(ctx, formerName)
	if err != nil {
		return done, err
	}
	owners, err := s.ownersOfNames(ctx)
	if err != nil {
		return done, err
	}
	recorded, err := sync.record.Load(ctx, sync.stores)
	if err != nil {
		return done, err
	}
	converted, err := sync.record.Converted(ctx, sync.stores)
	if err != nil {
		return done, err
	}
	var failed []error
	for _, store := range sync.stores { // one that cannot be reached does not keep the others back
		missing, _ := compareTuples(wanted[store], recorded[store], false)
		present := map[authz.Tuple]bool{}
		for _, t := range wanted[store] {
			present[t] = true
		}
		own := map[authz.Tuple]bool{} // former tuples of IAM that must go
		for _, t := range former {
			if !present[t] && (store == s.FGA.Client.StoreID || isGroupMember(t)) {
				own[t] = true
			}
		}
		_, err := sync.apply(ctx, record, store, missing, nil, map[authz.Tuple]bool{}) // the next sync reports refused ones
		if err == nil {
			err = s.separateNamesInStore(ctx, sync, record, store, present, own, owners, !converted[store], &done)
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("OpenFGA store %s: %w", store, err))
		}
	}
	if done.Converted+done.Deleted > 0 && sync.changed != nil {
		sync.changed(ctx)
	}
	if done.Converted+done.Deleted+len(done.Unclear) > 0 {
		outcome := "SUCCESS"
		if len(failed) > 0 {
			outcome = "FAILED"
		}
		// The log may be gone when somebody asks which tuples were unclear, so the audit log has them too.
		s.audit(ctx, platformOrgID, "system", "fga.separate_organization_names", "openfga", "platform", outcome, "", "",
			map[string]any{"tuplesConverted": done.Converted, "tuplesDeleted": done.Deleted, "tuplesUnclear": len(done.Unclear), "unclear": done.Unclear[:min(len(done.Unclear), 1000)]})
	}
	return done, errors.Join(failed...)
}

// separateNamesInStore deletes the tuples in own from a store. With byHand set, it converts the tuples written by hand.
func (s *Service) separateNamesInStore(ctx context.Context, sync *tupleSync, record LockedTupleRecord, store string, present, own map[authz.Tuple]bool, owners ownersOfNames, byHand bool, done *SeparatedNames) error {
	places := placesOf(own)
	if byHand {
		more, err := s.FGA.placesOfNames(ctx, store, owners)
		if err != nil {
			return err
		}
		places = append(places, more...)
	}
	seen := map[authz.Tuple]bool{}
	var deletes, others []authz.Tuple
	for _, p := range places {
		if err := s.FGA.Client.EachTupleLike(ctx, store, p, func(t authz.Tuple) {
			if seen[t] || present[t] {
				return
			}
			seen[t] = true
			if own[t] {
				deletes = append(deletes, t)
			} else if byHand && !strings.HasPrefix(t.User, formerServiceAccountType+":") { // see ReplaceServiceAccountTuples
				others = append(others, t)
			}
		}); err != nil && !errors.Is(err, authz.ErrInvalidTuple) { // OpenFGA never had a name that is not valid
			return err
		}
	}
	nOwn := len(deletes)

	derived, err := s.derivedTuples(ctx, others)
	if err != nil {
		return err
	}
	var writes, unclear []authz.Tuple
	replaces := map[authz.Tuple]authz.Tuple{}
	for _, t := range others {
		now, clear := owners.convert(t, derived[t])
		switch {
		case !clear:
			unclear = append(unclear, t)
		case now != t:
			writes, replaces[now] = append(writes, now), t
		}
	}
	// The new tuples first, so that nobody loses a right in between.
	written, refused, err := sync.writeValid(ctx, store, writes)
	if err != nil {
		return err
	}
	for _, t := range written {
		deletes = append(deletes, replaces[t])
	}
	for _, t := range refused { // a name that is too long together with the organization
		unclear = append(unclear, replaces[t])
	}
	if _, err := sync.apply(ctx, record, store, nil, deletes, nil); err != nil {
		return err
	}
	done.Deleted += nOwn
	done.Converted += len(written)
	for _, t := range unclear {
		done.Unclear = append(done.Unclear, UnrecordedTuple{Tuple: t, Store: store})
		slog.WarnContext(ctx, "iam: several organizations have a group or role with this name, so the OpenFGA tuple now only counts for the default organization; write it for the others if they need it, as in group:org~<organization>~<name>",
			"store", store, "user", t.User, "relation", t.Relation, "object", t.Object)
	}
	if byHand {
		return record.SetConverted(ctx, store)
	}
	return nil
}

// KeepSeparatingOrganizationNames calls SeparateOrganizationNames until it succeeds, as OpenFGA may start later.
func (s *Service) KeepSeparatingOrganizationNames(ctx context.Context, retry time.Duration) {
	for {
		done, err := s.SeparateOrganizationNames(ctx)
		if err == nil {
			if done.Converted+done.Deleted > 0 {
				slog.InfoContext(ctx, "iam: names of groups and roles in OpenFGA now include their organization", "converted", done.Converted, "deleted", done.Deleted)
			}
			return
		}
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "iam: groups and roles of different organizations with the same name still share their rights in OpenFGA; trying again", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

// ownersOfNames are the organizations that have a group or role, by its former name ("group:ops"), and those of the
// accounts ("user:mia"). A membership means the group of the account's organization: most of those without a row in the
// tables are left over from accounts that IAM had disabled or removed from the group.
type ownersOfNames map[string][]string

func (s *Service) ownersOfNames(ctx context.Context) (ownersOfNames, error) {
	groups, err := s.Store.ListGroups(ctx, "")
	if err != nil {
		return nil, err
	}
	roles, err := s.Store.ListRoles(ctx, "")
	if err != nil {
		return nil, err
	}
	users, err := s.Store.ListUsers(ctx, "")
	if err != nil {
		return nil, err
	}
	owners := ownersOfNames{}
	for _, u := range users {
		owners[AccountToFGA(u.Username)] = []string{tenant.OrgFrom(tenant.WithOrg(ctx, u.OrgID))}
	}
	add := func(orgID, typ, name string) {
		org, former := tenant.OrgFrom(tenant.WithOrg(ctx, orgID)), formerName(orgID, typ, name)
		if !strings.HasPrefix(name, organizationMark) && !slices.Contains(owners[former], org) {
			owners[former] = append(owners[former], org)
		}
	}
	for _, g := range groups {
		add(g.OrgID, "group", g.Name)
	}
	for _, r := range roles {
		add(r.OrgID, "role", r.Name)
	}
	return owners, nil
}

// convert returns t with the organizations that it means, or false if that is unclear. fga-sync looks after the tuples
// that it derived from objects itself, but it takes longer: until then the members would lack these rights.
func (o ownersOfNames) convert(t authz.Tuple, derived bool) (authz.Tuple, bool) {
	name, userset, isSet := strings.Cut(t.User, "#")
	users, objects := o[name], o[t.Object]
	orgOfUser, orgOfObject := "", ""
	switch org := organizationInObject(t.Object); {
	case org != "" && slices.Contains(users, org):
		orgOfUser = org
	case derived:
		return t, true
	default:
		both := slices.DeleteFunc(slices.Clone(users), func(org string) bool { return !slices.Contains(objects, org) })
		if len(both) == 1 {
			users, objects = both, both
		}
		if len(users) > 1 || len(objects) > 1 {
			return t, false
		}
		if len(users) == 1 {
			orgOfUser = users[0]
		}
		if len(objects) == 1 {
			orgOfObject = objects[0]
		}
	}
	rename := func(former, org string) string {
		typ, name, _ := strings.Cut(former, ":")
		if org == "" || typ == "user" {
			return former
		}
		return nameWithOrganization(org, typ, name)
	}
	t.User, t.Object = rename(name, orgOfUser), rename(t.Object, orgOfObject)
	if isSet {
		t.User += "#" + userset
	}
	return t, true
}

// organizationInObject returns the organization that the name of an object includes, if any.
func organizationInObject(object string) string {
	typ, id, _ := strings.Cut(object, ":")
	if typ == "organization" {
		return id
	}
	if rest, ok := strings.CutPrefix(id, organizationMark); ok {
		org, _, _ := strings.Cut(rest, "~")
		return org
	}
	return ""
}

// placesOf returns patterns that find all of the tuples, with fewer requests than one for each.
func placesOf(tuples map[authz.Tuple]bool) []authz.Tuple {
	seen := map[authz.Tuple]bool{}
	for t := range tuples {
		typ, _, _ := strings.Cut(t.Object, ":")
		if typ == "group" || typ == "role" {
			seen[authz.Tuple{Object: t.Object}] = true
		} else {
			seen[authz.Tuple{User: t.User, Object: typ + ":"}] = true
		}
	}
	out := make([]authz.Tuple, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	return out
}

// placesOfNames returns patterns that find every tuple of a store with a name that belongs to another organization than
// the default one.
func (b *FGABridge) placesOfNames(ctx context.Context, store string, owners ownersOfNames) ([]authz.Tuple, error) {
	var names []string
	for name, orgs := range owners {
		if !strings.HasPrefix(name, "user:") && (len(orgs) > 1 || orgs[0] != tenant.DefaultOrgID) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	_, raw, err := (&authz.Admin{APIURL: b.Client.APIURL, Token: b.Client.Token, HTTP: b.httpClient()}).LatestModel(ctx, store)
	if err != nil {
		return nil, err
	}
	var model authz.Model
	if raw != nil {
		if err := json.Unmarshal(raw, &model); err != nil {
			return nil, fmt.Errorf("authorization model: %w", err)
		}
	}
	// Which types have relations to groups or roles, or to their members ("group#member").
	defined, related := map[string]bool{}, map[string]map[authz.Tuple]bool{"group": {}, "role": {}}
	for _, def := range model.TypeDefinitions {
		defined[def.Type] = true
		if def.Metadata == nil {
			continue
		}
		for _, r := range def.Metadata.Relations {
			for _, u := range r.DirectlyRelatedUserTypes {
				if places := related[u.Type]; places != nil {
					places[authz.Tuple{User: u.Relation, Object: def.Type + ":"}] = true
				}
			}
		}
	}
	var out []authz.Tuple
	for _, name := range names {
		typ, _, _ := strings.Cut(name, ":")
		if !defined[typ] {
			continue
		}
		out = append(out, authz.Tuple{Object: name})
		for p := range related[typ] {
			user := name
			if p.User != "" {
				user += "#" + p.User
			}
			out = append(out, authz.Tuple{User: user, Object: p.Object})
		}
	}
	return out, nil
}

// derivedTuples returns which of the tuples fga-sync has on record.
func (s *Service) derivedTuples(ctx context.Context, tuples []authz.Tuple) (map[authz.Tuple]bool, error) {
	out := map[authz.Tuple]bool{}
	pg, ok := s.Store.(*PGStore)
	if !ok || pg == nil || pg.Pool == nil || len(tuples) == 0 {
		return out, nil
	}
	byOrg := map[string][3][]string{}
	for _, t := range tuples {
		typ, _, _ := strings.Cut(t.Object, ":")
		org := organizationInObject(t.Object)
		if org == "" || typ == "organization" {
			org = tenant.DefaultOrgID
		}
		c := byOrg[org]
		byOrg[org] = [3][]string{append(c[0], t.User), append(c[1], t.Relation), append(c[2], t.Object)}
	}
	for org, c := range byOrg {
		ctx := tenant.WithOrg(ctx, org)
		if err := tenant.WithReadTx(ctx, pg.Pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `SELECT DISTINCT d.fga_user, d.relation, d.fga_object FROM authz.derived_tuple d
JOIN unnest($2::text[], $3::text[], $4::text[]) AS t(fga_user, relation, fga_object) USING (fga_user, relation, fga_object)
WHERE d.org_id = $1`, org, c[0], c[1], c[2])
			if err != nil {
				return err
			}
			var t authz.Tuple
			_, err = pgx.ForEachRow(rows, []any{&t.User, &t.Relation, &t.Object}, func() error {
				out[t] = true
				return nil
			})
			return err
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}
