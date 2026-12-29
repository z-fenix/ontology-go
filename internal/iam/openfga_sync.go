package iam

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/omsclient"
	"github.com/acme/ontology/internal/platform/metrics"
)

// HeaderAuthzPending is set on the response to a change that is saved, but that OpenFGA does not have yet: rights that
// the change takes away may last until iam-service reaches OpenFGA again.
const HeaderAuthzPending = "X-Onto-Authz-Pending"

// openFGAPatience is how long a request waits for OpenFGA before it reports its change as pending.
const openFGAPatience = 10 * time.Second

// tupleSync returns what keeps OpenFGA the same as the tables, or nil without OpenFGA.
func (s *Service) tupleSync() *tupleSync {
	if s.FGA == nil || !s.FGA.enabled() {
		return nil
	}
	s.tuplesOnce.Do(func() {
		fga := s.FGA
		record := NewMemTupleRecord()
		if pg, ok := s.Store.(*PGStore); ok && pg != nil && pg.Pool != nil {
			record = NewPGTupleRecord(pg.Pool)
		}
		stores, ontologies := []string{fga.Client.StoreID}, map[string]string{}
		for _, ont := range fga.ontologyStores() {
			store := fga.Client.StoreOf(ont)
			stores, ontologies[store] = append(stores, store), ont
		}
		s.tuples = &tupleSync{
			record: record, stores: stores, turn: make(chan struct{}, 1),
			wanted: func(ctx context.Context) (map[string][]authz.Tuple, error) {
				tuples, err := s.wantedTuples(ctx)
				if err != nil {
					return nil, err
				}
				members := groupMembers(tuples)
				wanted := map[string][]authz.Tuple{}
				for _, store := range stores {
					wanted[store] = members
				}
				wanted[fga.Client.StoreID] = tuples
				return wanted, nil
			},
			write: func(ctx context.Context, store string, writes, deletes []authz.Tuple) error {
				return fga.Client.WriteTuples(omsclient.WithOntology(ctx, ontologies[store]), writes, deletes)
			},
			changed: func(ctx context.Context) { fga.notify(ctx, "iam_sync") },
		}
	})
	return s.tuples
}

// updateOpenFGA carries a change of accounts, groups, roles, grants, applications or organizations over to OpenFGA. Call
// it after every change of these tables, and after notifyIAM, because it may have to wait for OpenFGA. The change is
// saved and stays: if OpenFGA cannot be reached, the response gets HeaderAuthzPending, and KeepOpenFGAUpdated makes up
// for it.
func (s *Service) updateOpenFGA(ctx context.Context) syncedTuples {
	sync := s.tupleSync()
	if sync == nil {
		return syncedTuples{}
	}
	// A client that hangs up must not keep a removal from taking effect.
	syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openFGAPatience)
	defer cancel()
	done, err := sync.run(syncCtx, false)
	if err != nil {
		metrics.CountFGASyncError("iam")
		slog.ErrorContext(ctx, "iam: the change is saved, but OpenFGA does not have it yet; trying again", "err", err)
		if h, ok := ctx.Value(responseHeaderKey{}).(http.Header); ok {
			h.Set(HeaderAuthzPending, "true")
		}
		org, actor := platformOrgID, "system"
		if cc := callerFrom(ctx); cc != nil {
			org, actor = cc.Identity.User.OrgID, cc.Identity.User.Username
		} else if tok := scimCallerFrom(ctx); tok != nil {
			org, actor = tok.OrgID, "scim:"+tok.Name
		}
		s.audit(context.WithoutCancel(ctx), org, actor, "fga.sync", "openfga", "platform", "FAILED", "", "", map[string]any{"reason": err.Error()})
	}
	return done
}

type responseHeaderKey struct{}

// responseHeaderMiddleware lets updateOpenFGA reach the header of the response.
func responseHeaderMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), responseHeaderKey{}, w.Header())))
	})
}

// SyncAllToOpenFGA writes every tuple that follows from the tables, also those that OpenFGA should have already, and
// deletes those that IAM wrote earlier and that no longer follow. It returns an error unless OpenFGA has all of them.
func (s *Service) SyncAllToOpenFGA(ctx context.Context) (written int, err error) {
	sync := s.tupleSync()
	if sync == nil {
		return 0, nil
	}
	done, err := sync.run(ctx, true)
	if err == nil && done.Refused > 0 {
		err = fmt.Errorf("OpenFGA refuses %d tuples, which the log of iam-service names: the name is not valid, or the authorization model has no such type or relation", done.Refused)
	}
	return done.Written, err
}

// KeepOpenFGAUpdated makes up for changes that OpenFGA did not get, because it could not be reached or a process
// stopped. It tries every retry until OpenFGA has them, and compares the tables with the record every interval.
func (s *Service) KeepOpenFGAUpdated(ctx context.Context, retry, interval time.Duration) {
	sync := s.tupleSync()
	if sync == nil {
		return
	}
	sync.keepUp(ctx, retry, interval, func(ctx context.Context, done syncedTuples) {
		slog.InfoContext(ctx, "iam: made up for changes that OpenFGA did not have", "written", done.Written, "deleted", done.Deleted)
		s.audit(ctx, platformOrgID, "system", "fga.sync", "openfga", "platform", "SUCCESS", "", "", map[string]any{"tuplesWritten": done.Written, "tuplesDeleted": done.Deleted})
	})
}

// DeleteTuples deletes tuples for an administrator. Those that follow from the tables come back at once: they go away
// with the group, role or grant.
func (s *Service) DeleteTuples(ctx context.Context, tuples []authz.Tuple) error {
	sync := s.tupleSync()
	if sync == nil {
		return nil
	}
	if err := sync.deleteByHand(ctx, tuples, func(ctx context.Context) error { return s.FGA.WriteTuples(ctx, nil, tuples) }); err != nil {
		return err
	}
	s.updateOpenFGA(ctx)
	return nil
}

// UnrecordedTuples lists the tuples in OpenFGA that look like those of IAM, but that IAM did not write: an administrator
// wrote them by hand, or they are left over from before IAM kept a record.
func (s *Service) UnrecordedTuples(ctx context.Context) ([]UnrecordedTuple, error) {
	sync := s.tupleSync()
	if sync == nil {
		return []UnrecordedTuple{}, nil
	}
	return sync.unrecorded(ctx, s.FGA.Client.StoreID, s.FGA.Client.EachTupleOfType)
}

// LogUnrecordedTuples logs how many tuples UnrecordedTuples lists.
func (s *Service) LogUnrecordedTuples(ctx context.Context) {
	tuples, err := s.UnrecordedTuples(ctx)
	switch {
	case ctx.Err() != nil:
	case err != nil:
		slog.WarnContext(ctx, "iam: cannot list the OpenFGA tuples that do not come from groups, roles and grants", "err", err)
	case len(tuples) > 0:
		slog.InfoContext(ctx, "iam: OpenFGA has tuples that do not come from groups, roles and grants; after an upgrade from 1.2.0 or earlier, check them with GET /api/v1/iam/fga/tuples/unrecorded", "tuples", len(tuples))
	}
}

// groupMembers returns the tuples that stores of ontologies (ONTO_FGA_STORES) get too.
func groupMembers(tuples []authz.Tuple) []authz.Tuple {
	return slices.DeleteFunc(slices.Clone(tuples), func(t authz.Tuple) bool { return !isGroupMember(t) })
}
