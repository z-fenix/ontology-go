package spec

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Governed event subscription event edge types and wire envelopes.
const (
	EventSubAdded    = "ADDED"
	EventSubModified = "MODIFIED"
	EventSubRemoved  = "REMOVED"

	EventEnvelopeNative        = "native"
	EventEnvelopeCloudEvents10 = "cloudevents_1_0"
)

// EventSubscriptionKafkaTarget declares a Kafka topic target for an EventSubscription.
type EventSubscriptionKafkaTarget struct {
	Connector string `yaml:"connector" json:"connector"`
	Topic     string `yaml:"topic" json:"topic"`
	KeyField  string `yaml:"keyField,omitempty" json:"keyField,omitempty"`
}

// EventSubscriptionStreamTarget declares an inbound CloudEvents 1.0 SSE / Pull-Ack consumer stream.
type EventSubscriptionStreamTarget struct {
	Enabled        bool `yaml:"enabled" json:"enabled"`
	RetentionHours int  `yaml:"retentionHours,omitempty" json:"retentionHours,omitempty"`
}

// EventSubscriptionTarget selects exactly one delivery target: a fixed-URL webhook, a Kafka connector topic, or an inbound stream.
type EventSubscriptionTarget struct {
	Webhook string                         `yaml:"webhook,omitempty" json:"webhook,omitempty"`
	Kafka   *EventSubscriptionKafkaTarget  `yaml:"kafka,omitempty" json:"kafka,omitempty"`
	Stream  *EventSubscriptionStreamTarget `yaml:"stream,omitempty" json:"stream,omitempty"`
}

// EventSubscription declares a governed, security-trimmed real-time event stream evaluated under
// a dedicated IAM Service Principal's live permissions (Rule ES001).
type EventSubscription struct {
	APIName     string                  `yaml:"apiName" json:"apiName"`
	DisplayName string                  `yaml:"displayName,omitempty" json:"displayName,omitempty"`
	Description string                  `yaml:"description,omitempty" json:"description,omitempty"`
	I18n        I18nMap                 `yaml:"i18n,omitempty" json:"i18n,omitempty"`
	Enabled     bool                    `yaml:"-" json:"enabled"`
	ObjectType  string                  `yaml:"objectType" json:"objectType"`
	PrincipalID string                  `yaml:"principalId" json:"principalId"`
	Purpose     string                  `yaml:"purpose,omitempty" json:"purpose,omitempty"`
	Filter      map[string]any          `yaml:"filter,omitempty" json:"filter,omitempty"`
	Events      []string                `yaml:"events" json:"events"`
	Envelope    string                  `yaml:"envelope,omitempty" json:"envelope,omitempty"` // native (default) | cloudevents_1_0
	Target      EventSubscriptionTarget `yaml:"target" json:"target"`
	Partitions  int                     `yaml:"partitions,omitempty" json:"partitions,omitempty"`
	BatchSize   int                     `yaml:"batchSize,omitempty" json:"batchSize,omitempty"`
	Pos         SourcePos               `yaml:"-" json:"-"`
}

type rawEventSubscription struct {
	APIName     string                  `yaml:"apiName"`
	DisplayName string                  `yaml:"displayName"`
	Description string                  `yaml:"description"`
	I18n        I18nMap                 `yaml:"i18n"`
	Enabled     *bool                   `yaml:"enabled"`
	ObjectType  string                  `yaml:"objectType"`
	PrincipalID string                  `yaml:"principalId"`
	Purpose     string                  `yaml:"purpose"`
	Filter      map[string]any          `yaml:"filter"`
	Events      []string                `yaml:"events"`
	Envelope    string                  `yaml:"envelope"`
	Target      EventSubscriptionTarget `yaml:"target"`
	Partitions  int                     `yaml:"partitions"`
	BatchSize   int                     `yaml:"batchSize"`
}

var validEventSubKinds = map[string]bool{
	EventSubAdded:    true,
	EventSubModified: true,
	EventSubRemoved:  true,
}

func (c *compiler) addEventSubscription(f *File, n *yaml.Node) {
	var r rawEventSubscription
	if c.decode(f.Path, n, &r, "eventSubscription") {
		c.eventSubscriptions = append(c.eventSubscriptions, located[rawEventSubscription]{r, n, f.Path})
	}
}

