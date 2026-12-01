// Package kitchenowl is a small, dependency-free client for the KitchenOwl REST API
// (https://github.com/TomBursch/kitchenowl). Only the endpoints used by the MCP
// server are implemented.
//
// API conventions worth knowing (see CLAUDE.md for the full list):
//   - everything lives under /api and is authenticated with "Authorization: Bearer <jwt>";
//   - errors are returned as plain text, not JSON;
//   - timestamps are integer epoch milliseconds;
//   - DELETE endpoints read their arguments from a JSON body.
package kitchenowl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HealthPath is the (hard-coded upstream) unauthenticated health endpoint.
const HealthPath = "/api/health/8M4F88S8ooi4sMbLBfkkV7ctWwgibW6V"

// maxResponseBytes caps how much of a response body we are willing to read.
const maxResponseBytes = 16 << 20

// Client talks to one KitchenOwl instance on behalf of one user (token).
// A Client is cheap to create; create one per request/user.
type Client struct {
	baseURL   string
	token     string
	http      *http.Client
	userAgent string
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient sets the underlying HTTP client.
func WithHTTPClient(hc *http.Client) Option { return func(c *Client) { c.http = hc } }

// WithUserAgent sets the User-Agent header.
func WithUserAgent(ua string) Option { return func(c *Client) { c.userAgent = ua } }

// DefaultHTTPClient is used when no client is supplied.
var DefaultHTTPClient = &http.Client{Timeout: 60 * time.Second}

// New creates a client for the KitchenOwl instance at baseURL (e.g. "http://kitchenowl:8080").
// token may be empty for unauthenticated calls (login, health).
func New(baseURL, token string, opts ...Option) *Client {
	c := &Client{
		baseURL:   strings.TrimRight(baseURL, "/"),
		token:     token,
		http:      DefaultHTTPClient,
		userAgent: "kitchenowl-mcp",
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// WithToken returns a copy of the client that uses another token.
func (c *Client) WithToken(token string) *Client {
	cp := *c
	cp.token = token
	return &cp
}

// BaseURL returns the configured base URL.
func (c *Client) BaseURL() string { return c.baseURL }

// APIError is returned for any non-2xx response.
type APIError struct {
	Method     string
	Path       string
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.StatusCode)
	}
	return fmt.Sprintf("kitchenowl: %s %s: %d %s", e.Method, e.Path, e.StatusCode, msg)
}

// IsStatus reports whether err is an *APIError with the given status code.
func IsStatus(err error, code int) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == code
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rdr io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("kitchenowl: encode request: %w", err)
		}
		rdr = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return fmt.Errorf("kitchenowl: build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("kitchenowl: %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("kitchenowl: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &APIError{Method: method, Path: path, StatusCode: resp.StatusCode, Message: errorMessage(data)}
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("kitchenowl: decode %s %s response: %w", method, path, err)
	}
	return nil
}

// errorMessage extracts a human-readable message from a KitchenOwl error body,
// which is usually plain text but sometimes {"msg": "..."}.
func errorMessage(data []byte) string {
	s := strings.TrimSpace(string(data))
	if strings.HasPrefix(s, "{") {
		var m struct {
			Msg     string `json:"msg"`
			Message string `json:"message"`
		}
		if json.Unmarshal(data, &m) == nil {
			if m.Msg != "" {
				return m.Msg
			}
			if m.Message != "" {
				return m.Message
			}
		}
	}
	if strings.HasPrefix(s, "<") { // HTML error page from a proxy
		return ""
	}
	if r := []rune(s); len(r) > 300 { // cut by runes, not bytes, to keep valid UTF-8
		s = string(r[:300]) + "…"
	}
	return s
}

func householdPath(householdID int, suffix string) string {
	return fmt.Sprintf("/api/household/%d%s", householdID, suffix)
}
