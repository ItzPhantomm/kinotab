package guard

import (
	"fmt"
	"net/url"
	"strings"
)

// ChallengeResult reports a detected CAPTCHA or anti-bot verification gate.
// KinoTab intentionally never solves, clicks through, or bypasses challenges.
type ChallengeResult struct {
	Detected    bool   `json:"detected"`
	Provider    string `json:"provider"`
	Reason      string `json:"reason"`
	URL         string `json:"url"`
	HandoffHint string `json:"handoff_hint"`
}

// ChallengeInput carries metadata gathered from a loaded page or HTTP response.
type ChallengeInput struct {
	URL        string
	StatusCode int
	Title      string
	HTMLSample string
	Headers    map[string]string
}

var blockedSchemes = map[string]bool{
	"javascript": true,
	"chrome":     true,
	"devtools":   true,
	"edge":       true,
	"brave":      true,
	"view-source": true,
	"data":       true,
	"blob":       true,
	"vbscript":   true,
}

// ValidateURL verifies navigation targets against the safety policy.
// http/https/localhost/LAN URLs are allowed; dangerous schemes are blocked.
// Bare hostnames such as "localhost:3000" or "example.com" are normalized to http/https.
func ValidateURL(raw string, allowFile bool) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("URL is required")
	}

	if !strings.Contains(trimmed, "://") {
		lower := strings.ToLower(trimmed)
		// Reject scheme:payload forms without "://" such as "javascript:alert(1)".
		if colon := strings.IndexByte(lower, ':'); colon > 0 {
			prefix := lower[:colon]
			if blockedSchemes[prefix] || prefix == "file" {
				if prefix == "file" && allowFile {
					return url.Parse(trimmed)
				}
				return nil, fmt.Errorf("URL scheme %q is blocked by policy", prefix)
			}
		}
		if strings.HasPrefix(lower, "localhost") ||
			strings.HasPrefix(lower, "127.") ||
			strings.HasPrefix(lower, "[::1]") ||
			strings.HasPrefix(lower, "0.0.0.0") ||
			strings.HasPrefix(lower, "10.") ||
			strings.HasPrefix(lower, "192.168.") ||
			strings.HasPrefix(lower, "172.") {
			trimmed = "http://" + trimmed
		} else {
			trimmed = "https://" + trimmed
		}
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid URL %q: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "file" {
		if !allowFile {
			return nil, fmt.Errorf("file:// URLs are blocked by default (pass --allow-file to opt in)")
		}
		return u, nil
	}
	if blockedSchemes[scheme] || (scheme != "http" && scheme != "https" && scheme != "about") {
		return nil, fmt.Errorf("URL scheme %q is blocked by policy", scheme)
	}
	if scheme == "about" && u.Opaque != "blank" {
		return nil, fmt.Errorf("only about:blank is allowed for about: URLs")
	}
	if (scheme == "http" || scheme == "https") && u.Host == "" {
		return nil, fmt.Errorf("URL %q is missing a host", raw)
	}
	return u, nil
}

// DetectChallenge inspects page metadata for common human-verification gates.
func DetectChallenge(in ChallengeInput) *ChallengeResult {
	lowerTitle := strings.ToLower(in.Title)
	lowerHTML := strings.ToLower(in.HTMLSample)
	lowerURL := strings.ToLower(in.URL)

	cfMitigated := ""
	for k, v := range in.Headers {
		if strings.EqualFold(k, "cf-mitigated") {
			cfMitigated = strings.ToLower(v)
			break
		}
	}

	switch {
	case cfMitigated == "challenge" ||
		strings.Contains(lowerURL, "/cdn-cgi/challenge-platform") ||
		strings.Contains(lowerHTML, "challenges.cloudflare.com/turnstile") ||
		strings.Contains(lowerHTML, "cf-turnstile") ||
		(strings.Contains(lowerTitle, "just a moment") && (strings.Contains(lowerHTML, "cloudflare") || in.StatusCode == 403 || in.StatusCode == 503)):
		return buildChallenge("cloudflare-turnstile", "Cloudflare verification gate detected", in.URL)

	case strings.Contains(lowerHTML, "google.com/recaptcha") ||
		strings.Contains(lowerHTML, "g-recaptcha") ||
		strings.Contains(lowerHTML, "recaptcha/api.js") ||
		strings.Contains(lowerHTML, "recaptcha/enterprise.js"):
		return buildChallenge("recaptcha", "reCAPTCHA widget or interstitial detected", in.URL)

	case strings.Contains(lowerHTML, "hcaptcha.com/1/api.js") ||
		strings.Contains(lowerHTML, "data-hcaptcha-sitekey") ||
		strings.Contains(lowerHTML, "h-captcha"):
		return buildChallenge("hcaptcha", "hCaptcha challenge detected", in.URL)

	case strings.Contains(lowerHTML, "altcha-widget") ||
		strings.Contains(lowerHTML, "data-altcha"):
		return buildChallenge("altcha", "Altcha proof-of-work gate detected", in.URL)

	case strings.Contains(lowerTitle, "verify you are human") ||
		strings.Contains(lowerTitle, "attention required") ||
		strings.Contains(lowerTitle, "robot or human") ||
		(in.StatusCode == 403 && strings.Contains(lowerHTML, "verify you are human")):
		return buildChallenge("generic", "Human-verification gate detected", in.URL)
	}
	return nil
}

func buildChallenge(provider, reason, pageURL string) *ChallengeResult {
	return &ChallengeResult{
		Detected:    true,
		Provider:    provider,
		Reason:      reason,
		URL:         pageURL,
		HandoffHint: "Automation stopped. Complete the verification directly in your visible browser (e.g. Chrome connected via --attach or ADB), then re-run your command.",
	}
}

var sensitiveHeaders = map[string]bool{
	"authorization":       true,
	"proxy-authorization": true,
	"cookie":              true,
	"set-cookie":          true,
	"x-api-key":           true,
	"x-auth-token":        true,
	"x-csrf-token":        true,
}

var sensitiveParams = map[string]bool{
	"token":         true,
	"access_token":  true,
	"refresh_token": true,
	"id_token":      true,
	"api_key":       true,
	"apikey":        true,
	"key":           true,
	"secret":        true,
	"password":      true,
	"passwd":        true,
	"sig":           true,
	"signature":     true,
	"auth":          true,
	"code":          true,
	"session":       true,
}

// RedactHeader masks credential-bearing HTTP header values.
func RedactHeader(name, value string) string {
	if sensitiveHeaders[strings.ToLower(strings.TrimSpace(name))] && value != "" {
		return "[REDACTED]"
	}
	return value
}

// RedactURL masks sensitive query parameter values before logging or saving summaries.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery == "" {
		return raw
	}
	q := u.Query()
	changed := false
	for k := range q {
		if sensitiveParams[strings.ToLower(k)] {
			q.Set(k, "REDACTED")
			changed = true
		}
	}
	if !changed {
		return raw
	}
	u.RawQuery = q.Encode()
	return u.String()
}
