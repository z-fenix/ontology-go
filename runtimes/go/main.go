// Command go-function-runtime is a reference standalone Go function container built on
// pkg/functionsdk, sharing the exact HTTP/JSON runtime protocol with TypeScript and Python.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/acme/ontology/pkg/functionsdk"
)

func main() {
	addr := firstNonEmpty(os.Getenv("ONTO_FUNCTION_ADDR"), os.Getenv("ONTO_RUNTIME_ADDR"), os.Getenv("ONTO_SERVER_ADDR"))
	if addr == "" {
		port := firstNonEmpty(os.Getenv("PORT"), "9100")
		addr = ":" + strings.TrimPrefix(port, ":")
	}
	maxConc, _ := strconv.Atoi(strings.TrimSpace(os.Getenv("ONTO_RUNTIME_MAX_CONCURRENCY")))
	version := firstNonEmpty(os.Getenv("ONTO_RUNTIME_VER"), "v1")

	srv := functionsdk.NewServer(functionsdk.Options{
		Token:          strings.TrimSpace(os.Getenv("ONTO_FUNCTION_RUNTIME_TOKEN")),
		MaxConcurrency: maxConc,
	})

	srv.RegisterQuery("echoSummary", "Reference Go query function echoing caller, version, and input params", func(_ context.Context, req *functionsdk.Request) (any, error) {
		return map[string]any{
			"runtime": "go",
			"version": version,
			"actor":   req.Actor.ID,
			"params":  req.Params,
		}, nil
	})

	srv.RegisterAction("noopAudit", "Reference Go action function returning zero edits after validation", func(_ context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
		if req.Params["reject"] == true {
			return nil, functionsdk.Reject("REFERENCE_REJECTED", "rejected by Go reference function (%s)", version)
		}
		return []functionsdk.Edit{}, nil
	})

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		slog.Info("go function runtime listening", "addr", addr, "version", version)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("go function runtime error", "err", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutCtx)
	fmt.Println("go function runtime stopped")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
