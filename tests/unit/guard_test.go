package unit

import (
	"testing"

	"github.com/kinotab/kinotab/core/guard"
)

func TestValidateURL(t *testing.T) {
	allowed := []struct {
		raw       string
		allowFile bool
		wantPref  string
	}{
		{"localhost:3000", false, "http://localhost:3000"},
		{"127.0.0.1:8080/app", false, "http://127.0.0.1:8080/app"},
		{"192.168.1.42:5173", false, "http://192.168.1.42:5173"},
		{"example.com", false, "https://example.com"},
		{"https://example.com/path", false, "https://example.com/path"},
		{"file:///tmp/index.html", true, "file:///tmp/index.html"},
	}
	for _, tc := range allowed {
		u, err := guard.ValidateURL(tc.raw, tc.allowFile)
		if err != nil {
			t.Fatalf("ValidateURL(%q, %t) unexpected error: %v", tc.raw, tc.allowFile, err)
		}
		if u.String() != tc.wantPref {
			t.Fatalf("ValidateURL(%q) = %q, want %q", tc.raw, u.String(), tc.wantPref)
		}
	}

	blocked := []string{
		"",
		"javascript:alert(1)",
		"chrome://settings",
		"devtools://devtools",
		"data:text/html,<h1>x</h1>",
		"file:///etc/passwd",
		"http://",
	}
	for _, raw := range blocked {
		if _, err := guard.ValidateURL(raw, false); err == nil {
			t.Fatalf("ValidateURL(%q) expected error, got nil", raw)
		}
	}
}

func TestDetectChallenge(t *testing.T) {
	cases := []struct {
		name     string
		in       guard.ChallengeInput
		provider string
	}{
		{
			name:     "cloudflare",
			in:       guard.ChallengeInput{URL: "https://site.test", Title: "Just a moment...", StatusCode: 403, HTMLSample: `<div class="cf-turnstile"></div>`},
			provider: "cloudflare-turnstile",
		},
		{
			name:     "recaptcha",
			in:       guard.ChallengeInput{URL: "https://site.test", HTMLSample: `<script src="https://www.google.com/recaptcha/api.js"></script>`},
			provider: "recaptcha",
		},
		{
			name:     "hcaptcha",
			in:       guard.ChallengeInput{URL: "https://site.test", HTMLSample: `<div class="h-captcha" data-hcaptcha-sitekey="abc"></div>`},
			provider: "hcaptcha",
		},
		{
			name:     "altcha",
			in:       guard.ChallengeInput{URL: "https://site.test", HTMLSample: `<altcha-widget></altcha-widget>`},
			provider: "altcha",
		},
		{
			name:     "clean",
			in:       guard.ChallengeInput{URL: "http://localhost:3000", Title: "My App", HTMLSample: `<button>Save</button>`},
			provider: "",
		},
	}
	for _, tc := range cases {
		res := guard.DetectChallenge(tc.in)
		if tc.provider == "" {
			if res != nil {
				t.Fatalf("%s: expected nil challenge, got %+v", tc.name, res)
			}
			continue
		}
		if res == nil || res.Provider != tc.provider || !res.Detected {
			t.Fatalf("%s: got %+v, want provider %q", tc.name, res, tc.provider)
		}
	}
}

func TestRedaction(t *testing.T) {
	if got := guard.RedactHeader("Authorization", "Bearer secret123"); got != "[REDACTED]" {
		t.Fatalf("expected header redaction, got %q", got)
	}
	if got := guard.RedactHeader("Content-Type", "application/json"); got != "application/json" {
		t.Fatalf("unexpected non-sensitive redaction: %q", got)
	}
	if got := guard.RedactURL("https://api.test/cb?code=abc&page=2&token=xyz"); got != "https://api.test/cb?code=REDACTED&page=2&token=REDACTED" {
		t.Fatalf("unexpected redacted URL: %q", got)
	}
}
