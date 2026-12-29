package authz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ErrInvalidTuple means that a tuple does not fit the authorization model.
var ErrInvalidTuple = errors.New("the tuple does not fit the authorization model")

// EachTupleOfType calls fn with every tuple of a store on objects of one type. OpenFGA cannot filter the tuples it has by
// type, but the changes that led to them, so stores with millions of tuples of other types do not take longer.
func (f *OpenFGA) EachTupleOfType(ctx context.Context, storeID, objectType string, fn func(Tuple)) error {
	there := map[Tuple]bool{}
	for token := ""; ; {
		q := url.Values{"type": {objectType}, "page_size": {"100"}}
		if token != "" {
			q.Set("continuation_token", token)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/stores/%s/changes?%s", strings.TrimRight(f.APIURL, "/"), storeID, q.Encode()), nil)
		if err != nil {
			return err
		}
		f.setAuth(req)
		resp, err := f.HTTP.Do(req)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		var page struct {
			Changes []struct {
				Key       Tuple  `json:"tuple_key"`
				Operation string `json:"operation"`
			} `json:"changes"`
			ContinuationToken string `json:"continuation_token"`
		}
		if resp.StatusCode != http.StatusOK {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
			err = fmt.Errorf("openfga changes: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
		} else {
			err = json.NewDecoder(resp.Body).Decode(&page)
		}
		resp.Body.Close()
		if err != nil {
			return err
		}
		for _, c := range page.Changes {
			if c.Operation == "TUPLE_OPERATION_DELETE" {
				delete(there, c.Key)
			} else {
				there[c.Key] = true
			}
		}
		if len(page.Changes) == 0 || page.ContinuationToken == "" {
			break
		}
		token = page.ContinuationToken
	}
	for t := range there {
		fn(t)
	}
	return nil
}
