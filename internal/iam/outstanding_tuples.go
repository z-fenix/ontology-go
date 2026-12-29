package iam

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/acme/ontology/internal/authz"
)

// States of an OutstandingTuple.
const (
	// TupleRefused: OpenFGA does not accept the tuple, so the right does not exist until its name, or the authorization
	// model, is changed.
	TupleRefused = "REFUSED"
	// TupleRemovalWaiting: the right was taken away, but may still work. iam-service keeps trying to delete the tuple.
	TupleRemovalWaiting = "REMOVAL_WAITING"
	// TupleWaiting: the right was given, but may not work yet. iam-service keeps trying to write the tuple.
	TupleWaiting = "WAITING"
)

// maxOutstandingListed limits the list, because an OpenFGA without any tuples lacks all of them.
const maxOutstandingListed = 1000

// OutstandingTuple is a difference between the tables of IAM and OpenFGA.
type OutstandingTuple struct {
	authz.Tuple
	Store  string `json:"store"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"` // why OpenFGA refuses it
}

// OutstandingTuples is what OpenFGA lacks. The counts cover all, Tuples at most maxOutstandingListed.
type OutstandingTuples struct {
	Refused        int                `json:"refused"`
	RemovalWaiting int                `json:"removalWaiting"`
	Waiting        int                `json:"waiting"`
	Tuples         []OutstandingTuple `json:"tuples"`
}

// OutstandingTuples lists the changes of groups, roles, grants and accounts that OpenFGA does not have. It does not ask
// OpenFGA, and so also works while that cannot be reached.
func (s *Service) OutstandingTuples(ctx context.Context) (*OutstandingTuples, error) {
	sync := s.tupleSync()
	if sync == nil {
		return &OutstandingTuples{Tuples: []OutstandingTuple{}}, nil
	}
	return sync.outstanding(ctx)
}

func (s *tupleSync) outstanding(ctx context.Context) (*OutstandingTuples, error) {
	wanted, err := s.wanted(ctx)
	if err != nil {
		return nil, fmt.Errorf("read groups, roles and grants: %w", err)
	}
	recorded, err := s.record.Load(ctx, s.stores)
	if err != nil {
		return nil, err
	}
	out := &OutstandingTuples{Tuples: []OutstandingTuple{}}
	for _, store := range s.stores {
		writes, deletes := compareTuples(wanted[store], recorded[store], false)
		refused := s.refusedBy(store)
		for _, t := range writes {
			if refused[t] || nameRefusal(t) != nil { // another replica may have tried it
				out.Refused++
				out.Tuples = append(out.Tuples, OutstandingTuple{Tuple: t, Store: store, State: TupleRefused, Reason: refusalReason(t)})
			} else {
				out.Waiting++
				out.Tuples = append(out.Tuples, OutstandingTuple{Tuple: t, Store: store, State: TupleWaiting})
			}
		}
		for _, t := range deletes {
			out.RemovalWaiting++
			out.Tuples = append(out.Tuples, OutstandingTuple{Tuple: t, Store: store, State: TupleRemovalWaiting})
		}
	}
	slices.SortFunc(out.Tuples, func(a, b OutstandingTuple) int { // the states sort by how much they need an administrator
		return cmp.Or(strings.Compare(a.State, b.State), compareTuple(a.Tuple, b.Tuple), strings.Compare(a.Store, b.Store))
	})
	out.Tuples = out.Tuples[:min(len(out.Tuples), maxOutstandingListed)]
	return out, nil
}

func compareTuple(a, b authz.Tuple) int {
	return cmp.Or(strings.Compare(a.Object, b.Object), strings.Compare(a.Relation, b.Relation), strings.Compare(a.User, b.User))
}

// refusalReason says why OpenFGA refuses a tuple.
func refusalReason(t authz.Tuple) string {
	if err := nameRefusal(t); err != nil {
		return err.Error()
	}
	return "the authorization model has no such type or relation"
}

// nameRefusal returns an error if a tuple of wantedTuples has a name that OpenFGA cannot store.
func nameRefusal(t authz.Tuple) error {
	user, relation := t.User, ""
	if strings.HasPrefix(user, "group:") || strings.HasPrefix(user, "role:") { // "#" may also be part of a bad username
		if i := strings.LastIndex(user, "#"); i >= 0 {
			user, relation = user[:i], user[i+1:]
		}
	}
	if err := authz.CheckUserName(user, relation); err != nil {
		return fmt.Errorf("the name %q %w", user, err)
	}
	if err := authz.CheckObjectName(t.Object); err != nil {
		return fmt.Errorf("the name %q %w", t.Object, err)
	}
	return nil
}
