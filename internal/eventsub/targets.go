package eventsub

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/acme/ontology/internal/connector"
	"github.com/acme/ontology/internal/indexer"
	"github.com/acme/ontology/internal/platform/exactjson"
	"github.com/acme/ontology/internal/secrets"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/webhook"
)

// Target delivers one security-trimmed DeliveredEvent to a webhook or Kafka topic.
type Target interface {
	Deliver(ctx context.Context, ev DeliveredEvent) error
	Close()
}

// TargetOpener resolves and opens a delivery Target for one EventSubscription.
type TargetOpener interface {
	Open(ctx context.Context, ont *spec.CompiledOntology, sub *spec.EventSubscription) (Target, error)
}

// Connectors opens webhook and Kafka targets using the platform egress allowlist and secret provider.
type Connectors struct {
	Egress  *secrets.EgressStore
	Secrets webhook.SecretProvider
}

// Open resolves sub.Target into a webhook or Kafka Target.
func (c *Connectors) Open(ctx context.Context, ont *spec.CompiledOntology, sub *spec.EventSubscription) (Target, error) {
	if sub == nil {
		return nil, fmt.Errorf("eventSubscription is nil")
	}
	if whName := strings.TrimSpace(sub.Target.Webhook); whName != "" {
		wh := ont.Webhooks[whName]
		if wh == nil {
			return nil, fmt.Errorf("webhook %q is not declared", whName)
		}
		if strings.Contains(wh.URL, "{{") {
			return nil, fmt.Errorf("webhook %q has a templated URL, which eventSubscriptions forbid", whName)
		}
		exec := webhook.NewExecutor(c.Secrets, nil)
		exec.Egress = c.Egress
		return &webhookTarget{hook: wh, exec: exec, envelope: effectiveEventEnvelope(sub.Envelope)}, nil
	}
	if sub.Target.Kafka != nil {
		connName := strings.TrimSpace(sub.Target.Kafka.Connector)
		conn, ok := ont.Connectors[connName]
		if !ok {
			return nil, fmt.Errorf("kafka connector %q is not declared", connName)
		}
		topic := strings.TrimSpace(sub.Target.Kafka.Topic)
		if topic == "" {
			topic = strings.TrimSpace(conn.Topic)
		}
		if topic == "" {
			return nil, fmt.Errorf("kafka target topic is empty")
		}
		addr := connector.Addresses{Secrets: c.Secrets, Egress: c.Egress}
		dsn, dial, err := addr.DSN(ctx, connName, conn)
		if err != nil {
			return nil, fmt.Errorf("kafka connector %q: %w", connName, err)
		}
		tlsCfg, err := addr.TLSConfig(ctx, conn.TLS)
		if err != nil {
			return nil, fmt.Errorf("kafka connector %q tls: %w", connName, err)
		}
		opts := []kgo.Opt{
			kgo.SeedBrokers(indexer.ParseKafkaBrokers(dsn)...),
			kgo.ClientID("ontology-eventsub"),
			kgo.DialTimeout(10 * time.Second),
			kgo.RecordDeliveryTimeout(30 * time.Second),
		}
		if dial != nil {
			opts = append(opts, kgo.Dialer(dial))
		}
		if tlsCfg != nil {
			opts = append(opts, kgo.DialTLSConfig(tlsCfg))
		}
		cl, err := kgo.NewClient(opts...)
		if err != nil {
			return nil, err
		}
		return &kafkaTarget{
			client:   cl,
			topic:    topic,
			keyField: strings.TrimSpace(sub.Target.Kafka.KeyField),
			envelope: effectiveEventEnvelope(sub.Envelope),
		}, nil
	}
	return nil, fmt.Errorf("eventSubscription %q has no delivery target", sub.APIName)
}

func effectiveEventEnvelope(env string) string {
	if strings.EqualFold(strings.TrimSpace(env), spec.EventEnvelopeCloudEvents10) {
		return spec.EventEnvelopeCloudEvents10
	}
	return spec.EventEnvelopeNative
}

