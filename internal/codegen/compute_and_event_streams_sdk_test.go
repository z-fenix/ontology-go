package codegen

import (
	"strings"
	"testing"
)

func TestFiveOSDKTokenFileHotReloadAndEventSubscriptions(t *testing.T) {
	ont := example(t)

	tsSrc, err := TypeScript(ont, Options{})
	if err != nil {
		t.Fatalf("TypeScript: %v", err)
	}
	for _, needle := range []string{
		"tokenFile?: string;",
		"ONTO_COMPUTE_TOKEN_FILE",
		"class EventSubscriptionsClient",
		"readonly eventSubscriptions: EventSubscriptionsClient;",
		"/event-subscriptions/${encodeURIComponent(subscriptionName)}/pull",
		"/event-subscriptions/${encodeURIComponent(subscriptionName)}/ack",
		"/event-subscriptions/${encodeURIComponent(subscriptionName)}/stream",
	} {
		if !strings.Contains(string(tsSrc), needle) {
			t.Errorf("TypeScript SDK missing %q", needle)
		}
	}

	reactSrc, err := React(ont, Options{})
	if err != nil {
		t.Fatalf("React: %v", err)
	}
	for _, needle := range []string{
		"export function useEventSubscriptionStream(",
		"client.eventSubscriptions.stream(",
		"client.eventSubscriptions.ack(",
	} {
		if !strings.Contains(string(reactSrc), needle) {
			t.Errorf("React SDK missing %q", needle)
		}
	}

	pySrc, err := Python(ont, Options{})
	if err != nil {
		t.Fatalf("Python: %v", err)
	}
	for _, needle := range []string{
		"def _token_file_provider(path: str)",
		"ONTO_COMPUTE_TOKEN_FILE",
		"class EventSubscriptionsAPI:",
		"self.event_subscriptions = EventSubscriptionsAPI(t)",
		"token_file: Optional[str] = None",
	} {
		if !strings.Contains(string(pySrc), needle) {
			t.Errorf("Python SDK missing %q", needle)
		}
	}

	javaSrc, err := Java(ont, Options{})
	if err != nil {
		t.Fatalf("Java: %v", err)
	}
	for _, needle := range []string{
		"public ClientOptions tokenFile(java.nio.file.Path path)",
		"ONTO_COMPUTE_TOKEN_FILE",
		"public static final class EventSubscriptionsApi",
		"public final EventSubscriptionsApi eventSubscriptions;",
	} {
		if !strings.Contains(string(javaSrc), needle) {
			t.Errorf("Java SDK missing %q", needle)
		}
	}

	goSrc, err := Go(ont, Options{})
	if err != nil {
		t.Fatalf("Go: %v", err)
	}
	for _, needle := range []string{
		"TokenFile  string",
		"func TokenFileProvider(path string)",
		"func WithTokenFile(opts ClientOptions, path string)",
		"ONTO_COMPUTE_TOKEN_FILE",
		"type EventSubscriptionsClient struct",
		"EventSubscriptions *EventSubscriptionsClient",
	} {
		if !strings.Contains(string(goSrc), needle) {
			t.Errorf("Go SDK missing %q", needle)
		}
	}
}
