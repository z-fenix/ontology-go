package action

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/pkg/functionsdk"
)

// compileLedgerOntology has a link type whose foreign key is on the object it links to, and one with a join table.
func compileLedgerOntology(t *testing.T) *spec.CompiledOntology {
	t.Helper()
	files := fstest.MapFS{
		"ontology.yaml": &fstest.MapFile{Data: []byte("ontology:\n  apiName: ledger_test\n  displayName: Ledger\n  connectors:\n    ledger_db: { kind: postgres, dsnRef: \"vault://ledger/db\" }\n")},
		"objects/ledger.yaml": &fstest.MapFile{Data: []byte(`objectTypes:
  - apiName: Account
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      balance: long
  - apiName: Payment
    primaryKey: id
    titleProperty: id
    properties:
      id: { type: string, required: true }
      accountId: string
      note: string
`)},
		"links/ledger.yaml": &fstest.MapFile{Data: []byte(`linkTypes:
  - apiName: accountPayments
    from: { objectType: Account, apiName: payments, cardinality: MANY }
    to: { objectType: Payment, apiName: account, cardinality: ONE }
    foreignKey: { on: Payment, property: accountId }
  - apiName: accountWatchers
    from: { objectType: Account, apiName: watchedPayments, cardinality: MANY }
    to: { objectType: Payment, apiName: watchingAccounts, cardinality: MANY }
    joinTable: { connector: ledger_db, table: public.account_watchers, fromColumn: account_id, toColumn: payment_id }
`)},
		"actions/ledger.yaml": &fstest.MapFile{Data: []byte(`actionTypes:
  - apiName: withdraw
    parameters:
      account: { type: objectRef<Account>, required: true }
      amount: { type: long, required: true }
    function: { runtime: ledger_fn, ref: withdraw }
  - apiName: book
    parameters:
      account: { type: objectRef<Account>, required: true }
      payment: { type: objectRef<Payment>, required: true }
    function: { runtime: ledger_fn, ref: book }
  - apiName: assignPayment
    parameters:
      account: { type: objectRef<Account>, required: true }
      payment: { type: objectRef<Payment>, required: true }
    rules:
      - addLink: { linkType: accountPayments, from: "{{account}}", to: "{{payment}}" }
  - apiName: releasePayment
    parameters:
      account: { type: objectRef<Account>, required: true }
      payment: { type: objectRef<Payment>, required: true }
    rules:
      - removeLink: { linkType: accountPayments, from: "{{account}}", to: "{{payment}}" }
`)},
	}
	loaded, d := spec.LoadFS(files, "mem")
	if d.HasErrors(false) {
		t.Fatalf("load: %v", d)
	}
	ont, d := spec.Compile(loaded)
	if d.HasErrors(false) {
		t.Fatalf("compile: %v", d)
	}
	ont.Version = 1
	return ont
}

// bookWith runs the action book, whose function returns edits. Account A-1 has version 3 and payment P-1 version 7.
func bookWith(t *testing.T, edits ...functionsdk.Edit) (*fakeCommitter, error) {
	t.Helper()
	account := obj("Account", "A-1", map[string]any{"id": "A-1", "balance": int64(100)})
	payment := obj("Payment", "P-1", map[string]any{"id": "P-1", "accountId": "A-1"})
	account.Version, payment.Version = 3, 7
	c := &fakeCommitter{}
	e := &Engine{Ontologies: fakeOnt{compileLedgerOntology(t)}, Authz: fakeAuthz{}, Committer: c,
		Objects: &fakeObjects{objs: map[objstore.ObjectRef]*objstore.Object{account.Ref: account, payment.Ref: payment}}}
	mountActionSDK(t, e, "ledger_fn", "book", func(context.Context, *functionsdk.Request) ([]functionsdk.Edit, error) { return edits, nil })
	_, err := e.Apply(context.Background(), ApplyRequest{ActionType: "book", Actor: user, Mode: ModeApply,
		Parameters: map[string]any{"account": "A-1", "payment": "P-1"}})
	return c, err
}

