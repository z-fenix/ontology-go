//go:build integration

package query

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
	"github.com/acme/ontology/internal/tenant/tenanttest"
)

// externalSystem is a database and an HTTP service that hold the same part and series. Its name is the part's key.
type externalSystem struct {
	name, dsn, url, host string
	requests             int
	authorization        string // of the last request
}

func newExternalSystem(t *testing.T, name string, value int) *externalSystem {
	t.Helper()
	x := &externalSystem{name: name}
	dsn, pool := namedSourceDatabase(t, "onto_query_"+name)
	x.dsn = dsn
	if _, err := pool.Exec(context.Background(), fmt.Sprintf(`CREATE TABLE public.part (part_id TEXT); INSERT INTO public.part VALUES ('%s');
CREATE TABLE public.load (series_id TEXT, ts TIMESTAMPTZ, value NUMERIC); INSERT INTO public.load VALUES ('s', '2026-03-01T10:00:00Z', %d)`, name, value)); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		x.requests++
		x.authorization = r.Header.Get("Authorization")
		if strings.HasSuffix(r.URL.Path, "/parts") {
			fmt.Fprintf(w, `[{"part_id":%q}]`, name)
		} else {
			fmt.Fprintf(w, `{"points":[{"ts":"2026-03-01T10:00:00Z","value":%d}]}`, value)
		}
	}))
	t.Cleanup(srv.Close)
	x.url, x.host = srv.URL, strings.TrimPrefix(srv.URL, "http://")
	return x
}

// organizationSources is an ontology that the default organization shares with acme, with a source of every kind. The
// deployment configures an address for each of them.
type organizationSources struct {
	t          *testing.T
	ont        *spec.CompiledOntology
	service    *Service
	vault      *secrets.Store
	egress     *secrets.EgressStore
	deployment *externalSystem
	acme       *externalSystem
}

