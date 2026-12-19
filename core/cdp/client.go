package cdp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// VersionInfo describes the remote Chromium/WebView DevTools endpoint.
type VersionInfo struct {
	Browser              string `json:"Browser"`
	ProtocolVersion      string `json:"Protocol-Version"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// TargetInfo represents a DevTools inspectable tab/page.
type TargetInfo struct {
	ID                   string `json:"id"`
	Type                 string `json:"type"`
	Title                string `json:"title"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

// Event carries a CDP notification event.
type Event struct {
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
	SessionID string          `json:"sessionId,omitempty"`
}

type rpcMessage struct {
	ID        int64           `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *rpcError       `json:"error,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	if e.Data != "" {
		return fmt.Sprintf("cdp error %d: %s (%s)", e.Code, e.Message, e.Data)
	}
	return fmt.Sprintf("cdp error %d: %s", e.Code, e.Message)
}

type pendingCall struct {
	ch chan rpcMessage
}

// Client manages a single multiplexed CDP WebSocket connection.
type Client struct {
	ws       *WSConn
	nextID   atomic.Int64
	mu       sync.Mutex
	pending  map[int64]*pendingCall
	handlers map[string][]func(Event)
	anyH     []func(Event)
	done     chan struct{}
	closeErr error
}

// FetchVersion queries GET <httpBase>/json/version.
func FetchVersion(ctx context.Context, httpBase string) (*VersionInfo, error) {
	base := strings.TrimRight(httpBase, "/")
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, base+"/json/version", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cdp /json/version returned HTTP %d", resp.StatusCode)
	}
	var info VersionInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return nil, err
	}
	// When connecting over adb forward, Chrome sometimes returns ws://localhost/...
	// without the forwarded port; rewrite host:port to match httpBase if missing/mismatched.
	if info.WebSocketDebuggerURL != "" {
		info.WebSocketDebuggerURL = rewriteWSHost(info.WebSocketDebuggerURL, base)
	}
	return &info, nil
}

// ListTargets queries GET <httpBase>/json/list.
func ListTargets(ctx context.Context, httpBase string) ([]TargetInfo, error) {
	base := strings.TrimRight(httpBase, "/")
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, base+"/json/list", nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cdp /json/list returned HTTP %d", resp.StatusCode)
	}
	var list []TargetInfo
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].WebSocketDebuggerURL != "" {
			list[i].WebSocketDebuggerURL = rewriteWSHost(list[i].WebSocketDebuggerURL, base)
		}
	}
	return list, nil
}

