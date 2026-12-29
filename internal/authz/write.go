package authz

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/acme/ontology/internal/omsclient"
)

// Tuple is an OpenFGA relationship tuple.
type Tuple struct {
	User     string `json:"user"`
	Relation string `json:"relation"`
	Object   string `json:"object"`
}

// TupleWriter writes and deletes relationship tuples.
type TupleWriter interface {
	WriteTuples(ctx context.Context, writes, deletes []Tuple) error
}

// maxTuplesPerWrite is OpenFGA's default per-request limit.
const maxTuplesPerWrite = 100

// WriteTuples calls POST /stores/{id}/write. Writing an existing tuple or deleting a missing one
// is tolerated (OpenFGA 1.8 "ignore" semantics), so the sync can be retried safely.
func (f *OpenFGA) WriteTuples(ctx context.Context, writes, deletes []Tuple) error {
	for len(writes) > 0 || len(deletes) > 0 {
		n := maxTuplesPerWrite
		var w, d []Tuple
		take := func(src *[]Tuple) []Tuple {
			k := len(*src)
			if k > n {
				k = n
			}
			out := (*src)[:k]
			*src = (*src)[k:]
			n -= k
			return out
		}
		d = take(&deletes)
		w = take(&writes)
		if err := f.write(ctx, w, d); err != nil {
			return err
		}
	}
	return nil
}

func (f *OpenFGA) write(ctx context.Context, writes, deletes []Tuple) error {
	storeID, modelID := f.storeAndModelFor(ctx)
	body := map[string]any{}
	if modelID != "" {
		body["authorization_model_id"] = modelID
	}
	if len(writes) > 0 {
		body["writes"] = map[string]any{"tuple_keys": writes, "on_duplicate": "ignore"}
	}
	if len(deletes) > 0 {
		body["deletes"] = map[string]any{"tuple_keys": deletes, "on_missing": "ignore"}
	}
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/stores/%s/write", f.APIURL, storeID), bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	f.setAuth(req)
	resp, err := f.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		err := fmt.Errorf("openfga write: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
		var reason struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(msg, &reason) == nil && reason.Code == "validation_error" {
			return fmt.Errorf("%w: %w", ErrInvalidTuple, err)
		}
		return err
	}
	return nil
}

// StoreOf returns the OpenFGA store that has the tuples of an ontology.
func (f *OpenFGA) StoreOf(ontology string) string {
	storeID, _ := f.storeAndModelFor(omsclient.WithOntology(context.Background(), ontology))
	return storeID
}

// EachTuple calls fn with every tuple of a store.
func (f *OpenFGA) EachTuple(ctx context.Context, storeID string, fn func(Tuple)) error {
	return f.eachTuple(ctx, storeID, nil, fn)
}

// EachTupleOfUser calls fn with every tuple that a store has for user itself on objects of objectType.
func (f *OpenFGA) EachTupleOfUser(ctx context.Context, storeID, user, objectType string, fn func(Tuple)) error {
	return f.eachTuple(ctx, storeID, map[string]string{"user": user, "object": objectType + ":"}, fn)
}

func (f *OpenFGA) eachTuple(ctx context.Context, storeID string, filter map[string]string, fn func(Tuple)) error {
	for token := ""; ; {
		in := map[string]any{"page_size": 100, "continuation_token": token}
		if filter != nil {
			in["tuple_key"] = filter
		}
		body, err := json.Marshal(in)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/stores/%s/read", strings.TrimRight(f.APIURL, "/"), storeID), bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		f.setAuth(req)
		resp, err := f.HTTP.Do(req)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		var page struct {
			Tuples []struct {
				Key Tuple `json:"key"`
			} `json:"tuples"`
			ContinuationToken string `json:"continuation_token"`
		}
		if resp.StatusCode != http.StatusOK {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
			err = fmt.Errorf("openfga read: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
		} else {
			err = json.NewDecoder(resp.Body).Decode(&page)
		}
		resp.Body.Close()
		if err != nil {
			return err
		}
		for _, t := range page.Tuples {
			fn(t.Key)
		}
		if token = page.ContinuationToken; token == "" {
			return nil
		}
	}
}
