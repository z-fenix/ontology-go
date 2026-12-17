package main

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"log/slog"
	"math"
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

	mux := http.NewServeMux()
	mux.HandleFunc("/telemetry/points", handleTelemetryPoints)
	mux.Handle("/", srv.Handler())

	httpSrv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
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

func handleTelemetryPoints(w http.ResponseWriter, r *http.Request) {
	seriesID := r.URL.Query().Get("seriesId")
	if seriesID == "" {
		seriesID = "egt-9V-SKA"
	}
	now := time.Now().UTC().Truncate(5 * time.Minute)
	from := now.Add(-6 * time.Hour)
	to := now
	if fs := r.URL.Query().Get("from"); fs != "" {
		if t, err := time.Parse(time.RFC3339, fs); err == nil {
			from = t.UTC()
		}
	}
	if ts := r.URL.Query().Get("to"); ts != "" {
		if t, err := time.Parse(time.RFC3339, ts); err == nil {
			to = t.UTC()
		}
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(seriesID))
	phase := float64(h.Sum32()%100) / 10.0
	baseTemp := 615.0 + float64(h.Sum32()%45)

	type pt struct {
		TS      string  `json:"ts"`
		Value   float64 `json:"value"`
		Quality string  `json:"quality"`
	}
	var points []pt
	step := 10 * time.Minute
	for t := from.Truncate(step); !t.After(to) && len(points) < 120; t = t.Add(step) {
		idx := float64(len(points))
		val := baseTemp + 28.0*math.Sin(idx*0.35+phase) + 9.5*math.Cos(idx*0.18)
		points = append(points, pt{
			TS:      t.Format(time.RFC3339),
			Value:   math.Round(val*10) / 10,
			Quality: "GOOD",
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"seriesId": seriesID,
		"unit":     "°C",
		"points":   points,
	})
}
