package iam

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/omsclient"
)

// formerServiceAccountType is the OpenFGA type under which IAM wrote service accounts up to version 1.2.0. No check
// ever asked for it, so they had none of the rights of their groups and roles.
const formerServiceAccountType = "service_account"

// ReplaceServiceAccountTuples gives service accounts the rights of their groups and roles under the name that checks ask
// for (AccountToFGA), and then deletes the tuples that IAM wrote under their former name. The new ones come from the
// database, not from the old ones, which include roles that were taken away since. Tuples with the former name that IAM
// did not write are left as they are and returned: they never had an effect, so an administrator has to decide.
func (s *Service) ReplaceServiceAccountTuples(ctx context.Context) (replaced int, unknown []authz.Tuple, err error) {
	if s.FGA == nil || !s.FGA.enabled() {
		return 0, nil, nil
	}
	users, err := s.Store.ListUsers(ctx, "")
	if err != nil {
		return 0, nil, err
	}
	former := map[string][]authz.Tuple{} // by ontology with a store of its own; "" is the primary store
	stores := append([]string{""}, s.FGA.ontologyStores()...)
	for _, ont := range stores {
		tuples, err := s.FGA.formerServiceAccountTuples(ctx, ont, users)
		if err != nil {
			return 0, nil, err
		}
		for _, t := range tuples {
			if writtenByIAM(t, ont == "") {
				former[ont] = append(former[ont], t)
				replaced++
			} else {
				unknown = append(unknown, t)
			}
		}
	}
	if replaced == 0 {
		return 0, unknown, nil
	}
	if _, err := s.SyncAllToOpenFGA(ctx); err != nil {
		return 0, unknown, err
	}
	for _, ont := range stores {
		if err := s.FGA.Client.WriteTuples(omsclient.WithOntology(ctx, ont), nil, former[ont]); err != nil {
			return 0, unknown, err
		}
	}
	s.audit(ctx, platformOrgID, "system", "fga.replace_service_account_tuples", "openfga", "platform", "SUCCESS", "", "", map[string]any{"tuplesReplaced": replaced})
	return replaced, unknown, nil
}

// KeepReplacingServiceAccountTuples calls ReplaceServiceAccountTuples until it succeeds, as OpenFGA may start later.
func (s *Service) KeepReplacingServiceAccountTuples(ctx context.Context, retry time.Duration) {
	for {
		replaced, unknown, err := s.ReplaceServiceAccountTuples(ctx)
		if err == nil {
			if replaced > 0 {
				slog.InfoContext(ctx, "service accounts now have the rights of their groups and roles", "tuplesReplaced", replaced)
			}
			for _, t := range unknown {
				slog.WarnContext(ctx, "this OpenFGA tuple has no effect: grant the relation to user:<username> if it is wanted, and delete the tuple",
					"user", t.User, "relation", t.Relation, "object", t.Object)
			}
			return
		}
		slog.ErrorContext(ctx, "service accounts do not have the rights of their groups and roles yet; trying again", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

// writtenByIAM reports whether SyncAllToOpenFGA wrote such tuples for service accounts under their former name. Stores of
// ontologies only have the members of groups.
func writtenByIAM(t authz.Tuple, primary bool) bool {
	typ, _, _ := strings.Cut(t.Object, ":")
	return typ == "group" && t.Relation == "member" ||
		primary && (typ == "organization" && t.Relation == "member" || typ == "role" && t.Relation == "assignee")
}

// formerServiceAccountTuples reads the tuples of users under formerServiceAccountType from the store of an ontology.
func (b *FGABridge) formerServiceAccountTuples(ctx context.Context, ontology string, users []User) ([]authz.Tuple, error) {
	storeID := b.Client.StoreID
	if ontology != "" {
		storeID = b.Client.StoreOf(ontology)
	}
	_, raw, err := (&authz.Admin{APIURL: b.Client.APIURL, Token: b.Client.Token, HTTP: b.httpClient()}).LatestModel(ctx, storeID)
	if err != nil {
		return nil, err
	}
	var model authz.Model
	if raw != nil {
		if err := json.Unmarshal(raw, &model); err != nil {
			return nil, fmt.Errorf("authorization model of store %s: %w", storeID, err)
		}
	}
	var out []authz.Tuple
	for _, typ := range model.TypesAccepting(formerServiceAccountType) {
		for _, u := range users {
			if u.Kind != "SERVICE" {
				continue
			}
			if err := b.Client.EachTupleOfUser(ctx, storeID, formerServiceAccountType+":"+u.Username, typ, func(t authz.Tuple) { out = append(out, t) }); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}
