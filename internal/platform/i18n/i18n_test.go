package i18n

import (
	"net/http/httptest"
	"testing"
)

func TestLocaleFromRequestAndErrorCatalog(t *testing.T) {
	req := httptest.NewRequest("GET", "/api/v1/test", nil)
	loc, explicit := LocaleFromRequest(req)
	if loc != LocaleZH || explicit {
		t.Fatalf("expected implicit zh-CN, got %q explicit=%v", loc, explicit)
	}

	reqZH := httptest.NewRequest("GET", "/api/v1/test", nil)
	reqZH.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	loc, explicit = LocaleFromRequest(reqZH)
	if loc != LocaleZH || !explicit {
		t.Fatalf("expected explicit zh-CN, got %q explicit=%v", loc, explicit)
	}

	reqEN := httptest.NewRequest("GET", "/api/v1/test", nil)
	reqEN.Header.Set("Accept-Language", "en-US,en;q=0.9")
	loc, explicit = LocaleFromRequest(reqEN)
	if loc != LocaleEN || !explicit {
		t.Fatalf("expected explicit en-US, got %q explicit=%v", loc, explicit)
	}

	reqQuery := httptest.NewRequest("GET", "/api/v1/test?lang=en-US", nil)
	reqQuery.Header.Set("Accept-Language", "zh-CN")
	loc, explicit = LocaleFromRequest(reqQuery)
	if loc != LocaleEN || !explicit {
		t.Fatalf("query lang should override header, got %q explicit=%v", loc, explicit)
	}

	zhMsg := LocalizeError(LocaleZH, "SCENARIO_VERSION_CHANGED", "raw english")
	if zhMsg == "raw english" || zhMsg == "" {
		t.Fatalf("expected Chinese localized message, got %q", zhMsg)
	}
	enMsg := LocalizeError(LocaleEN, "SCENARIO_VERSION_CHANGED", "custom detail")
	if enMsg != "custom detail" {
		t.Fatalf("expected English fallback detail preserved, got %q", enMsg)
	}
}
