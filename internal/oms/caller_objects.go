package oms

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/acme/ontology/internal/automate"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

// callerIdentity are the request headers that say who asks. query-service authenticates them the way OMS does.
var callerIdentity = []string{
	"Authorization", tenant.OrgHeader, "X-Actor", "X-Actor-Kind", "X-On-Behalf-Of", "X-Actor-Groups", "X-Actor-Roles",
	"X-Actor-Markings", "X-Actor-Email", "X-Actor-Department", "X-Forwarded-For",
}

var queryServiceClient = obs.Client(20 * time.Second)

// callerObjects reads objects as the caller of a request. OMS serves its data to ontology owners without looking at
// object permissions; whatever shows single objects reads them here, from query-service, which applies the caller's
// object permissions, Restricted Views, markings and clearance and records the read.
type callerObjects struct {
	ont      *spec.CompiledOntology
	branch   string
	identity http.Header
}

func callerObjectsOf(r *http.Request, ont *spec.CompiledOntology) callerObjects {
	c := callerObjects{ont: ont, branch: requestBranch(r), identity: http.Header{}}
	for _, name := range callerIdentity {
		if v := r.Header.Get(name); v != "" {
			c.identity.Set(name, v)
		}
	}
	return c
}

func objectAccessUnavailable(format string, args ...any) *apperr.Error {
	return apperr.New(http.StatusServiceUnavailable, "OBJECT_ACCESS_UNAVAILABLE",
		"cannot check which objects you may view: "+format, args...)
}

// ViewObjects implements automate.ObjectViewer.
func (c callerObjects) ViewObjects(ctx context.Context, objectType string, pks []string) (map[string]automate.ObjectView, error) {
	ot := c.ont.ObjectTypes[objectType]
	if ot == nil {
		return nil, apperr.NotFound("object type %q not found", objectType)
	}
	keys := make([]any, len(pks))
	for i, pk := range pks {
		v, err := objstore.PKValue(ot.Properties[ot.PrimaryKey], pk)
		if err != nil {
			return nil, err
		}
		keys[i] = v
	}
	search := map[string]any{
		"where":    objstore.Where{In: &objstore.InCmp{Field: ot.PrimaryKey, Values: keys}},
		"pageSize": len(pks),
	}
	if c.branch == MainBranch {
		search["ontologyVersion"] = c.ont.Version
	}
	out := make(map[string]automate.ObjectView, len(pks))
	for {
		var page struct {
			Data []struct {
				PK         string         `json:"pk"`
				Properties map[string]any `json:"properties"`
				Redacted   []string       `json:"__redacted"`
			} `json:"data"`
			NextPageToken string `json:"nextPageToken"`
		}
		status, code, err := c.post(ctx, "/objects/"+url.PathEscape(objectType)+"/search", search, &page)
		if status == http.StatusForbidden && code == "FIELD_NOT_PERMITTED" {
			return out, nil // the caller may not read the primary key, so none of the objects can be named
		}
		if err != nil {
			return nil, err
		}
		for _, o := range page.Data {
			out[o.PK] = automate.ObjectView{Properties: o.Properties, Redacted: o.Redacted}
		}
		if page.NextPageToken == "" {
			return out, nil
		}
		search["pageToken"] = page.NextPageToken
	}
}

// post sends in to query-service as the caller and decodes the answer into out. For an answer that is an error it
// returns the status and the error code too.
func (c callerObjects) post(ctx context.Context, path string, in, out any) (status int, code string, err error) {
	body, err := json.Marshal(in)
	if err != nil {
		return 0, "", err
	}
	base := strings.TrimRight(cmp.Or(os.Getenv("ONTO_QUERY_URL"), "http://query-service:8082"), "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/ontologies/"+url.PathEscape(c.ont.APIName)+path, bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header = c.identity.Clone()
	req.Header.Set("Content-Type", "application/json")
	if c.branch != MainBranch {
		req.Header.Set(tenant.BranchHeader, c.branch)
	}
	resp, err := queryServiceClient.Do(req)
	if err != nil {
		return 0, "", objectAccessUnavailable("query-service does not answer (ONTO_QUERY_URL)").Wrap(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var failure apperr.Error
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&failure)
		return resp.StatusCode, failure.Code, objectAccessUnavailable("query-service answered %d %s %s", resp.StatusCode, failure.Code, failure.Message)
	}
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	if err := dec.Decode(out); err != nil {
		return resp.StatusCode, "", objectAccessUnavailable("the answer of query-service is not usable").Wrap(err)
	}
	return resp.StatusCode, "", nil
}
