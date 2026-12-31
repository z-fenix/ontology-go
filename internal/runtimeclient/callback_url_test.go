package runtimeclient

import "testing"

func TestCallbackURLsOfPodsWithIPv6Addresses(t *testing.T) {
	for given, want := range map[string]string{
		"http://10.0.0.7:8091":             "http://10.0.0.7:8091",
		"http://action-service:8081/":      "http://action-service:8081",
		"http://fd00::1:8091":              "http://[fd00::1]:8091",
		"http://fd00:1:2:3:4:5:6:7:8091/":  "http://[fd00:1:2:3:4:5:6:7]:8091",
		"http://[fd00::1]:8091":            "http://[fd00::1]:8091",
		"https://functions.example.com/cb": "https://functions.example.com/cb",
		"":                                 "",
	} {
		if got := CallbackURL(given); got != want {
			t.Errorf("CallbackURL(%q) = %q, want %q", given, got, want)
		}
		t.Setenv("ONTO_FUNCTION_CALLBACK_URL", given)
		if got := OptionsFromEnv("", "", "", "", nil).CallbackURL; got != want {
			t.Errorf("with ONTO_FUNCTION_CALLBACK_URL=%q the runtimes get %q, want %q", given, got, want)
		}
	}
}