// CreateTarget asks the remote browser to open a fresh page tab via HTTP endpoint.
func CreateTarget(ctx context.Context, httpBase, initialURL string) (*TargetInfo, error) {
	base := strings.TrimRight(httpBase, "/")
	if initialURL == "" {
		initialURL = "about:blank"
	}
	endpoint := fmt.Sprintf("%s/json/new?%s", base, url.QueryEscape(initialURL))
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPut, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	// Older Chromium accepts GET /json/new instead of PUT.
	if resp.StatusCode == http.StatusMethodNotAllowed {
		_ = resp.Body.Close()
		req, err = http.NewRequestWithContext(cctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		resp, err = http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cdp /json/new returned HTTP %d", resp.StatusCode)
	}
	var target TargetInfo
	if err := json.NewDecoder(resp.Body).Decode(&target); err != nil {
		return nil, err
	}
	if target.WebSocketDebuggerURL != "" {
		target.WebSocketDebuggerURL = rewriteWSHost(target.WebSocketDebuggerURL, base)
	}
	return &target, nil
}

// CloseTarget closes an inspectable tab via GET /json/close/<id>.
func CloseTarget(ctx context.Context, httpBase, targetID string) error {
	if targetID == "" {
		return nil
	}
	base := strings.TrimRight(httpBase, "/")
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, base+"/json/close/"+url.PathEscape(targetID), nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return nil
}

// Dial connects to a CDP WebSocket URL and starts the background dispatch loop.
func Dial(ctx context.Context, wsURL string) (*Client, error) {
	ws, err := DialWS(ctx, wsURL)
	if err != nil {
		return nil, err
	}
	c := &Client{
		ws:       ws,
		pending:  make(map[int64]*pendingCall),
		handlers: make(map[string][]func(Event)),
		done:     make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

// Call invokes a root-level CDP method.
func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	return c.callInternal(ctx, "", method, params, out)
}

// SessionCall invokes a flattened CDP target session method.
func (c *Client) SessionCall(ctx context.Context, sessionID, method string, params any, out any) error {
	return c.callInternal(ctx, sessionID, method, params, out)
}

func (c *Client) callInternal(ctx context.Context, sessionID, method string, params any, out any) error {
	id := c.nextID.Add(1)
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		rawParams = b
	}
	reqBytes, err := json.Marshal(rpcMessage{
		ID:        id,
		Method:    method,
		Params:    rawParams,
		SessionID: sessionID,
	})
	if err != nil {
		return err
	}
	p := &pendingCall{ch: make(chan rpcMessage, 1)}
	c.mu.Lock()
	c.pending[id] = p
	c.mu.Unlock()

	if err := c.ws.WriteText(reqBytes); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return err
	}

	select {
	case msg := <-p.ch:
		if msg.Error != nil {
			return msg.Error
		}
		if out != nil && len(msg.Result) > 0 {
			return json.Unmarshal(msg.Result, out)
		}
		return nil
	case <-c.done:
		return fmt.Errorf("cdp connection closed during %s: %v", method, c.closeErr)
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("cdp %s timed out: %w", method, ctx.Err())
	}
}

// On subscribes a callback to a named CDP event. Returns an unsubscribe func.
func (c *Client) On(method string, fn func(Event)) func() {
	c.mu.Lock()
	c.handlers[method] = append(c.handlers[method], fn)
	idx := len(c.handlers[method]) - 1
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if list, ok := c.handlers[method]; ok && idx < len(list) {
			list[idx] = nil
		}
	}
}

// OnAny subscribes a callback to all CDP events.
func (c *Client) OnAny(fn func(Event)) {
	c.mu.Lock()
	c.anyH = append(c.anyH, fn)
	c.mu.Unlock()
}

// Close closes the WebSocket connection cleanly.
func (c *Client) Close() error {
	return c.ws.Close()
}

// Done returns a channel closed when the reader loop exits.
func (c *Client) Done() <-chan struct{} {
	return c.done
}

func (c *Client) readLoop() {
	defer close(c.done)
	for {
		data, err := c.ws.ReadText()
		if err != nil {
			c.closeErr = err
			c.mu.Lock()
			for id, p := range c.pending {
				delete(c.pending, id)
				close(p.ch)
			}
			c.mu.Unlock()
			return
		}
		var msg rpcMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		if msg.ID > 0 {
			c.mu.Lock()
			p, ok := c.pending[msg.ID]
			if ok {
				delete(c.pending, msg.ID)
			}
			c.mu.Unlock()
			if ok {
				p.ch <- msg
			}
			continue
		}
		if msg.Method != "" {
			evt := Event{Method: msg.Method, Params: msg.Params, SessionID: msg.SessionID}
			c.mu.Lock()
			list := append([]func(Event){}, c.handlers[msg.Method]...)
			anyList := append([]func(Event){}, c.anyH...)
			c.mu.Unlock()
			for _, fn := range list {
				if fn != nil {
					fn(evt)
				}
			}
			for _, fn := range anyList {
				if fn != nil {
					fn(evt)
				}
			}
		}
	}
}

func rewriteWSHost(wsURL, httpBase string) string {
	wu, err1 := url.Parse(wsURL)
	hu, err2 := url.Parse(httpBase)
	if err1 != nil || err2 != nil || hu.Host == "" {
		return wsURL
	}
	wu.Host = hu.Host
	return wu.String()
}
