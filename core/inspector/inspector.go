package inspector

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/kinotab/kinotab/core/cdp"
	"github.com/kinotab/kinotab/core/guard"
)

// Rect represents a CSS pixel bounding box.
type Rect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// ElementRef maps a short AI-friendly ref ("@e1") to a DOM node and box.
type ElementRef struct {
	Ref         string `json:"ref"`
	Role        string `json:"role"`
	Tag         string `json:"tag,omitempty"`
	Name        string `json:"name"`
	Type        string `json:"type,omitempty"`
	Href        string `json:"href,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
	Selector    string `json:"selector"`
	Box         Rect   `json:"box"`
	Interactive bool   `json:"interactive"`
}

// ConsoleEntry stores a bounded browser console message or exception.
type ConsoleEntry struct {
	Level     string    `json:"level"`
	Text      string    `json:"text"`
	URL       string    `json:"url,omitempty"`
	Line      int       `json:"line,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

// NetworkEntry stores a redacted HTTP request/response summary.
type NetworkEntry struct {
	RequestID  string            `json:"request_id"`
	Method     string            `json:"method"`
	URL        string            `json:"url"`
	Status     int               `json:"status,omitempty"`
	StatusText string            `json:"status_text,omitempty"`
	MimeType   string            `json:"mime_type,omitempty"`
	Failed     bool              `json:"failed,omitempty"`
	ErrorText  string            `json:"error_text,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	Timestamp  time.Time         `json:"timestamp"`
}

// AuditReport summarizes actionable UI/runtime issues in a single call.
type AuditReport struct {
	URL                string         `json:"url"`
	Title              string         `json:"title"`
	Viewport           string         `json:"viewport"`
	HorizontalOverflow bool           `json:"horizontal_overflow"`
	OverflowDeltaPx    float64        `json:"overflow_delta_px"`
	OverflowCulprits   []string       `json:"overflow_culprits,omitempty"`
	BrokenImages       []string       `json:"broken_images,omitempty"`
	SmallTapTargets    []string       `json:"small_tap_targets,omitempty"`
	ConsoleErrors      []ConsoleEntry `json:"console_errors,omitempty"`
	FailedRequests     []NetworkEntry `json:"failed_requests,omitempty"`
	CLS                float64        `json:"cls,omitempty"`
	IssueCount         int            `json:"issue_count"`
}

// Snapshot holds the compact page view returned after open/snapshot commands.
type Snapshot struct {
	URL         string       `json:"url"`
	Title       string       `json:"title"`
	Interactive int          `json:"interactive"`
	Elements    []ElementRef `json:"elements"`
	TextPreview string       `json:"text_preview,omitempty"`
}

// Collector tracks bounded console logs, network events, and current @eN refs.
type Collector struct {
	mu       sync.Mutex
	maxItems int
	console  []ConsoleEntry
	network  []NetworkEntry
	netIndex map[string]int
	refs     map[string]ElementRef
}

// NewCollector builds a bounded inspector collector.
func NewCollector(maxItems int) *Collector {
	if maxItems <= 0 {
		maxItems = 200
	}
	return &Collector{
		maxItems: maxItems,
		netIndex: make(map[string]int),
		refs:     make(map[string]ElementRef),
	}
}

// Attach wires CDP Runtime and Network event listeners onto client.
func (c *Collector) Attach(client *cdp.Client) []func() {
	var unsubs []func()
	unsubs = append(unsubs, client.On("Runtime.consoleAPICalled", c.onConsole))
	unsubs = append(unsubs, client.On("Runtime.exceptionThrown", c.onException))
	unsubs = append(unsubs, client.On("Network.requestWillBeSent", c.onRequest))
	unsubs = append(unsubs, client.On("Network.responseReceived", c.onResponse))
	unsubs = append(unsubs, client.On("Network.loadingFailed", c.onFailed))
	return unsubs
}

// Reset clears captured console/network logs and element refs on navigation.
func (c *Collector) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.console = nil
	c.network = nil
	c.netIndex = make(map[string]int)
	c.refs = make(map[string]ElementRef)
}

// LookupRef resolves "@e1" or "e1" to its last snapshotted ElementRef.
func (c *Collector) LookupRef(ref string) (ElementRef, bool) {
	key := strings.TrimPrefix(strings.TrimSpace(ref), "@")
	if !strings.HasPrefix(key, "e") {
		return ElementRef{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.refs["@"+key]
	return el, ok
}

// Refs returns a copy of the latest snapshot refs in insertion order.
func (c *Collector) Refs() []ElementRef {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]ElementRef, 0, len(c.refs))
	for i := 1; i <= len(c.refs); i++ {
		if el, ok := c.refs[fmt.Sprintf("@e%d", i)]; ok {
			out = append(out, el)
		}
	}
	return out
}

// ConsoleLogs returns a snapshot of captured console entries.
func (c *Collector) ConsoleLogs() []ConsoleEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]ConsoleEntry, len(c.console))
	copy(out, c.console)
	return out
}

// NetworkLogs returns a snapshot of redacted network entries.
func (c *Collector) NetworkLogs() []NetworkEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]NetworkEntry, len(c.network))
	copy(out, c.network)
	return out
}

// CaptureSnapshot extracts compact interactive @e1..@eN refs and visible text via CDP.
func (c *Collector) CaptureSnapshot(ctx context.Context, client *cdp.Client, sessionID string, maxElements int) (*Snapshot, error) {
	if maxElements <= 0 {
		maxElements = 80
	}
	js := fmt.Sprintf(`(() => {
		const maxEl = %d;
		const isVisible = (el) => {
			const r = el.getBoundingClientRect();
			if (r.width <= 0 || r.height <= 0) return false;
			const cs = getComputedStyle(el);
			return cs.visibility !== 'hidden' && cs.display !== 'none' && parseFloat(cs.opacity || '1') > 0.01;
		};
		const cssPath = (el) => {
			if (el.id) return '#' + CSS.escape(el.id);
			const testId = el.getAttribute('data-testid');
			if (testId) return '[data-testid="' + CSS.escape(testId) + '"]';
			const parts = [];
			let cur = el;
			while (cur && cur.nodeType === 1 && parts.length < 5) {
				let seg = cur.tagName.toLowerCase();
				if (cur.id) { parts.unshift('#' + CSS.escape(cur.id)); break; }
				const parent = cur.parentElement;
				if (parent) {
					const same = Array.from(parent.children).filter(c => c.tagName === cur.tagName);
					if (same.length > 1) {
						seg += ':nth-of-type(' + (same.indexOf(cur) + 1) + ')';
					}
				}
				parts.unshift(seg);
				cur = parent;
			}
			return parts.join(' > ');
		};
		const interactiveSel = 'a[href],button,input,textarea,select,summary,[role="button"],[role="link"],[role="tab"],[role="checkbox"],[role="switch"],[contenteditable="true"],[tabindex]:not([tabindex="-1"])';
		const nodes = Array.from(document.querySelectorAll(interactiveSel));
		const elements = [];
		for (const el of nodes) {
			if (elements.length >= maxEl) break;
			if (!isVisible(el)) continue;
			const r = el.getBoundingClientRect();
			const tag = el.tagName.toLowerCase();
			const role = el.getAttribute('role') || (tag === 'a' ? 'link' : tag === 'textarea' ? 'textbox' : tag);
			const label = (el.getAttribute('aria-label') || el.innerText || el.value || el.getAttribute('placeholder') || el.getAttribute('title') || '').replace(/\s+/g, ' ').trim().slice(0, 80);
			elements.push({
				ref: '@e' + (elements.length + 1),
				role,
				tag,
				name: label,
				type: el.getAttribute('type') || '',
				href: tag === 'a' ? (el.getAttribute('href') || '').slice(0, 120) : '',
				placeholder: el.getAttribute('placeholder') || '',
				selector: cssPath(el),
				box: { x: Math.round(r.x), y: Math.round(r.y), width: Math.round(r.width), height: Math.round(r.height) },
				interactive: true
			});
		}
		const textPreview = (document.body ? document.body.innerText : '').replace(/\s+/g, ' ').trim().slice(0, 400);
		return {
			url: location.href,
			title: document.title || '',
			interactive: elements.length,
			elements,
			text_preview: textPreview
		};
	})()`, maxElements)

	var snap Snapshot
	if err := evalJSON(ctx, client, sessionID, js, &snap); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.refs = make(map[string]ElementRef, len(snap.Elements))
	for _, el := range snap.Elements {
		c.refs[el.Ref] = el
	}
	c.mu.Unlock()
	return &snap, nil
}

// RunAudit executes a compact UI/runtime bug audit (overflow, broken images, tap targets, logs, network).
func (c *Collector) RunAudit(ctx context.Context, client *cdp.Client, sessionID string) (*AuditReport, error) {
	js := `(() => {
		const vw = document.documentElement.clientWidth || window.innerWidth;
		const vh = document.documentElement.clientHeight || window.innerHeight;
		const sw = document.documentElement.scrollWidth;
		const overflowDelta = Math.max(0, sw - vw);
		const overflowCulprits = [];
		if (overflowDelta > 1) {
			for (const el of document.querySelectorAll('*')) {
				const r = el.getBoundingClientRect();
				if (r.right > vw + 1 && r.width > 0 && r.height > 0) {
					const id = el.id ? '#' + el.id : el.tagName.toLowerCase() + (typeof el.className === 'string' && el.className.trim() ? '.' + el.className.trim().split(/\s+/).slice(0, 2).join('.') : '');
					overflowCulprits.push(id + ' (right=' + Math.round(r.right) + 'px)');
					if (overflowCulprits.length >= 8) break;
				}
			}
		}
		const brokenImages = [];
		for (const img of document.querySelectorAll('img')) {
			if (!img.complete || img.naturalWidth === 0) {
				brokenImages.push((img.getAttribute('src') || '(no src)').slice(0, 120));
				if (brokenImages.length >= 10) break;
			}
		}
		const smallTapTargets = [];
		if (vw <= 820) {
			for (const el of document.querySelectorAll('a[href],button,input,select,[role="button"]')) {
				const r = el.getBoundingClientRect();
				if (r.width <= 0 || r.height <= 0) continue;
				if (r.width < 44 || r.height < 44) {
					const label = (el.getAttribute('aria-label') || el.innerText || el.tagName).replace(/\s+/g, ' ').trim().slice(0, 32);
					smallTapTargets.push(label + ' (' + Math.round(r.width) + 'x' + Math.round(r.height) + 'px)');
					if (smallTapTargets.length >= 10) break;
				}
			}
		}
		return {
			url: location.href,
			title: document.title || '',
			viewport: vw + 'x' + vh,
			horizontal_overflow: overflowDelta > 1,
			overflow_delta_px: Math.round(overflowDelta),
			overflow_culprits: overflowCulprits,
			broken_images: brokenImages,
			small_tap_targets: smallTapTargets
		};
	})()`

	var rep AuditReport
	if err := evalJSON(ctx, client, sessionID, js, &rep); err != nil {
		return nil, err
	}
	for _, entry := range c.ConsoleLogs() {
		if entry.Level == "error" || entry.Level == "exception" {
			rep.ConsoleErrors = append(rep.ConsoleErrors, entry)
		}
	}
	for _, net := range c.NetworkLogs() {
		if net.Failed || net.Status >= 400 {
			rep.FailedRequests = append(rep.FailedRequests, net)
		}
	}
	if rep.HorizontalOverflow {
		rep.IssueCount++
	}
	rep.IssueCount += len(rep.BrokenImages) + len(rep.SmallTapTargets) + len(rep.ConsoleErrors) + len(rep.FailedRequests)
	return &rep, nil
}

// ProbeChallengeInfo returns current page metadata for guard.DetectChallenge.
func ProbeChallengeInfo(ctx context.Context, client *cdp.Client, sessionID string) (guard.ChallengeInput, error) {
	js := `(() => ({
		url: location.href,
		title: document.title || '',
		html: (document.documentElement ? document.documentElement.outerHTML : '').slice(0, 16000)
	}))()`
	var raw struct {
		URL   string `json:"url"`
		Title string `json:"title"`
		HTML  string `json:"html"`
	}
	if err := evalJSON(ctx, client, sessionID, js, &raw); err != nil {
		return guard.ChallengeInput{}, err
	}
	return guard.ChallengeInput{
		URL:        raw.URL,
		Title:      raw.Title,
		HTMLSample: raw.HTML,
	}, nil
}

func evalJSON(ctx context.Context, client *cdp.Client, sessionID, expr string, out any) error {
	var resp struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	err := client.SessionCall(ctx, sessionID, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
		"awaitPromise":  true,
	}, &resp)
	if err != nil {
		return err
	}
	if resp.ExceptionDetails != nil {
		return fmt.Errorf("page eval error: %s", resp.ExceptionDetails.Text)
	}
	if len(resp.Result.Value) == 0 {
		return fmt.Errorf("page eval returned empty value")
	}
	return json.Unmarshal(resp.Result.Value, out)
}

func (c *Collector) onConsole(evt cdp.Event) {
	var p struct {
		Type string `json:"type"`
		Args []struct {
			Value       any    `json:"value"`
			Description string `json:"description"`
		} `json:"args"`
	}
	if err := json.Unmarshal(evt.Params, &p); err != nil {
		return
	}
	parts := make([]string, 0, len(p.Args))
	for _, a := range p.Args {
		switch {
		case a.Description != "":
			parts = append(parts, a.Description)
		case a.Value != nil:
			parts = append(parts, fmt.Sprint(a.Value))
		}
	}
	c.appendConsole(ConsoleEntry{
		Level:     p.Type,
		Text:      strings.Join(parts, " "),
		Timestamp: time.Now().UTC(),
	})
}

func (c *Collector) onException(evt cdp.Event) {
	var p struct {
		ExceptionDetails struct {
			Text      string `json:"text"`
			URL       string `json:"url"`
			Line      int    `json:"lineNumber"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(evt.Params, &p); err != nil {
		return
	}
	text := p.ExceptionDetails.Exception.Description
	if text == "" {
		text = p.ExceptionDetails.Text
	}
	c.appendConsole(ConsoleEntry{
		Level:     "exception",
		Text:      text,
		URL:       guard.RedactURL(p.ExceptionDetails.URL),
		Line:      p.ExceptionDetails.Line,
		Timestamp: time.Now().UTC(),
	})
}

func (c *Collector) onRequest(evt cdp.Event) {
	var p struct {
		RequestID string `json:"requestId"`
		Request   struct {
			URL     string            `json:"url"`
			Method  string            `json:"method"`
			Headers map[string]string `json:"headers"`
		} `json:"request"`
	}
	if err := json.Unmarshal(evt.Params, &p); err != nil {
		return
	}
	redacted := make(map[string]string, len(p.Request.Headers))
	for k, v := range p.Request.Headers {
		redacted[k] = guard.RedactHeader(k, v)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.network) >= c.maxItems {
		c.network = c.network[1:]
		c.netIndex = make(map[string]int, len(c.network))
		for i, e := range c.network {
			c.netIndex[e.RequestID] = i
		}
	}
	c.netIndex[p.RequestID] = len(c.network)
	c.network = append(c.network, NetworkEntry{
		RequestID: p.RequestID,
		Method:    p.Request.Method,
		URL:       guard.RedactURL(p.Request.URL),
		Headers:   redacted,
		Timestamp: time.Now().UTC(),
	})
}

func (c *Collector) onResponse(evt cdp.Event) {
	var p struct {
		RequestID string `json:"requestId"`
		Response  struct {
			Status     int    `json:"status"`
			StatusText string `json:"statusText"`
			MimeType   string `json:"mimeType"`
		} `json:"response"`
	}
	if err := json.Unmarshal(evt.Params, &p); err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if idx, ok := c.netIndex[p.RequestID]; ok && idx < len(c.network) {
		c.network[idx].Status = p.Response.Status
		c.network[idx].StatusText = p.Response.StatusText
		c.network[idx].MimeType = p.Response.MimeType
		if p.Response.Status >= 400 {
			c.network[idx].Failed = true
		}
	}
}

func (c *Collector) onFailed(evt cdp.Event) {
	var p struct {
		RequestID string `json:"requestId"`
		ErrorText string `json:"errorText"`
	}
	if err := json.Unmarshal(evt.Params, &p); err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if idx, ok := c.netIndex[p.RequestID]; ok && idx < len(c.network) {
		c.network[idx].Failed = true
		c.network[idx].ErrorText = p.ErrorText
	}
}

func (c *Collector) appendConsole(e ConsoleEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.console) >= c.maxItems {
		c.console = c.console[1:]
	}
	c.console = append(c.console, e)
}