func newOrganizationSources(t *testing.T) *organizationSources {
	t.Helper()
	admin := testPool(t)
	clean := func() {
		// The audit ledger refuses DELETE.
		for _, stmt := range []string{`DELETE FROM oms.tenant_secret`, `TRUNCATE oms.secret_audit`, `DELETE FROM oms.egress_policy`} {
			if _, err := admin.Exec(context.Background(), stmt); err != nil {
				t.Fatal(err)
			}
		}
	}
	clean()
	t.Cleanup(clean)
	o := &organizationSources{t: t, deployment: newExternalSystem(t, "deployment", 1), acme: newExternalSystem(t, "acme", 2)}
	t.Setenv("ONTO_SOURCE_PARTS_DB_DSN", o.deployment.dsn)
	t.Setenv("ONTO_SOURCE_LOAD_DB_DSN", o.deployment.dsn)
	t.Setenv("ONTO_SOURCE_PARTS_API_URL", o.deployment.url)
	t.Setenv("ONTO_SOURCE_LOAD_API_URL", o.deployment.url)

	part := func(connector, table string) *spec.ObjectType {
		return &spec.ObjectType{PrimaryKey: "partId", TitleProperty: "partId", PropertyOrder: []string{"partId"},
			Properties: map[string]*spec.Property{"partId": {APIName: "partId", Column: "part_id", Type: spec.TypeRef{Base: spec.TString}, Required: true, Sensitivity: spec.SensPublic}},
			Datasource: &spec.Datasource{Connector: connector, Mode: spec.DatasourceModeVirtual, Table: table}}
	}
	load := func(name string, cfg spec.TimeSeriesConfig) *spec.Property {
		return &spec.Property{APIName: name, Type: spec.TypeRef{Base: spec.TTimeSeries}, Sensitivity: spec.SensPublic, TimeSeries: &cfg}
	}
	o.ont = &spec.CompiledOntology{APIName: "parts", Version: 1,
		Connectors: map[string]spec.Connector{
			"parts_db":  {Kind: "postgres", DSNRef: "vault://db"},
			"load_db":   {Kind: "postgres", DSNRef: "vault://db"},
			"parts_api": {Kind: "rest", DSNRef: "vault://api", BaseURL: "http://deployment.invalid"},
			"load_api":  {Kind: "timeseries_http", DSNRef: "vault://api", BaseURL: "http://deployment.invalid"},
		},
		ObjectTypes: map[string]*spec.ObjectType{
			"DatabasePart": part("parts_db", "public.part"),
			"ServicePart":  part("parts_api", "parts"),
			"Machine": {PrimaryKey: "id", TitleProperty: "id", PropertyOrder: []string{"id", "databaseLoad", "serviceLoad"}, Properties: map[string]*spec.Property{
				"id":           {APIName: "id", Type: spec.TypeRef{Base: spec.TString}, Required: true, Sensitivity: spec.SensPublic},
				"databaseLoad": load("databaseLoad", spec.TimeSeriesConfig{Connector: "load_db", Table: "public.load"}),
				"serviceLoad":  load("serviceLoad", spec.TimeSeriesConfig{Connector: "load_api"}),
			}},
		}}
	for name, ot := range o.ont.ObjectTypes {
		ot.APIName = name
	}

	pool := tenanttest.ServicePool(t, admin, "onto_query_sources_test", "oms")
	var err error
	if o.vault, err = secrets.NewStore(pool, []byte("0123456789abcdef0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	o.egress = secrets.EgressStoreFromEnv(pool)
	exec := NewVirtualTableExecutor(&secrets.Provider{BuiltIn: o.vault, Consumer: "query-service"}, pool)
	exec.Egress, exec.HTTPClient = o.egress, o.egress.Client(10*time.Second)
	t.Cleanup(exec.Close)
	ref := objstore.ObjectRef{Type: "Machine", PK: "M-1"}
	o.service = &Service{Ontologies: virtualStaticOnt{o.ont}, Authz: authz.AllowAll{}, Virtual: exec,
		Store: stubObjStore{objs: map[objstore.ObjectRef]*objstore.Object{ref: {Ref: ref, Version: 1, Props: map[string]any{"id": "M-1", "databaseLoad": "s", "serviceLoad": "s"}}}}}
	return o
}

// organizationReads are the ways in which query-service reaches external systems.
var organizationReads = []string{"DatabasePart", "ServicePart", "databaseLoad", "serviceLoad"}

// read returns the name of the system that answers the organization.
func (o *organizationSources) read(org, what string) (string, error) {
	caller := Caller{ID: "ann", OrgID: org}
	if strings.HasSuffix(what, "Part") {
		page, err := o.service.Search(context.Background(), caller, what, SearchRequest{})
		if err != nil {
			return "", err
		}
		if len(page.Data) != 1 {
			return "", fmt.Errorf("%d parts", len(page.Data))
		}
		return fmt.Sprint(page.Data[0].Properties["partId"]), nil
	}
	from, to := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	res, err := o.service.GetTimeSeriesPoints(context.Background(), caller, "Machine", "M-1", what, TimeSeriesPointsRequest{From: &from, To: &to})
	if err != nil {
		return "", err
	}
	if len(res.Points) != 1 {
		return "", fmt.Errorf("%d points", len(res.Points))
	}
	return map[float64]string{1: o.deployment.name, 2: o.acme.name}[res.Points[0].Value], nil
}

func (o *organizationSources) reads(org, what, want string) {
	o.t.Helper()
	if got, err := o.read(org, what); err != nil || got != want {
		o.t.Errorf("%s reads %s of %q, %v; want that of %s", org, what, got, err, want)
	}
}

// refuses expects an error for acme that names the reason but no part of the address, which is a secret.
func (o *organizationSources) refuses(what, reason string) {
	o.t.Helper()
	before := o.deployment.requests
	got, err := o.read("acme", what)
	if err == nil {
		o.t.Errorf("acme reads %s of %s, want an error with %q", what, got, reason)
		return
	}
	message := apperr.As(err).Message
	if !strings.Contains(message, reason) {
		o.t.Errorf("acme, %s: %q, want a reason with %q", what, message, reason)
	}
	if strings.Contains(message, "hunter2") || strings.Contains(message, "onto:onto") || strings.Contains(message, "/secret-path") {
		o.t.Errorf("acme, %s: the message gives the address away: %s", what, message)
	}
	if o.deployment.requests != before {
		o.t.Errorf("acme, %s: the system of the deployment got a request", what)
	}
}

func (o *organizationSources) configure(secret, value string) {
	o.t.Helper()
	if _, err := o.vault.Set(tenant.WithOrg(context.Background(), "acme"), "ann", secrets.SetSecretRequest{Name: secret, Value: value}); err != nil {
		o.t.Fatal(err)
	}
}

func (o *organizationSources) allow(hosts ...string) {
	o.t.Helper()
	if _, err := o.egress.UpsertPolicy(tenant.WithOrg(context.Background(), "acme"), "ann", secrets.EgressPolicy{AllowedHosts: hosts}); err != nil {
		o.t.Fatal(err)
	}
}

func databaseHost(t *testing.T, dsn string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

func TestIntegrationOrganizationsReadTheirOwnSources(t *testing.T) {
	o := newOrganizationSources(t)
	for _, what := range organizationReads {
		o.reads("default", what, "deployment")
		o.refuses(what, "the organization has no secret")
	}

	o.configure("db", o.acme.dsn)
	o.configure("api", strings.Replace(o.acme.url, "http://", "http://ann:hunter2@", 1)+"/secret-path")
	for _, what := range organizationReads {
		o.refuses(what, "is not in the egress allowlist")
	}

	o.allow(databaseHost(t, o.acme.dsn), o.acme.host)
	for _, what := range organizationReads {
		o.reads("acme", what, "acme")
		o.reads("default", what, "deployment")
	}

	o.allow("elsewhere.example.com") // connections are pooled
	for _, what := range organizationReads {
		o.refuses(what, "is not in the egress allowlist")
	}
}

func TestIntegrationOrganizationsCannotUseReferencesOfTheDeployment(t *testing.T) {
	o := newOrganizationSources(t)
	t.Setenv("DEPLOYMENT_DSN", o.deployment.dsn)
	t.Setenv("DEPLOYMENT_API", o.deployment.url)
	o.allow(databaseHost(t, o.deployment.dsn), o.deployment.host)
	for name, conn := range o.ont.Connectors {
		conn.DSNRef = "env://DEPLOYMENT_DSN"
		if strings.HasSuffix(name, "_api") {
			conn.DSNRef = "env://DEPLOYMENT_API"
		}
		o.ont.Connectors[name] = conn
	}
	for _, what := range organizationReads {
		o.refuses(what, "has to name a secret of the organization")
	}
}

func TestIntegrationOrganizationsReachTheBaseURLOfTheOntology(t *testing.T) {
	o := newOrganizationSources(t)
	for _, name := range []string{"parts_api", "load_api"} {
		conn := o.ont.Connectors[name]
		conn.DSNRef, conn.BaseURL = "", o.acme.url
		o.ont.Connectors[name] = conn
	}
	for _, what := range []string{"ServicePart", "serviceLoad"} {
		o.refuses(what, "is not in the egress allowlist")
		o.reads("default", what, "deployment")
	}
	o.allow(o.acme.host)
	for _, what := range []string{"ServicePart", "serviceLoad"} {
		o.reads("acme", what, "acme")
	}

	// The base URL may be a system of the deployment, whose host is open to the default organization only.
	o.allow("elsewhere.example.com")
	for _, name := range []string{"parts_api", "load_api"} {
		conn := o.ont.Connectors[name]
		conn.BaseURL = o.deployment.url
		o.ont.Connectors[name] = conn
	}
	for _, what := range []string{"ServicePart", "serviceLoad"} {
		o.refuses(what, "is not in the egress allowlist")
	}
}

func TestIntegrationOrganizationsSendTheirOwnCredentials(t *testing.T) {
	o := newOrganizationSources(t)
	t.Setenv("DEPLOYMENT_TOKEN", "deployment-token")
	o.configure("api", o.acme.url)
	o.allow(o.acme.host)
	authorize := func(ref string) {
		for _, name := range []string{"parts_api", "load_api"} {
			conn := o.ont.Connectors[name]
			conn.AuthSecretRef = ref
			o.ont.Connectors[name] = conn
		}
	}
	for _, what := range []string{"ServicePart", "serviceLoad"} {
		authorize("env://DEPLOYMENT_TOKEN")
		o.reads("default", what, "deployment")
		if o.deployment.authorization != "Bearer deployment-token" {
			t.Errorf("%s: the default organization sends %q", what, o.deployment.authorization)
		}
		o.refuses(what, "authSecretRef has to name a secret of the organization")
		authorize("vault://token")
		o.refuses(what, `the organization has no secret "token"`)
	}
	if o.acme.requests != 0 {
		t.Errorf("%d requests without credentials", o.acme.requests)
	}
	o.configure("token", "acme-token")
	for _, what := range []string{"ServicePart", "serviceLoad"} {
		o.reads("acme", what, "acme")
		if o.acme.authorization != "Bearer acme-token" {
			t.Errorf("%s: acme sends %q", what, o.acme.authorization)
		}
	}
}
