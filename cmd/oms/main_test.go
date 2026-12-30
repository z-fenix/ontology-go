package main

import "testing"

func TestFunctionCallbackURL(t *testing.T) {
	for _, c := range []struct{ given, listener, want string }{
		{"http://10.0.0.7:8093/", ":8093", "http://10.0.0.7:8093"},
		{"http://fd00::7:8093", ":8093", "http://[fd00::7]:8093"},
		{"", ":8093", "http://127.0.0.1:8093"},
		{"", "0.0.0.0:8093", "http://127.0.0.1:8093"},
		{"", "[::]:8093", "http://127.0.0.1:8093"},
		{"", "10.0.0.7:8093", "http://10.0.0.7:8093"},
		{"", "", "http://oms:8080"},
	} {
		if got := functionCallbackURL(c.given, c.listener, "http://oms:8080"); got != c.want {
			t.Errorf("functionCallbackURL(%q, %q) = %s, want %s", c.given, c.listener, got, c.want)
		}
	}
}