func (c *compiler) compileEventSubscription(l located[rawEventSubscription]) {
	r, f, n := l.v, l.file, l.node
	p := "eventSubscriptions." + r.APIName
	c.checkKeys(f, n, p, "apiName", "displayName", "description", "i18n", "enabled",
		"objectType", "principalId", "purpose", "filter", "events", "envelope", "target", "partitions", "batchSize")

	if !reMemberName.MatchString(r.APIName) {
		c.errf("ES001", fieldPos(f, n, "apiName"), p+".apiName",
			"eventSubscription apiName %q must match %s", r.APIName, reMemberName)
	}
	if c.out.EventSubscriptions == nil {
		c.out.EventSubscriptions = map[string]*EventSubscription{}
	}
	if prev, dup := c.out.EventSubscriptions[r.APIName]; dup {
		c.errf("ES001", posOf(f, n), p,
			"duplicate eventSubscription %q (first defined at %s)", r.APIName, prev.Pos)
		return
	}

	ot := c.out.ObjectTypes[r.ObjectType]
	if ot == nil {
		c.errf("ES001", fieldPos(f, n, "objectType"), p+".objectType",
			"eventSubscription %q references unknown objectType %q%s", r.APIName, r.ObjectType, didYouMean(r.ObjectType, keys(c.out.ObjectTypes)))
	} else if !ot.HasMaterializedTable() {
		c.errf("ES001", fieldPos(f, n, "objectType"), p+".objectType",
			"eventSubscription %q requires a materialized objectType; %q is VIRTUAL", r.APIName, r.ObjectType)
	}

	principalID := strings.TrimSpace(r.PrincipalID)
	if principalID == "" {
		c.errf("ES001", fieldPos(f, n, "principalId"), p+".principalId",
			"eventSubscription %q must declare a non-empty IAM Service Principal principalId", r.APIName)
	}

	if len(r.Events) == 0 {
		c.errf("ES001", fieldPos(f, n, "events"), p+".events",
			"eventSubscription %q must declare at least one event in [ADDED, MODIFIED, REMOVED]", r.APIName)
	} else {
		seenEv := map[string]bool{}
		for _, ev := range r.Events {
			if !validEventSubKinds[ev] {
				c.errf("ES001", fieldPos(f, n, "events"), p+".events",
					"eventSubscription %q has invalid event %q (must be ADDED, MODIFIED, or REMOVED)", r.APIName, ev)
			} else if seenEv[ev] {
				c.errf("ES001", fieldPos(f, n, "events"), p+".events",
					"eventSubscription %q lists duplicate event %q", r.APIName, ev)
			}
			seenEv[ev] = true
		}
	}

	if len(r.Filter) > 0 && ot != nil {
		if err := validateEventSubFilterMap(ot, r.Filter); err != nil {
			c.errf("ES001", fieldPos(f, n, "filter"), p+".filter",
				"eventSubscription %q filter: %s", r.APIName, err.Error())
		}
	}

	if tn := fieldNode(n, "target"); tn != nil {
		c.checkKeys(f, tn, p+".target", "webhook", "kafka", "stream")
		if kn := fieldNode(tn, "kafka"); kn != nil {
			c.checkKeys(f, kn, p+".target.kafka", "connector", "topic", "keyField")
		}
		if sn := fieldNode(tn, "stream"); sn != nil {
			c.checkKeys(f, sn, p+".target.stream", "enabled", "retentionHours")
		}
	}
	webhookName := strings.TrimSpace(r.Target.Webhook)
	hasWebhook := webhookName != ""
	hasKafka := r.Target.Kafka != nil
	hasStream := r.Target.Stream != nil
	targetCount := 0
	if hasWebhook {
		targetCount++
	}
	if hasKafka {
		targetCount++
	}
	if hasStream {
		targetCount++
	}
	switch {
	case targetCount != 1:
		c.errf("ES001", fieldPos(f, n, "target"), p+".target",
			"eventSubscription %q target must specify exactly one of webhook, kafka, or stream", r.APIName)
	case hasWebhook:
		wh := c.out.Webhooks[webhookName]
		if wh == nil {
			c.errf("ES001", fieldPos(f, n, "target"), p+".target.webhook",
				"eventSubscription %q references unknown webhook %q%s", r.APIName, webhookName, didYouMean(webhookName, keys(c.out.Webhooks)))
		} else if strings.Contains(wh.URL, "{{") {
			c.errf("ES001", fieldPos(f, n, "target"), p+".target.webhook",
				"eventSubscription %q requires a webhook with a fixed URL (no {{...}} placeholders): %q", r.APIName, webhookName)
		}
	case hasKafka:
		k := r.Target.Kafka
		connName := strings.TrimSpace(k.Connector)
		conn, ok := c.out.Connectors[connName]
		if connName == "" || !ok {
			c.errf("ES001", fieldPos(f, n, "target"), p+".target.kafka.connector",
				"eventSubscription %q references unknown kafka connector %q%s", r.APIName, connName, didYouMean(connName, keys(c.out.Connectors)))
		} else if !strings.EqualFold(strings.TrimSpace(conn.Kind), "kafka") {
			c.errf("ES001", fieldPos(f, n, "target"), p+".target.kafka.connector",
				"eventSubscription %q kafka target connector %q must have kind kafka, got %q", r.APIName, connName, conn.Kind)
		}
		topic := strings.TrimSpace(k.Topic)
		if topic == "" && ok {
			topic = strings.TrimSpace(conn.Topic)
		}
		if topic == "" {
			c.errf("ES001", fieldPos(f, n, "target"), p+".target.kafka.topic",
				"eventSubscription %q kafka target requires a non-empty topic", r.APIName)
		}
		if kf := strings.TrimSpace(k.KeyField); kf != "" && ot != nil {
			prop := ot.Properties[kf]
			if prop == nil {
				c.errf("ES001", fieldPos(f, n, "target"), p+".target.kafka.keyField",
					"eventSubscription %q kafka keyField %q is not a property of %s", r.APIName, kf, ot.APIName)
			} else if prop.Cipher != nil || prop.Type.Base == TVector || prop.IsFunctionDerived() {
				c.errf("ES001", fieldPos(f, n, "target"), p+".target.kafka.keyField",
					"eventSubscription %q kafka keyField %s.%s cannot be a cipher, vector, or function-derived property", r.APIName, ot.APIName, kf)
			}
		}
	case hasStream:
		st := r.Target.Stream
		if !st.Enabled {
			c.errf("ES001", fieldPos(f, n, "target"), p+".target.stream.enabled",
				"eventSubscription %q stream target requires enabled: true", r.APIName)
		}
		if st.RetentionHours < 0 || st.RetentionHours > 8760 {
			c.errf("ES001", fieldPos(f, n, "target"), p+".target.stream.retentionHours",
				"eventSubscription %q stream target retentionHours must be between 1 and 8760; got %d", r.APIName, st.RetentionHours)
		}
	}

	if r.Partitions < 0 || r.Partitions > 64 {
		c.errf("ES001", fieldPos(f, n, "partitions"), p+".partitions",
			"eventSubscription %q partitions must be between 1 and 64; got %d", r.APIName, r.Partitions)
	}
	if r.BatchSize < 0 || r.BatchSize > 1000 {
		c.errf("ES001", fieldPos(f, n, "batchSize"), p+".batchSize",
			"eventSubscription %q batchSize must be between 1 and 1000; got %d", r.APIName, r.BatchSize)
	}

	enabled := true
	if r.Enabled != nil {
		enabled = *r.Enabled
	}
	partitions := r.Partitions
	if partitions <= 0 {
		partitions = 1
	}
	batchSize := r.BatchSize
	if batchSize <= 0 {
		batchSize = 100
	}
	displayName := r.DisplayName
	if displayName == "" {
		displayName = r.APIName
	}
	var target EventSubscriptionTarget
	if hasWebhook {
		target.Webhook = webhookName
	} else if hasKafka {
		topic := strings.TrimSpace(r.Target.Kafka.Topic)
		if topic == "" {
			if conn, ok := c.out.Connectors[strings.TrimSpace(r.Target.Kafka.Connector)]; ok {
				topic = strings.TrimSpace(conn.Topic)
			}
		}
		target.Kafka = &EventSubscriptionKafkaTarget{
			Connector: strings.TrimSpace(r.Target.Kafka.Connector),
			Topic:     topic,
			KeyField:  strings.TrimSpace(r.Target.Kafka.KeyField),
		}
	} else if hasStream {
		retHours := r.Target.Stream.RetentionHours
		if retHours <= 0 {
			retHours = 168
		}
		target.Stream = &EventSubscriptionStreamTarget{
			Enabled:        r.Target.Stream.Enabled,
			RetentionHours: retHours,
		}
	}

	purpose := strings.TrimSpace(r.Purpose)
	if purpose != "" && !RePurposeCode.MatchString(purpose) {
		c.errf("ES002", fieldPos(f, n, "purpose"), p+".purpose",
			"eventSubscription %q declares invalid purpose %q (must match %s)", r.APIName, purpose, RePurposeCode)
	}
	if ot != nil && ot.RequirePurpose {
		if purpose == "" {
			c.errf("ES002", fieldPos(f, n, "purpose"), p+".purpose",
				"eventSubscription %q subscribes to purpose-protected objectType %q and must declare a static compliance purpose",
				r.APIName, ot.APIName)
		} else if len(ot.AllowedPurposes) > 0 && !slices.Contains(ot.AllowedPurposes, purpose) {
			c.errf("ES002", fieldPos(f, n, "purpose"), p+".purpose",
				"eventSubscription %q purpose %q is not in objectType %q allowedPurposes %v",
				r.APIName, purpose, ot.APIName, ot.AllowedPurposes)
		}
	}

	envelope := strings.ToLower(strings.TrimSpace(r.Envelope))
	if envelope == "" {
		envelope = EventEnvelopeNative
	}
	if envelope != EventEnvelopeNative && envelope != EventEnvelopeCloudEvents10 {
		c.errf("ES001", fieldPos(f, n, "envelope"), p+".envelope",
			"eventSubscription %q envelope must be %q or %q; got %q", r.APIName, EventEnvelopeNative, EventEnvelopeCloudEvents10, r.Envelope)
		envelope = EventEnvelopeNative
	}

	c.out.EventSubscriptions[r.APIName] = &EventSubscription{
		APIName:     r.APIName,
		DisplayName: displayName,
		Description: r.Description,
		I18n:        r.I18n,
		Enabled:     enabled,
		ObjectType:  r.ObjectType,
		PrincipalID: principalID,
		Purpose:     purpose,
		Filter:      r.Filter,
		Events:      append([]string(nil), r.Events...),
		Envelope:    envelope,
		Target:      target,
		Partitions:  partitions,
		BatchSize:   batchSize,
		Pos:         posOf(f, n),
	}
}

