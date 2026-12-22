package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acme/ontology/internal/auth"
	"github.com/acme/ontology/internal/notify"
	"github.com/acme/ontology/internal/oms"
	"github.com/acme/ontology/internal/tenant"
)

func TestOntoctlNotifySubcommands(t *testing.T) {
	feishuReceiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer feishuReceiver.Close()

	store := notify.NewMemStore()
	svc := notify.NewService(store, nil, nil, nil)
	h := oms.NewHandler(oms.NewService(nil), nil, auth.HeaderAuthenticator{}, []string{"sys_admin"})
	h.SetNotifications(svc, oms.NewNotifyHub())
	omsSrv := httptest.NewServer(h.Routes())
	defer omsSrv.Close()

	runCLI := func(args ...string) string {
		t.Helper()
		var out, errBuf bytes.Buffer
		cmd := newRootCmd(&out, &errBuf)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("ontoctl %v failed: %v (stderr=%s)", args, err, errBuf.String())
		}
		return out.String()
	}

	// 1. Create Feishu channel via CLI
	chOut := runCLI("notify", "create-channel",
		"--oms", omsSrv.URL, "--actor", "sys_admin", "--groups", "sys_admin",
		"--name", "cli-feishu", "--kind", "FEISHU", "--webhook-url", feishuReceiver.URL, "--json")
	var ch notify.Channel
	if err := json.Unmarshal([]byte(chOut), &ch); err != nil || ch.ID == "" {
		t.Fatalf("unexpected create-channel output: %s", chOut)
	}

	// 2. List channels
	listOut := runCLI("notify", "channels", "--oms", omsSrv.URL, "--actor", "sys_admin", "--groups", "sys_admin")
	if !strings.Contains(listOut, "cli-feishu") {
		t.Fatalf("channels output missing cli-feishu:\n%s", listOut)
	}

	// 3. Test channel
	testOut := runCLI("notify", "test-channel", ch.ID, "--oms", omsSrv.URL, "--actor", "sys_admin", "--groups", "sys_admin")
	if !strings.Contains(testOut, "succeeded") {
		t.Fatalf("expected test-channel success, got:\n%s", testOut)
	}

	// 4. Emit an approval notification and verify inbox + read --all + deliveries
	ctx := tenant.WithOrg(t.Context(), tenant.DefaultOrgID)
	if _, err := svc.Emit(ctx, notify.Event{
		Ontology:       "mro",
		Category:       notify.CategoryActionApproval,
		Severity:       notify.SeverityUrgent,
		Title:          "Approve WO-42",
		RecipientUsers: []string{"reviewer_chen"},
	}); err != nil {
		t.Fatalf("Emit: %v", err)
	}

	inboxOut := runCLI("notify", "inbox", "--oms", omsSrv.URL, "--actor", "reviewer_chen", "--groups", "approvers")
	if !strings.Contains(inboxOut, "Unread: 1") || !strings.Contains(inboxOut, "Approve WO-42") {
		t.Fatalf("unexpected inbox output:\n%s", inboxOut)
	}
	runCLI("notify", "read", "--all", "--oms", omsSrv.URL, "--actor", "reviewer_chen", "--groups", "approvers")
	inboxAfter := runCLI("notify", "inbox", "--oms", omsSrv.URL, "--actor", "reviewer_chen", "--groups", "approvers")
	if !strings.Contains(inboxAfter, "Unread: 0") {
		t.Fatalf("expected Unread: 0 after read --all:\n%s", inboxAfter)
	}

	delivOut := runCLI("notify", "deliveries", "--oms", omsSrv.URL, "--actor", "sys_admin", "--groups", "sys_admin")
	if !strings.Contains(delivOut, "FEISHU") {
		t.Fatalf("expected FEISHU delivery in output:\n%s", delivOut)
	}
}
