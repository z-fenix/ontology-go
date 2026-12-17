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
	srv.RegisterAction("groundAircraft", "Ground an aircraft, open an inspection work order, and escalate open work orders.", groundAircraft)
}

func groundAircraft(ctx context.Context, req *functionsdk.Request) ([]functionsdk.Edit, error) {
	ac := req.Objects["aircraft"]
	if ac == nil {
		return nil, functionsdk.Reject("AIRCRAFT_REQUIRED", "aircraft parameter is required")
	}
	reason := functionsdk.StringVal(req.Params, "reason")
	edits := []functionsdk.Edit{{
		Op:              functionsdk.OpModify,
		Type:            ac.Type,
		PK:              ac.PK,
		ExpectedVersion: functionsdk.Ptr(ac.Version),
		Changes:         map[string]any{"status": "GROUNDED"},
	}}
	open, err := req.Reader.Find(ctx, "WorkOrder", map[string]any{"tailNumber": ac.PK, "status": "OPEN"}, 1000)
	if err != nil {
		return nil, err
	}
	for _, wo := range open {
		edits = append(edits, functionsdk.Edit{
			Op:              functionsdk.OpModify,
			Type:            wo.Type,
			PK:              wo.PK,
			ExpectedVersion: functionsdk.Ptr(wo.Version),
			Changes:         map[string]any{"priority": int64(1)},
		})
	}
	edits = append(edits, functionsdk.Edit{
		Op:   functionsdk.OpCreate,
		Type: "WorkOrder",
		PK:   "@auto",
		Changes: map[string]any{
			"workOrderId": "@auto",
			"summary":     "停场检查：" + reason,
			"status":      "OPEN",
			"priority":    int64(1),
			"tailNumber":  ac.PK,
		},
	})
	return edits, nil
}

func main() {
	addr := os.Getenv("ONTO_FUNCTION_ADDR")
	if addr == "" {
		addr = os.Getenv("ONTO_RUNTIME_ADDR")
	}
	if addr == "" {
		addr = "127.0.0.1:9101"
	}
	srv := functionsdk.NewServer(functionsdk.Options{Token: os.Getenv("ONTO_FUNCTION_RUNTIME_TOKEN")})
	registerHandlers(srv)

	httpSrv := &http.Server{Addr: addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		slog.Info("mro function runtime listening", "addr", addr, "runtime", "mro_fn")
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("mro function runtime error", "err", err)
			stop()
		}
	}()
	<-ctx.Done()
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shut)
}