func validateEventSubFilterMap(ot *ObjectType, w map[string]any) error {
	if err := validateHealthWhereMap(ot, w); err != nil {
		return err
	}
	return checkEventSubFilterFields(ot, w)
}

func checkEventSubFilterFields(ot *ObjectType, w map[string]any) error {
	for op, raw := range w {
		switch op {
		case "and", "or":
			items, _ := raw.([]any)
			for _, it := range items {
				if sub, ok := it.(map[string]any); ok {
					if err := checkEventSubFilterFields(ot, sub); err != nil {
						return err
					}
				}
			}
		case "not":
			if sub, ok := raw.(map[string]any); ok {
				if err := checkEventSubFilterFields(ot, sub); err != nil {
					return err
				}
			}
		default:
			if m, ok := raw.(map[string]any); ok {
				field, _ := m["field"].(string)
				root := strings.Split(strings.TrimSpace(field), ".")[0]
				if prop := ot.Properties[root]; prop != nil {
					if prop.Cipher != nil {
						return fmt.Errorf("operator %q cannot filter cipher property %s.%s", op, ot.APIName, root)
					}
					if prop.IsFunctionDerived() {
						return fmt.Errorf("operator %q cannot filter function-derived property %s.%s", op, ot.APIName, root)
					}
				}
			}
		}
	}
	return nil
}

// FilterFields returns the sorted top-level property names referenced anywhere inside sub.Filter.
func (s *EventSubscription) FilterFields() []string {
	if s == nil || len(s.Filter) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var walk func(w map[string]any)
	walk = func(w map[string]any) {
		for op, raw := range w {
			switch op {
			case "and", "or":
				if items, ok := raw.([]any); ok {
					for _, it := range items {
						if sub, ok := it.(map[string]any); ok {
							walk(sub)
						}
					}
				}
			case "not":
				if sub, ok := raw.(map[string]any); ok {
					walk(sub)
				}
			default:
				if m, ok := raw.(map[string]any); ok {
					if f, ok := m["field"].(string); ok {
						root := strings.Split(strings.TrimSpace(f), ".")[0]
						if root != "" {
							seen[root] = true
						}
					}
				}
			}
		}
	}
	walk(s.Filter)
	return keys(seen)
}
