package automate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// ReportSubscriptionPoller periodically wakes query-service's internal scheduled report subscription
// dispatcher for every active tenant organization (multi-replica safe via PG tick claiming).
type ReportSubscriptionPoller struct {
	QueryBaseURL string
	ServiceToken string
	Interval     time.Duration
	Orgs         func(ctx context.Context) ([]string, error)
	HTTPClient   *http.Client
}

// Run ticks until ctx is cancelled.
func (p *ReportSubscriptionPoller) Run(ctx context.Context) {
	if p == nil || strings.TrimSpace(p.QueryBaseURL) == "" || strings.TrimSpace(p.ServiceToken) == "" {
		return
	}
	interval := p.Interval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	p.PollOnce(ctx)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			p.PollOnce(ctx)
		}
	}
}

// PollOnce triggers due report subscriptions and snapshot TTL sweeps across all active orgs.
func (p *ReportSubscriptionPoller) PollOnce(ctx context.Context) {
	if p == nil || p.Orgs == nil {
		return
	}
	orgs, err := p.Orgs(ctx)
	if err != nil {
		slog.WarnContext(ctx, "report subscription poller: list orgs failed", "err", err)
		return
	}
	cli := p.HTTPClient
	if cli == nil {
		cli = &http.Client{Timeout: 60 * time.Second}
	}
	endpoint := strings.TrimRight(strings.TrimSpace(p.QueryBaseURL), "/") + "/internal/report-subscriptions/dispatch"
	for _, orgID := range orgs {
		payload, _ := json.Marshal(map[string]string{"orgId": orgID})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-IAM-Service-Token", p.ServiceToken)
		resp, err := cli.Do(req)
		if err != nil {
			slog.WarnContext(ctx, "report subscription dispatch failed", "org", orgID, "err", err)
			continue
		}
		if resp.StatusCode >= 300 {
			slog.WarnContext(ctx, "report subscription dispatch rejected", "org", orgID, "status", resp.StatusCode)
		}
		_ = resp.Body.Close()
	}
}

var _ = fmt.Sprintf
