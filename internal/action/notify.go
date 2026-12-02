package action

import (
	"context"
	"log/slog"

	"github.com/acme/ontology/internal/webhook"
)

// LogNotifier records notifications in the service log. Used for local development and tests;
// production deployments configure ONTO_NOTIFY_URL, which wires up *webhook.WebhookNotifier
// instead (see cmd/action-service).
type LogNotifier struct{}

// Notify implements workflow.Notifier.
func (LogNotifier) Notify(ctx context.Context, in webhook.NotifyInput) error {
	slog.InfoContext(ctx, "notification", "to", in.To, "template", in.Template,
		"actionType", in.ActionType, "actionRid", in.ActionRID, "data", in.Data)
	return nil
}
