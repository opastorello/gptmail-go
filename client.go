// Package gptmail is a client for disposable email inboxes on GPTMail
// (https://mail.chatgpt.org.uk).
//
// It talks to the same endpoints the web interface uses, so it needs no API
// key and no browser. The site works in three steps, all handled for you:
//
//  1. POST /api/browser-verification {} sets the gm_browser_verified cookie (24 h).
//  2. POST /api/inbox-token {email} returns a mailbox token (10 min); it needs
//     the cookie plus same-origin Origin and Referer headers.
//  3. Mailbox calls carry the token in the x-inbox-token header.
//
// A Client is safe for concurrent use.
package gptmail

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultBaseURL is the GPTMail web interface.
	DefaultBaseURL = "https://mail.chatgpt.org.uk"
	// DefaultUserAgent is sent with every request unless overridden.
	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:133.0) Gecko/20100101 Firefox/133.0"

	alphabet    = "abcdefghijklmnopqrstuvwxyz0123456789"
	domainCache = 10 * time.Minute
)

var localRe = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)

// Client is a session with the site. Reuse one Client for as many inboxes as
// you need.
type Client struct {
	baseURL   string
	userAgent string
	http      *http.Client

	mu            sync.Mutex
	verifiedUntil time.Time
	tokens        map[string]tokenEntry
	domains       []Domain
	domainsAt     time.Time
}

type tokenEntry struct {
	value   string
	expires time.Time
}

// Option configures a Client.
type Option func(*Client) error

// WithBaseURL points the client at a different host.
func WithBaseURL(u string) Option {
	return func(c *Client) error { c.baseURL = strings.TrimRight(u, "/"); return nil }
}

// WithUserAgent overrides the User-Agent header.
func WithUserAgent(ua string) Option {
	return func(c *Client) error { c.userAgent = ua; return nil }
}

// WithTimeout sets the per-request timeout (default 30s).
func WithTimeout(d time.Duration) Option {
	return func(c *Client) error { c.http.Timeout = d; return nil }
}

// WithProxy routes every request through the given proxy URL.
func WithProxy(proxyURL string) Option {
	return func(c *Client) error {
		u, err := url.Parse(proxyURL)
		if err != nil {
			return fmt.Errorf("gptmail: invalid proxy URL: %w", err)
		}
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = http.ProxyURL(u)
		c.http.Transport = tr
		return nil
	}
}

// WithHTTPClient supplies a custom *http.Client. A cookie jar is added when
// the client has none, because the site relies on a session cookie.
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) error { c.http = h; return nil }
}

// New creates a Client.
func New(opts ...Option) (*Client, error) {
	c := &Client{
		baseURL:   DefaultBaseURL,
		userAgent: DefaultUserAgent,
		http:      &http.Client{Timeout: 30 * time.Second},
		tokens:    map[string]tokenEntry{},
	}
	for _, o := range opts {
		if err := o(c); err != nil {
			return nil, err
		}
	}
	if c.http.Jar == nil {
		jar, err := cookiejar.New(nil)
		if err != nil {
			return nil, err
		}
		c.http.Jar = jar
	}
	return c, nil
}