// FormatCloudEvent10 wraps a security-trimmed DeliveredEvent in a CNCF CloudEvents 1.0 JSON envelope
// and returns the corresponding binary-mode attribute map (specversion, id, source, type, subject, time).
func FormatCloudEvent10(ev DeliveredEvent) (map[string]any, map[string]string) {
	ceSource := fmt.Sprintf("/ontologies/%s/subscriptions/%s", ev.Ontology, ev.Subscription)
	ceType := fmt.Sprintf("com.ontology.%s.%s.%s", ev.Ontology, ev.ObjectType, strings.ToLower(ev.EventType))
	ceSubject := fmt.Sprintf("%s/%s", ev.ObjectType, ev.PK)
	ceTime := ev.OccurredAt.UTC().Format(time.RFC3339)
	data := map[string]any{
		"ontology":     ev.Ontology,
		"subscription": ev.Subscription,
		"eventType":    ev.EventType,
		"objectType":   ev.ObjectType,
		"pk":           ev.PK,
		"outboxId":     ev.OutboxID,
		"occurredAt":   ceTime,
	}
	if ev.Properties != nil {
		data["properties"] = ev.Properties
	}
	if len(ev.Redacted) > 0 {
		data["__redacted"] = ev.Redacted
	}
	if len(ev.ChangedFields) > 0 {
		data["changedFields"] = ev.ChangedFields
	}
	envelope := map[string]any{
		"specversion":     "1.0",
		"id":              ev.DeliveryID,
		"source":          ceSource,
		"type":            ceType,
		"subject":         ceSubject,
		"time":            ceTime,
		"datacontenttype": "application/json",
		"data":            data,
	}
	attrs := map[string]string{
		"specversion":     "1.0",
		"id":              ev.DeliveryID,
		"source":          ceSource,
		"type":            ceType,
		"subject":         ceSubject,
		"time":            ceTime,
		"datacontenttype": "application/json",
	}
	return envelope, attrs
}

type webhookTarget struct {
	hook     *spec.Webhook
	exec     *webhook.Executor
	envelope string
}

func (t *webhookTarget) Deliver(ctx context.Context, ev DeliveredEvent) error {
	var body map[string]any
	headers := map[string]string{
		"X-Onto-Subscription":    ev.Subscription,
		"X-Onto-Event-Type":      ev.EventType,
		"X-Onto-Delivery-Id":     ev.DeliveryID,
		"X-Onto-Idempotency-Key": ev.DeliveryID,
	}
	if t.envelope == spec.EventEnvelopeCloudEvents10 {
		ceBody, ceAttrs := FormatCloudEvent10(ev)
		body = ceBody
		headers["Content-Type"] = "application/cloudevents+json; charset=utf-8"
		for k, v := range ceAttrs {
			headers["ce-"+k] = v
		}
	} else {
		raw, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		if err := exactjson.Unmarshal(raw, &body); err != nil {
			return err
		}
	}
	method := strings.TrimSpace(t.hook.Method)
	if method == "" {
		method = "POST"
	}
	_, err := t.exec.Do(ctx, webhook.Request{
		Name:      t.hook.Name,
		Method:    method,
		URL:       t.hook.URL,
		Body:      body,
		TimeoutMs: t.hook.TimeoutMs,
		Auth:      t.hook.Auth,
		TLS:       t.hook.TLS,
		Headers:   headers,
	}, ev.DeliveryID)
	return err
}

func (t *webhookTarget) Close() {}

type kafkaTarget struct {
	client   *kgo.Client
	topic    string
	keyField string
	envelope string
}

func (t *kafkaTarget) Deliver(ctx context.Context, ev DeliveredEvent) error {
	var value []byte
	var err error
	hdrs := []kgo.RecordHeader{
		{Key: "x-onto-subscription", Value: []byte(ev.Subscription)},
		{Key: "x-onto-event-type", Value: []byte(ev.EventType)},
		{Key: "x-onto-delivery-id", Value: []byte(ev.DeliveryID)},
	}
	if t.envelope == spec.EventEnvelopeCloudEvents10 {
		ceBody, ceAttrs := FormatCloudEvent10(ev)
		value, err = json.Marshal(ceBody)
		if err != nil {
			return err
		}
		hdrs = append(hdrs, kgo.RecordHeader{Key: "content-type", Value: []byte("application/cloudevents+json; charset=utf-8")})
		for _, k := range []string{"specversion", "id", "source", "type", "subject", "time", "datacontenttype"} {
			hdrs = append(hdrs, kgo.RecordHeader{Key: "ce_" + k, Value: []byte(ceAttrs[k])})
		}
	} else {
		value, err = json.Marshal(ev)
		if err != nil {
			return err
		}
	}
	key := ev.PK
	if t.keyField != "" && ev.Properties != nil {
		if v, ok := ev.Properties[t.keyField]; ok && v != nil {
			if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
				key = s
			}
		}
	}
	rec := &kgo.Record{
		Topic:   t.topic,
		Key:     []byte(key),
		Value:   value,
		Headers: hdrs,
	}
	return t.client.ProduceSync(ctx, rec).FirstErr()
}

func (t *kafkaTarget) Close() { t.client.Close() }
