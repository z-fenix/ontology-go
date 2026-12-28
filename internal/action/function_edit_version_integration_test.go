//go:build integration

package action

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/pkg/functionsdk"
)

func TestIntegrationFunctionEditsDoNotOverwriteConcurrentChanges(t *testing.T) {
	dsn := os.Getenv("ONTO_TEST_DSN")
	if dsn == "" {
		t.Skip("ONTO_TEST_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ont := compileLedgerOntology(t)
	ont.APIName = fmt.Sprintf("ledger_%d", time.Now().UnixNano())
	ddl, err := objstore.GenerateDDL(ont)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range append([]string{`DROP SCHEMA IF EXISTS obj CASCADE`}, ddl...) {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	store := objstore.New(pool)
	eng := &Engine{Ontologies: fakeOnt{ont}, Objects: store, Authz: authz.AllowAll{}, Committer: NewPGCommitter(pool, store)}

	account := func(id string) objstore.ObjectRef { return objstore.ObjectRef{Type: "Account", PK: id} }
	payment := func(id string) objstore.ObjectRef { return objstore.ObjectRef{Type: "Payment", PK: id} }
	edit := func(t *testing.T, edits ...objstore.Edit) {
		t.Helper()
		if _, err := store.ApplyEdits(ctx, pool, ont, edits); err != nil {
			t.Fatal(err)
		}
	}
	create := func(t *testing.T, id string) {
		t.Helper()
		edit(t, objstore.Edit{Op: objstore.OpCreate, Ref: account(id), Changes: map[string]any{"balance": int64(100)}},
			objstore.Edit{Op: objstore.OpCreate, Ref: payment(id), Changes: map[string]any{}},
			objstore.Edit{Op: objstore.OpModify, Ref: payment(id), Changes: map[string]any{"note": "a later version than the account"}})
	}
	get := func(t *testing.T, ref objstore.ObjectRef) *objstore.Object {
		t.Helper()
		o, err := store.Get(ctx, ont, ref)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	request := func(action, id string) ApplyRequest {
		return ApplyRequest{ActionType: action, Actor: member("alice"), Mode: ModeApply, Parameters: map[string]any{"account": id, "payment": id}}
	}

	t.Run("two withdrawals", func(t *testing.T) {
		create(t, "both")
		var arrived sync.WaitGroup // the first call of each withdrawal waits for the other, so both read a balance of 100
		arrived.Add(2)
		var mu sync.Mutex
		calls := 0
		mountActionSDK(t, eng, "ledger_fn", "withdraw", func(_ context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
			mu.Lock()
			calls++
			first := calls <= 2
			mu.Unlock()
			if first {
				arrived.Done()
				arrived.Wait()
			}
			acc := req.Objects["account"]
			balance, err := acc.Props["balance"].(json.Number).Int64()
			if err != nil {
				return nil, err
			}
			if balance < 80 {
				return nil, functionsdk.Reject("INSUFFICIENT_BALANCE", "balance is %d", balance)
			}
			return []functionsdk.Edit{{Op: functionsdk.OpModify, Type: acc.Type, PK: acc.PK, ExpectedVersion: &acc.Version,
				Changes: map[string]any{"balance": balance - 80}}}, nil
		})
		errs := make([]error, 2)
		var done sync.WaitGroup
		for i := range errs {
			done.Go(func() {
				_, errs[i] = eng.Apply(ctx, ApplyRequest{ActionType: "withdraw", Actor: member("alice"), Mode: ModeApply,
					Parameters: map[string]any{"account": "both", "amount": 80}})
			})
		}
		done.Wait()
		refused := errs[0]
		if refused == nil {
			refused = errs[1]
		}
		if (errs[0] == nil) == (errs[1] == nil) || code(t, refused) != "INSUFFICIENT_BALANCE" {
			t.Errorf("errors = %v; want one withdrawal refused for its balance", errs)
		}
		if got := get(t, account("both")).Props["balance"]; got != int64(20) {
			t.Errorf("balance = %v, want 20", got)
		}
	})

	linkTo := func(op functionsdk.EditOp, req *functionsdk.Request) functionsdk.Edit {
		acc, pay := req.Objects["account"], req.Objects["payment"]
		return functionsdk.Edit{Op: op, Type: acc.Type, PK: acc.PK, LinkType: "accountPayments", ExpectedVersion: &acc.Version,
			Target: &functionsdk.TargetRef{Type: pay.Type, PK: pay.PK, ExpectedVersion: &pay.Version}}
	}

	t.Run("link by a function", func(t *testing.T) {
		create(t, "linked")
		changed := false
		mountActionSDK(t, eng, "ledger_fn", "book", func(_ context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
			if req.Objects["payment"].Props["accountId"] != nil {
				return nil, functionsdk.Reject("ALREADY_BOOKED", "the payment belongs to an account")
			}
			if !changed { // someone else books the payment meanwhile
				changed = true
				edit(t, objstore.Edit{Op: objstore.OpModify, Ref: payment("linked"), Changes: map[string]any{"accountId": "other"}})
			}
			return []functionsdk.Edit{linkTo(functionsdk.OpLink, req)}, nil
		})
		_, err := eng.Apply(ctx, request("book", "linked"))
		if err == nil || code(t, err) != "ALREADY_BOOKED" {
			t.Errorf("err = %v, want ALREADY_BOOKED", err)
		}
		if got := get(t, payment("linked")).Props["accountId"]; got != "other" {
			t.Errorf("the payment belongs to %v, want other", got)
		}
	})

	t.Run("link by a rule", func(t *testing.T) {
		create(t, "rule")
		for _, step := range []struct {
			action string
			want   any
		}{{"assignPayment", "rule"}, {"releasePayment", nil}} {
			if _, err := eng.Apply(ctx, request(step.action, "rule")); err != nil {
				t.Fatalf("%s: %v", step.action, err)
			}
			if got := get(t, payment("rule")).Props["accountId"]; got != step.want {
				t.Errorf("%s: the payment belongs to %v, want %v", step.action, got, step.want)
			}
		}
	})

	t.Run("atomic batch", func(t *testing.T) {
		create(t, "batch")
		var seen []any
		mountActionSDK(t, eng, "ledger_fn", "book", func(_ context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
			seen = append(seen, req.Objects["payment"].Props["accountId"])
			if len(seen) == 1 {
				return []functionsdk.Edit{linkTo(functionsdk.OpLink, req)}, nil
			}
			return []functionsdk.Edit{linkTo(functionsdk.OpUnlink, req)}, nil
		})
		if _, err := eng.ApplyBatchAtomic(ctx, []ApplyRequest{request("book", "batch"), request("book", "batch")}); err != nil {
			t.Fatal(err)
		}
		if len(seen) != 2 || seen[0] != nil || seen[1] != "batch" {
			t.Errorf("the calls saw the accounts %v, want none and then batch", seen)
		}
		if got := get(t, payment("batch")).Props["accountId"]; got != nil {
			t.Errorf("the payment still belongs to %v", got)
		}
	})

	t.Run("atomic batch of an object that is found, not given", func(t *testing.T) {
		create(t, "found")
		mountActionSDK(t, eng, "ledger_fn", "withdraw", func(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
			found, err := req.Reader.Find(ctx, "Payment", map[string]any{"id": "found"}, 10)
			if err != nil || len(found) != 1 {
				return nil, fmt.Errorf("found %d payments: %v", len(found), err)
			}
			return []functionsdk.Edit{{Op: functionsdk.OpModify, Type: "Payment", PK: "found", ExpectedVersion: &found[0].Version,
				Changes: map[string]any{"note": fmt.Sprint(found[0].Props["note"], "+", req.Params["amount"])}}}, nil
		})
		withdraw := func(amount int) ApplyRequest {
			return ApplyRequest{ActionType: "withdraw", Actor: member("alice"), Mode: ModeApply, Parameters: map[string]any{"account": "found", "amount": amount}}
		}
		if _, err := eng.ApplyBatchAtomic(ctx, []ApplyRequest{withdraw(1), withdraw(2)}); err != nil {
			t.Fatal(err)
		}
		if got := get(t, payment("found")).Props["note"]; got != "a later version than the account+1+2" {
			t.Errorf("note = %q: the second run did not see what the first one wrote", got)
		}
	})
}
