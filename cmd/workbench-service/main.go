// Command workbench-service provides real .xlsx workbook parsing/writeback/export (via excelize/v2),
// R07 governed in-task assistant (deterministic + optional approved OpenAI-compatible proxy),
// and A03/T17 live OpenFGA permission administration for the Enterprise Agent Workbench.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/acme/ontology/internal/authz"
	"github.com/acme/ontology/internal/platform/config"
	"github.com/acme/ontology/internal/platform/obs"
	"github.com/acme/ontology/internal/workbench"
)

const service = "workbench-service"

func main() {
	cfgPath := config.Flag(flag.CommandLine)
	flag.Parse()
	config.MustLoad(service, *cfgPath)

	addr := envOr("ONTO_SERVER_ADDR", ":8085")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer obs.Flush(obs.MustSetup(ctx, service))

	var fga *authz.OpenFGA
	if fgaURL := os.Getenv("ONTO_FGA_URL"); fgaURL != "" && os.Getenv("ONTO_FGA_STORE_ID") != "" {
		fga = authz.NewOpenFGA(fgaURL, os.Getenv("ONTO_FGA_STORE_ID"), os.Getenv("ONTO_FGA_MODEL_ID"))
	}

	srvHandler := &workbench.Server{
		QueryURL:  envOr("ONTO_QUERY_URL", "http://127.0.0.1:8082"),
		ActionURL: envOr("ONTO_ACTION_URL", "http://127.0.0.1:8081"),
		Ontology:  envOr("ONTO_ONTOLOGY", "enterprise_agent"),
		FGA:       fga,
		LLMURL:    os.Getenv("ONTO_ASSISTANT_LLM_URL"),
		LLMAPIKey: os.Getenv("ONTO_ASSISTANT_LLM_API_KEY"),
		LLMModel:  os.Getenv("ONTO_ASSISTANT_LLM_MODEL"),
	}
	if dsn := os.Getenv("ONTO_DB_DSN"); dsn != "" {
		pool, err := obs.NewPool(ctx, dsn)
		if err != nil {
			slog.Error("connect db", "err", err)
			os.Exit(1)
		}
		defer pool.Close()
		srvHandler.DB = pool
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           obs.Handler(srvHandler.Routes()),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		slog.Info("workbench-service listening", "addr", addr, "ontology", srvHandler.Ontology, "fgaEnabled", fga != nil)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "err", err)
			stop()
		}
	}()
	<-ctx.Done()
	shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shut)
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