func TestFunctionEditsNeedTheVersionTheyAreBasedOn(t *testing.T) {
	v := functionsdk.Ptr[int64]
	balance, note := map[string]any{"balance": 20}, map[string]any{"note": "x"}
	link := func(op functionsdk.EditOp, linkType string, account, payment *int64) functionsdk.Edit {
		return functionsdk.Edit{Op: op, Type: "Account", PK: "A-1", LinkType: linkType, ExpectedVersion: account,
			Target: &functionsdk.TargetRef{Type: "Payment", PK: "P-1", ExpectedVersion: payment}}
	}
	for name, tc := range map[string]struct {
		edits   []functionsdk.Edit
		refused string  // what the message names; empty if the edits are accepted
		want    []int64 // the versions that are checked with the commit
	}{
		"modify":         {edits: []functionsdk.Edit{{Op: functionsdk.OpModify, Type: "Account", PK: "A-1", Changes: balance}}, refused: "edit 0: MODIFY needs expectedVersion"},
		"delete":         {edits: []functionsdk.Edit{{Op: functionsdk.OpDelete, Type: "Account", PK: "A-1"}}, refused: "edit 0: DELETE needs expectedVersion"},
		"version zero":   {edits: []functionsdk.Edit{{Op: functionsdk.OpModify, Type: "Account", PK: "A-1", Changes: balance, ExpectedVersion: v(0)}}, refused: "MODIFY needs expectedVersion"},
		"negative":       {edits: []functionsdk.Edit{{Op: functionsdk.OpModify, Type: "Account", PK: "A-1", Changes: balance, ExpectedVersion: v(-1)}}, refused: "MODIFY needs expectedVersion"},
		"later edit":     {edits: []functionsdk.Edit{{Op: functionsdk.OpModify, Type: "Account", PK: "A-1", Changes: balance, ExpectedVersion: v(3)}, {Op: functionsdk.OpModify, Type: "Payment", PK: "P-1", Changes: note}}, refused: "edit 1: MODIFY needs expectedVersion"},
		"link":           {edits: []functionsdk.Edit{link(functionsdk.OpLink, "accountPayments", nil, nil)}, refused: "LINK needs target.expectedVersion"},
		"link, one end":  {edits: []functionsdk.Edit{link(functionsdk.OpLink, "accountPayments", v(3), nil)}, refused: "LINK needs target.expectedVersion"},
		"unlink":         {edits: []functionsdk.Edit{link(functionsdk.OpUnlink, "accountPayments", v(3), nil)}, refused: "UNLINK needs target.expectedVersion"},
		"given":          {edits: []functionsdk.Edit{{Op: functionsdk.OpModify, Type: "Account", PK: "A-1", Changes: balance, ExpectedVersion: v(3)}}, want: []int64{3}},
		"linked payment": {edits: []functionsdk.Edit{link(functionsdk.OpLink, "accountPayments", v(3), v(7))}, want: []int64{7}},
		"join table":     {edits: []functionsdk.Edit{link(functionsdk.OpLink, "accountWatchers", nil, nil)}, want: []int64{0}},
		"object created by the same call": {edits: []functionsdk.Edit{
			{Op: functionsdk.OpCreate, Type: "Payment", PK: "P-2", Changes: map[string]any{"id": "P-2"}},
			{Op: functionsdk.OpModify, Type: "Payment", PK: "P-2", Changes: note},
			{Op: functionsdk.OpLink, Type: "Account", PK: "A-1", LinkType: "accountPayments", Target: &functionsdk.TargetRef{Type: "Payment", PK: "P-2"}},
		}, want: []int64{0, 0, 0}},
		"second edit of an object": {edits: []functionsdk.Edit{
			{Op: functionsdk.OpModify, Type: "Account", PK: "A-1", Changes: balance, ExpectedVersion: v(3)},
			{Op: functionsdk.OpModify, Type: "Account", PK: "A-1", Changes: map[string]any{"balance": 10}},
		}, want: []int64{3, 0}},
		// The function need not know whether the object exists, so the platform looks it up.
		"create or modify": {edits: []functionsdk.Edit{{Op: functionsdk.OpCreateOrModify, Type: "Account", PK: "A-1", Changes: balance}}, want: []int64{3}},
	} {
		t.Run(name, func(t *testing.T) {
			c, err := bookWith(t, tc.edits...)
			if tc.refused != "" {
				if err == nil || code(t, err) != "EDIT_VALIDATION_FAILED" || apperr.As(err).HTTPStatus != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), tc.refused) {
					t.Errorf("err = %v, want EDIT_VALIDATION_FAILED with %q", err, tc.refused)
				}
				if len(c.commits) != 0 {
					t.Error("the edits were committed")
				}
				return
			}
			if err != nil || len(c.commits) != 1 {
				t.Fatalf("err = %v, commits = %d", err, len(c.commits))
			}
			for i, ed := range c.commits[0].Edits {
				if ed.ExpectedVersion != tc.want[i] {
					t.Errorf("edit %d checks version %d, want %d", i, ed.ExpectedVersion, tc.want[i])
				}
			}
		})
	}
}

// A function that read an object and gives its version must not create the object again after it was deleted.
func TestCreateOrModifyWithVersionNeedsTheObject(t *testing.T) {
	c, err := bookWith(t, functionsdk.Edit{Op: functionsdk.OpCreateOrModify, Type: "Payment", PK: "P-GONE",
		Changes: map[string]any{"note": "x"}, ExpectedVersion: functionsdk.Ptr[int64](4)})
	if err == nil || code(t, err) != "STALE_OBJECT" || len(c.commits) != 0 {
		t.Errorf("err = %v, commits = %d; want STALE_OBJECT", err, len(c.commits))
	}
}

// What waits for an approval or for its time notes the version of the object that a link changes, not of the other end.
func TestVersionsNotedForLinksAreThoseOfTheChangedObject(t *testing.T) {
	ont := compileLedgerOntology(t)
	account, payment := objstore.ObjectRef{Type: "Account", PK: "A-1"}, objstore.ObjectRef{Type: "Payment", PK: "P-1"}
	got := captureTargetVersions(ont, map[objstore.ObjectRef]*objstore.Object{account: {Ref: account, Version: 3}},
		[]objstore.Edit{{Op: objstore.OpLink, LinkType: "accountPayments", Ref: account, Target: payment, ExpectedVersion: 7}})
	if got["Account:A-1"] != 3 || got["Payment:P-1"] != 7 {
		t.Errorf("versions = %v, want 3 for the account and 7 for the payment", got)
	}
}
