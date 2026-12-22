package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/acme/ontology/internal/notify"
)

func newNotifyCmd(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "notify",
		Short: "Inspect in-app notifications, manage Email/Feishu/DingTalk channels, and retry dead-letter deliveries",
	}
	cmd.AddCommand(
		newNotifyInboxCmd(stdout),
		newNotifyReadCmd(stdout),
		newNotifyChannelsCmd(stdout),
		newNotifyCreateChannelCmd(stdout),
		newNotifyTestChannelCmd(stdout),
		newNotifyDeliveriesCmd(stdout),
		newNotifyRetryCmd(stdout),
	)
	return cmd
}

func newNotifyInboxCmd(stdout io.Writer) *cobra.Command {
	var (
		omsURL     string
		unreadOnly bool
		category   string
		ontology   string
		limit      int
		actor      string
		groups     string
		orgID      string
		asJSON     bool
		timeout    time.Duration
	)
	cmd := &cobra.Command{
		Use:   "inbox",
		Short: "List in-app notifications for the active caller",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			qs := url.Values{}
			if unreadOnly {
				qs.Set("unreadOnly", "true")
			}
			if category != "" {
				qs.Set("category", category)
			}
			if ontology != "" {
				qs.Set("ontology", ontology)
			}
			if limit > 0 {
				qs.Set("limit", strconv.Itoa(limit))
			}
			endpoint := strings.TrimRight(omsURL, "/") + "/api/v1/notifications/inbox"
			if enc := qs.Encode(); enc != "" {
				endpoint += "?" + enc
			}
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var wrap struct {
				Data        []notify.InboxItem `json:"data"`
				UnreadCount int                `json:"unreadCount"`
			}
			_ = json.Unmarshal(raw, &wrap)
			fmt.Fprintf(stdout, "Unread: %d\n", wrap.UnreadCount)
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tCATEGORY\tSEVERITY\tREAD\tTITLE")
			for _, it := range wrap.Data {
				readFlag := "unread"
				if it.ReadAt != nil {
					readFlag = "read"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", it.ID, it.Category, it.Severity, readFlag, it.Title)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().BoolVar(&unreadOnly, "unread", false, "show unread notifications only")
	cmd.Flags().StringVar(&category, "category", "", "filter by category")
	cmd.Flags().StringVar(&ontology, "ontology", "", "filter by ontology")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum items to return")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newNotifyReadCmd(stdout io.Writer) *cobra.Command {
	var (
		omsURL  string
		all     bool
		actor   string
		groups  string
		orgID   string
		asJSON  bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "read [notification-id]",
		Short: "Mark one notification (or --all) as read",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			var endpoint string
			if all {
				endpoint = strings.TrimRight(omsURL, "/") + "/api/v1/notifications/inbox/read-all"
			} else if len(args) == 1 {
				endpoint = fmt.Sprintf("%s/api/v1/notifications/inbox/%s/read", strings.TrimRight(omsURL, "/"), url.PathEscape(args[0]))
			} else {
				return fmt.Errorf("provide <notification-id> or --all")
			}
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, nil, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			fmt.Fprintln(stdout, "Marked as read.")
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().BoolVar(&all, "all", false, "mark all unread notifications as read")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newNotifyChannelsCmd(stdout io.Writer) *cobra.Command {
	var (
		omsURL  string
		actor   string
		groups  string
		orgID   string
		asJSON  bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "channels",
		Short: "List configured Email SMTP, Feishu, and DingTalk notification channels",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			endpoint := strings.TrimRight(omsURL, "/") + "/api/v1/notifications/channels"
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var wrap struct {
				Data []notify.Channel `json:"data"`
			}
			_ = json.Unmarshal(raw, &wrap)
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tKIND\tENABLED\tEVENTS\tSECRET_REF")
			for _, ch := range wrap.Data {
				events := "*"
				if len(ch.EventTypes) > 0 {
					events = strings.Join(ch.EventTypes, ",")
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%v\t%s\t%s\n", ch.ID, ch.Name, ch.Kind, ch.Enabled, events, ch.SecretRef)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newNotifyCreateChannelCmd(stdout io.Writer) *cobra.Command {
	var (
		omsURL      string
		name        string
		kind        string
		webhookURL  string
		smtpHost    string
		smtpPort    int
		smtpTLS     string
		smtpUser    string
		fromAddr    string
		secretRef   string
		eventsCSV   string
		ontologyCSV string
		actor       string
		groups      string
		orgID       string
		asJSON      bool
		timeout     time.Duration
	)
	cmd := &cobra.Command{
		Use:   "create-channel",
		Short: "Create an Email SMTP, Feishu, or DingTalk notification channel",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			cfg := map[string]any{}
			upperKind := strings.ToUpper(strings.TrimSpace(kind))
			if upperKind == notify.ChannelEmailSMTP {
				cfg["host"] = smtpHost
				cfg["port"] = smtpPort
				cfg["tlsMode"] = smtpTLS
				cfg["username"] = smtpUser
				cfg["fromAddress"] = fromAddr
			} else {
				cfg["webhookUrl"] = webhookURL
			}
			splitCSV := func(raw string) []string {
				var out []string
				for _, p := range strings.Split(raw, ",") {
					if t := strings.TrimSpace(p); t != "" {
						out = append(out, t)
					}
				}
				return out
			}
			body := notify.ChannelInput{
				Name:          name,
				Kind:          upperKind,
				EventTypes:    splitCSV(eventsCSV),
				OntologyScope: splitCSV(ontologyCSV),
				Config:        cfg,
				SecretRef:     secretRef,
			}
			endpoint := strings.TrimRight(omsURL, "/") + "/api/v1/notifications/channels"
			payload, err := json.Marshal(body)
			if err != nil {
				return err
			}
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var ch notify.Channel
			_ = json.Unmarshal(raw, &ch)
			fmt.Fprintf(stdout, "Created channel %s (%s / %s)\n", ch.ID, ch.Name, ch.Kind)
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&name, "name", "", "channel display name")
	cmd.Flags().StringVar(&kind, "kind", "", "EMAIL_SMTP | FEISHU | DINGTALK")
	cmd.Flags().StringVar(&webhookURL, "webhook-url", "", "Feishu or DingTalk custom bot webhook URL")
	cmd.Flags().StringVar(&smtpHost, "smtp-host", "", "SMTP server host")
	cmd.Flags().IntVar(&smtpPort, "smtp-port", 587, "SMTP server port")
	cmd.Flags().StringVar(&smtpTLS, "smtp-tls", "starttls", "SMTP TLS mode: starttls | tls | none")
	cmd.Flags().StringVar(&smtpUser, "smtp-user", "", "SMTP username")
	cmd.Flags().StringVar(&fromAddr, "from", "", "SMTP from email address")
	cmd.Flags().StringVar(&secretRef, "secret-ref", "", "OMS secret reference (vault://...)")
	cmd.Flags().StringVar(&eventsCSV, "events", "", "comma-separated event categories (empty = all)")
	cmd.Flags().StringVar(&ontologyCSV, "ontologies", "", "comma-separated ontology scope (empty = all)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newNotifyTestChannelCmd(stdout io.Writer) *cobra.Command {
	var (
		omsURL      string
		targetEmail string
		actor       string
		groups      string
		orgID       string
		asJSON      bool
		timeout     time.Duration
	)
	cmd := &cobra.Command{
		Use:   "test-channel <channel-id>",
		Short: "Send a live test message through a notification channel",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/notifications/channels/%s/test", strings.TrimRight(omsURL, "/"), url.PathEscape(args[0]))
			payload, _ := json.Marshal(map[string]string{"targetEmail": targetEmail})
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, payload, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var res notify.TestChannelResult
			_ = json.Unmarshal(raw, &res)
			if res.Success {
				fmt.Fprintf(stdout, "Channel %s (%s) test succeeded in %dms (target: %s)\n", res.ChannelID, res.ChannelKind, res.LatencyMs, res.Target)
			} else {
				fmt.Fprintf(stdout, "Channel %s (%s) test FAILED (%dms): %s\n", res.ChannelID, res.ChannelKind, res.LatencyMs, res.Error)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&targetEmail, "to", "", "optional target email address for EMAIL_SMTP test")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 20*time.Second, "HTTP request timeout")
	return cmd
}

func newNotifyDeliveriesCmd(stdout io.Writer) *cobra.Command {
	var (
		omsURL    string
		status    string
		channelID string
		limit     int
		actor     string
		groups    string
		orgID     string
		asJSON    bool
		timeout   time.Duration
	)
	cmd := &cobra.Command{
		Use:   "deliveries",
		Short: "List outbound notification deliveries and dead letters",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			qs := url.Values{}
			if status != "" {
				qs.Set("status", status)
			}
			if channelID != "" {
				qs.Set("channelId", channelID)
			}
			if limit > 0 {
				qs.Set("limit", strconv.Itoa(limit))
			}
			endpoint := strings.TrimRight(omsURL, "/") + "/api/v1/notifications/deliveries"
			if enc := qs.Encode(); enc != "" {
				endpoint += "?" + enc
			}
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodGet, endpoint, nil, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var wrap struct {
				Data            []notify.Delivery `json:"data"`
				DeadLetterCount int64             `json:"deadLetterCount"`
			}
			_ = json.Unmarshal(raw, &wrap)
			fmt.Fprintf(stdout, "Dead letters: %d\n", wrap.DeadLetterCount)
			tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "DELIVERY_ID\tKIND\tSTATUS\tATTEMPTS\tTARGET\tERROR")
			for _, d := range wrap.Data {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%d/%d\t%s\t%s\n", d.ID, d.ChannelKind, d.Status, d.Attempts, d.MaxAttempts, d.RecipientTarget, d.LastError)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&status, "status", "", "filter by status (PENDING|SENDING|SENT|DEAD_LETTER)")
	cmd.Flags().StringVar(&channelID, "channel", "", "filter by channel ID")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum deliveries to return")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}

func newNotifyRetryCmd(stdout io.Writer) *cobra.Command {
	var (
		omsURL  string
		actor   string
		groups  string
		orgID   string
		asJSON  bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "retry <delivery-id>",
		Short: "Requeue a dead-lettered notification delivery for immediate retry",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(omsURL) == "" {
				return fmt.Errorf("--oms is required (or set $ONTO_OMS_URL)")
			}
			endpoint := fmt.Sprintf("%s/api/v1/notifications/deliveries/%s/retry", strings.TrimRight(omsURL, "/"), url.PathEscape(args[0]))
			raw, err := callServiceJSON(cmd.Context(), timeout, http.MethodPost, endpoint, nil, actor, groups, orgID)
			if err != nil {
				return err
			}
			if asJSON {
				_, err = stdout.Write(append(bytes.TrimSpace(raw), '\n'))
				return err
			}
			var d notify.Delivery
			_ = json.Unmarshal(raw, &d)
			fmt.Fprintf(stdout, "Requeued delivery %s -> %s\n", d.ID, d.Status)
			return nil
		},
	}
	cmd.Flags().StringVar(&omsURL, "oms", os.Getenv("ONTO_OMS_URL"), "OMS base URL (or $ONTO_OMS_URL)")
	cmd.Flags().StringVar(&actor, "actor", "", "actor name for dev-header auth")
	cmd.Flags().StringVar(&groups, "groups", "", "comma-separated actor groups for dev-header auth")
	cmd.Flags().StringVar(&orgID, "org", "", "target tenant org ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output response as JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "HTTP request timeout")
	return cmd
}
