package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/acme/ontology/pkg/functionsdk"
)

func registerHandlers(srv *functionsdk.Server) {
	srv.RegisterAction("createWorkbenchTask", "Create a governed WorkbenchTask (DRAFT) and initial TaskRun.", createWorkbenchTask)
	srv.RegisterAction("copyWorkbenchTask", "Clone task configuration only (never copies files, answers, or signatures).", copyWorkbenchTask)
	srv.RegisterAction("transitionTaskState", "Advance 8-state task lifecycle with strict CANCELLED/COMPLETED terminal guards.", transitionTaskState)
	srv.RegisterAction("reviewReconciliationItem", "Confirm or return a financial reconciliation item without zeroing diffQty.", reviewReconciliationItem)
	srv.RegisterAction("batchConfirmItems", "Batch-confirm only eligible MATCHED / unblocked AUTO_FILLED items (R01/T10/T12).", batchConfirmItems)
	srv.RegisterAction("reviewQuestionItem", "Confirm, modify, or return a questionnaire item; optionally submit a KnowledgeProposal.", reviewQuestionItem)
	srv.RegisterAction("assignQuestionCollaboration", "Assign single-question cross-department collaboration (C01/T14).", assignQuestionCollaboration)
	srv.RegisterAction("submitCollaborationReply", "Submit collaborator reply back into draft pending authorized review (C01/C02).", submitCollaborationReply)
	srv.RegisterAction("reviewKnowledgeProposal", "Independently approve or reject a KnowledgeProposal (P01/K02).", reviewKnowledgeProposal)
	srv.RegisterAction("impactRecheckTask", "Compute affected vs preserved items on knowledge or rule updates (R03/T16).", impactRecheckTask)
	srv.RegisterAction("finalizeTaskDelivery", "Generate DRAFT or locked OFFICIAL TaskDelivery with reviewer & gap gates (R04-R06/T10).", finalizeTaskDelivery)
	srv.RegisterAction("toggleAppOrModel", "Pause/resume a WorkbenchApp or toggle ModelBinding status (A04/A10/T08).", toggleAppOrModel)
	srv.RegisterAction("runRetentionCleanup", "Clear expired temporary upload references while preserving audit & cost history (D03/T20).", runRetentionCleanup)
	srv.RegisterAction("upsertReconciliationItems", "Atomically upsert parsed financial reconciliation items onto a WorkbenchTask.", upsertReconciliationItems)
	srv.RegisterAction("upsertQuestionItems", "Atomically upsert parsed bilingual questionnaire items onto a WorkbenchTask.", upsertQuestionItems)
	srv.RegisterAction("bindKnowledgeSourceAttachment", "Atomically bind a staged S3 attachment to KnowledgeEntry.sourceAttachmentId (P02).", bindKnowledgeSourceAttachment)

	srv.RegisterQuery("explainTaskContext", "Deterministic task-scoped explanation and citation tracing (R07/T08/T18).", explainTaskContext)
	srv.RegisterQuery("computePlatformMetrics", "Operations Overview and Cost/Usage KPIs via OSDK aggregations (A01/A13).", computePlatformMetrics)
}

func main() {
	addr := os.Getenv("ONTO_RUNTIME_ADDR")
	if addr == "" {
		addr = "127.0.0.1:9103"
	}
	srv := functionsdk.NewServer(functionsdk.Options{
		Token:          os.Getenv("ONTO_RUNTIME_TOKEN"),
		MaxConcurrency: 64,
	})
	registerHandlers(srv)

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		slog.Info("enterprise_agent function runtime listening", "addr", addr, "functions", len(srv.Manifest()))
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "err", err)
			os.Exit(1)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()

	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutCtx)
}