type envelope struct {
	Success *bool           `json:"success"`
	Error   string          `json:"error"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
	Auth    struct {
		Token     string  `json:"token"`
		ExpiresAt float64 `json:"expires_at"`
	} `json:"auth"`
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func (c *Client) do(ctx context.Context, method, path string, body any, token string) (*response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Origin", c.baseURL)
	req.Header.Set("Referer", c.baseURL+"/")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("x-inbox-token", token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	return &response{res.StatusCode, res.Header, b}, nil
}

func apiError(r *response, env *envelope) *APIError {
	msg := env.Error
	if msg == "" {
		msg = env.Message
	}
	if msg == "" {
		msg = http.StatusText(r.status)
	}
	e := &APIError{Status: r.status, Message: msg, Body: r.body}
	switch r.status {
	case http.StatusTooManyRequests:
		e.kind = ErrRateLimited
		if s, err := strconv.ParseFloat(r.header.Get("Retry-After"), 64); err == nil && s > 0 {
			e.RetryAfter = time.Duration(s * float64(time.Second))
		}
	case http.StatusUnauthorized, http.StatusForbidden:
		e.kind = ErrAccessDenied
	}
	return e
}

// decode parses the JSON envelope and turns failures into *APIError.
func decode(r *response) (*envelope, error) {
	var env envelope
	_ = json.Unmarshal(r.body, &env) // a non-JSON body leaves env empty
	if r.status >= 400 || (env.Success != nil && !*env.Success) {
		return &env, apiError(r, &env)
	}
	return &env, nil
}

// verifyBrowser obtains the session cookie. Callers must hold c.mu.
func (c *Client) verifyBrowser(ctx context.Context, force bool) error {
	if !force && time.Now().Before(c.verifiedUntil.Add(-time.Minute)) {
		return nil
	}
	r, err := c.do(ctx, http.MethodPost, "/api/browser-verification", map[string]any{}, "")
	if err != nil {
		return err
	}
	env, derr := decode(r)
	if r.status == http.StatusTooManyRequests {
		return derr
	}
	var data struct {
		ExpiresAt float64 `json:"expires_at"`
	}
	_ = json.Unmarshal(env.Data, &data)
	expires := time.Unix(int64(data.ExpiresAt), 0)
	if derr != nil || env.Success == nil || !*env.Success || !expires.After(time.Now()) {
		e := apiError(r, env)
		if env.Error == "" {
			e.Message = "the site requires a browser check (Turnstile)"
		}
		e.kind = ErrVerificationRequired
		return e
	}
	c.verifiedUntil = expires
	return nil
}

func (c *Client) token(ctx context.Context, email string, force bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, ok := c.tokens[email]; ok && !force && time.Now().Before(t.expires.Add(-30*time.Second)) {
		return t.value, nil
	}
	if err := c.verifyBrowser(ctx, false); err != nil {
		return "", err
	}
	body := map[string]any{"email": email}
	r, err := c.do(ctx, http.MethodPost, "/api/inbox-token", body, "")
	if err != nil {
		return "", err
	}
	if r.status == http.StatusForbidden { // verification cookie expired or was rejected
		if err := c.verifyBrowser(ctx, true); err != nil {
			return "", err
		}
		if r, err = c.do(ctx, http.MethodPost, "/api/inbox-token", body, ""); err != nil {
			return "", err
		}
	}
	env, err := decode(r)
	if err != nil {
		return "", err
	}
	if env.Auth.Token == "" {
		return "", &APIError{Status: r.status, Message: "the site returned no token for this mailbox", Body: r.body, kind: ErrAccessDenied}
	}
	expires := time.Now().Add(5 * time.Minute)
	if env.Auth.ExpiresAt > 0 {
		expires = time.Unix(int64(env.Auth.ExpiresAt), 0)
	}
	c.tokens[email] = tokenEntry{env.Auth.Token, expires}
	return env.Auth.Token, nil
}

// inboxRequest performs a mailbox call, refreshing the token once if rejected.
func (c *Client) inboxRequest(ctx context.Context, method, path, email string) (*response, error) {
	tok, err := c.token(ctx, email, false)
	if err != nil {
		return nil, err
	}
	r, err := c.do(ctx, method, path, nil, tok)
	if err != nil {
		return nil, err
	}
	if r.status == http.StatusUnauthorized || r.status == http.StatusForbidden { // token expired mid-flight
		if tok, err = c.token(ctx, email, true); err != nil {
			return nil, err
		}
		return c.do(ctx, method, path, nil, tok)
	}
	return r, nil
}

// Domains returns the active public domains, in the site's order. The list is
// read from the site (cached for 10 minutes), so domains it adds show up on
// their own. Each one carries the date it was added and its MX status, the
// same data as https://mail.chatgpt.org.uk/domains/.
func (c *Client) Domains(ctx context.Context) ([]Domain, error) {
	return c.loadDomains(ctx, false)
}

// RefreshDomains fetches the domain list again, bypassing the cache.
func (c *Client) RefreshDomains(ctx context.Context) ([]Domain, error) {
	return c.loadDomains(ctx, true)
}

func (c *Client) loadDomains(ctx context.Context, refresh bool) ([]Domain, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.domains != nil && !refresh && time.Since(c.domainsAt) < domainCache {
		return append([]Domain(nil), c.domains...), nil
	}
	r, err := c.do(ctx, http.MethodGet, "/api/domains/public", nil, "")
	if err != nil {
		return nil, err
	}
	env, err := decode(r)
	if err != nil {
		return nil, err
	}
	var data struct {
		Domains []struct {
			Name       string `json:"domain_name"`
			IsActive   any    `json:"is_active"`
			Visibility string `json:"visibility"`
			CreatedAt  string `json:"created_at"`
		} `json:"domains"`
		Subdomains []struct {
			Domain   string `json:"domain"`
			Wildcard bool   `json:"wildcard"`
		} `json:"subdomains"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		return nil, fmt.Errorf("gptmail: unexpected domain list: %w", err)
	}
	wild := map[string]bool{}
	for _, s := range data.Subdomains {
		wild[s.Domain] = s.Wildcard
	}
	status := c.domainStatus(ctx)
	out := make([]Domain, 0, len(data.Domains))
	for _, d := range data.Domains {
		if !truthy(d.IsActive) || (d.Visibility != "" && d.Visibility != "public") {
			continue
		}
		dom := Domain{Name: strings.ToLower(d.Name), Wildcard: wild[d.Name], AddedAt: parseUTC(d.CreatedAt)}
		if s, ok := status[dom.Name]; ok {
			if t := parseUTC(s.CreatedAt); !t.IsZero() {
				dom.AddedAt = t
			}
			dom.MXChecked = s.MXValid != nil
			dom.MXValid = truthy(s.MXValid)
			dom.MXRecords = s.MXRecords
		}
		out = append(out, dom)
	}
	c.domains, c.domainsAt = out, time.Now()
	return append([]Domain(nil), out...), nil
}

