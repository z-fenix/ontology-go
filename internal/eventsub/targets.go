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
		return &webhookTarget{hook: wh, exec: exec}, nil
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
		dsn, dial, err := connector.Addresses{Secrets: c.Secrets, Egress: c.Egress}.DSN(ctx, connName, conn)
		if err != nil {
			return nil, fmt.Errorf("kafka connector %q: %w", connName, err)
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
		cl, err := kgo.NewClient(opts...)
		if err != nil {
			return nil, err
		}
		return &kafkaTarget{client: cl, topic: topic, keyField: strings.TrimSpace(sub.Target.Kafka.KeyField)}, nil
	}
	return nil, fmt.Errorf("eventSubscription %q has no delivery target", sub.APIName)
}

type webhookTarget struct {
	hook *spec.Webhook
	exec *webhook.Executor
}

func (t *webhookTarget) Deliver(ctx context.Context, ev DeliveredEvent) error {
	raw, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	var body map[string]any
	if err := exactjson.Unmarshal(raw, &body); err != nil {
		return err
	}
	method := strings.TrimSpace(t.hook.Method)
	if method == "" {
		method = "POST"
	}
	headers := map[string]string{
		"X-Onto-Subscription":    ev.Subscription,
		"X-Onto-Event-Type":      ev.EventType,
		"X-Onto-Delivery-Id":     ev.DeliveryID,
		"X-Onto-Idempotency-Key": ev.DeliveryID,
	}
	_, err = t.exec.Do(ctx, webhook.Request{
		Name:      t.hook.Name,
		Method:    method,
		URL:       t.hook.URL,
		Body:      body,
		TimeoutMs: t.hook.TimeoutMs,
		Auth:      t.hook.Auth,
		Headers:   headers,
	}, ev.DeliveryID)
	return err
}

func (t *webhookTarget) Close() {}

type kafkaTarget struct {
	client   *kgo.Client
	topic    string
	keyField string
}

func (t *kafkaTarget) Deliver(ctx context.Context, ev DeliveredEvent) error {
	value, err := json.Marshal(ev)
	if err != nil {
		return err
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
		Topic: t.topic,
		Key:   []byte(key),
		Value: value,
		Headers: []kgo.RecordHeader{
			{Key: "x-onto-subscription", Value: []byte(ev.Subscription)},
			{Key: "x-onto-event-type", Value: []byte(ev.EventType)},
			{Key: "x-onto-delivery-id", Value: []byte(ev.DeliveryID)},
		},
	}
	return t.client.ProduceSync(ctx, rec).FirstErr()
}

func (t *kafkaTarget) Close() { t.client.Close() }