type domainStatus struct {
	Name      string `json:"domain_name"`
	CreatedAt string `json:"created_at"`
	MXValid   any    `json:"mx_valid"`
	MXRecords string `json:"mx_records"`
}

// domainStatus reads the per-domain details shown on the site's domains page
// (added date, MX check). It is best effort: any failure yields an empty map.
func (c *Client) domainStatus(ctx context.Context) map[string]domainStatus {
	out := map[string]domainStatus{}
	r, err := c.do(ctx, http.MethodGet, "/api/domains/status", nil, "")
	if err != nil {
		return out
	}
	env, err := decode(r)
	if err != nil {
		return out
	}
	var data struct {
		Domains []domainStatus `json:"domains"`
	}
	if json.Unmarshal(env.Data, &data) != nil {
		return out
	}
	for _, d := range data.Domains {
		out[strings.ToLower(d.Name)] = d
	}
	return out
}

// NewDomains returns the domains the site added within the given period,
// newest first. Pick one and pass its Name to CreateInbox:
//
//	ds, _ := c.NewDomains(ctx, 7*24*time.Hour)
//	box, _ := c.CreateInbox(ctx, "", ds[0].Name)
func (c *Client) NewDomains(ctx context.Context, within time.Duration) ([]Domain, error) {
	ds, err := c.Domains(ctx)
	if err != nil {
		return nil, err
	}
	cutoff := time.Now().Add(-within)
	out := ds[:0]
	for _, d := range ds {
		if !d.AddedAt.IsZero() && !d.AddedAt.Before(cutoff) {
			out = append(out, d)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].AddedAt.After(out[j].AddedAt) })
	return out, nil
}

func truthy(v any) bool { return v == true || v == float64(1) || v == "1" }

// parseUTC reads the site's "2006-01-02 15:04:05" timestamps, which are in UTC.
func parseUTC(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04:05", strings.Replace(strings.TrimSpace(s), "T", " ", 1), time.UTC)
	if err != nil {
		return time.Time{}
	}
	return t
}

func randomIndex(n int) (int, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, err
	}
	var v uint64
	for _, x := range b {
		v = v<<8 | uint64(x)
	}
	return int(v % uint64(n)), nil
}

func randomLocal() (string, error) {
	out := make([]byte, 12)
	for i := range out {
		j, err := randomIndex(len(alphabet))
		if err != nil {
			return "", err
		}
		out[i] = alphabet[j]
	}
	return string(out), nil
}

// CreateInbox creates (or reopens) an inbox. Pass "" for local and/or domain to
// have them chosen at random.
//
// domain may be a listed domain or any subdomain of a wildcard domain. The
// site has no sign-up: anyone who knows the address opens the same inbox.
func (c *Client) CreateInbox(ctx context.Context, local, domain string) (*Inbox, error) {
	var err error
	if local == "" {
		if local, err = randomLocal(); err != nil {
			return nil, err
		}
	}
	local = strings.ToLower(strings.TrimSpace(local))
	if !localRe.MatchString(local) {
		return nil, fmt.Errorf("%w: local part must be 1 to 64 letters, digits, dots, underscores or hyphens", ErrInvalidAddress)
	}
	domains, err := c.Domains(ctx)
	if err != nil {
		return nil, err
	}
	if len(domains) == 0 {
		return nil, fmt.Errorf("%w: the site returned no domains", ErrUnsupportedDomain)
	}
	if domain == "" {
		i, err := randomIndex(len(domains))
		if err != nil {
			return nil, err
		}
		domain = domains[i].Name
	} else {
		domain = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(domain)), "@")
		ok := false
		for _, d := range domains {
			if domain == d.Name || (d.Wildcard && strings.HasSuffix(domain, "."+d.Name)) {
				ok = true
				break
			}
		}
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrUnsupportedDomain, domain)
		}
	}
	return c.Inbox(ctx, local+"@"+domain)
}

// Inbox opens an inbox by full address, without checking the domain against
// the public list.
func (c *Client) Inbox(ctx context.Context, address string) (*Inbox, error) {
	address = strings.ToLower(strings.TrimSpace(address))
	if at := strings.Index(address, "@"); at <= 0 || at == len(address)-1 {
		return nil, fmt.Errorf("%w: %q", ErrInvalidAddress, address)
	}
	if _, err := c.token(ctx, address, false); err != nil {
		return nil, err
	}
	return &Inbox{c: c, address: address, q: url.QueryEscape(address)}, nil
}
