package gptmail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeSite imitates the handful of endpoints the client relies on.
type fakeSite struct {
	verifications atomic.Int32
	tokens        atomic.Int32
	rejectNext    atomic.Bool // reject the next mailbox call with 403
	turnstile     bool        // refuse the browser verification
	statusDown    bool        // fail the domain status endpoint
	emails        []map[string]any
}

func (f *fakeSite) handler() http.Handler {
	mux := http.NewServeMux()
	ok := func(w http.ResponseWriter, v map[string]any) {
		v["success"] = true
		_ = json.NewEncoder(w).Encode(v)
	}
	fail := func(w http.ResponseWriter, status int, msg string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "error": msg})
	}
	mux.HandleFunc("/api/browser-verification", func(w http.ResponseWriter, r *http.Request) {
		f.verifications.Add(1)
		if f.turnstile {
			fail(w, http.StatusForbidden, "Turnstile required")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "gm_browser_verified", Value: "yes", Path: "/"})
		ok(w, map[string]any{"data": map[string]any{"expires_at": time.Now().Add(24 * time.Hour).Unix()}})
	})
	mux.HandleFunc("/api/inbox-token", func(w http.ResponseWriter, r *http.Request) {
		if _, err := r.Cookie("gm_browser_verified"); err != nil || r.Header.Get("Origin") == "" {
			fail(w, http.StatusForbidden, "Same-origin browser request required")
			return
		}
		n := f.tokens.Add(1)
		ok(w, map[string]any{"auth": map[string]any{"token": fmt.Sprintf("tok-%d", n), "expires_at": time.Now().Add(10 * time.Minute).Unix()}})
	})
	mux.HandleFunc("/api/domains/public", func(w http.ResponseWriter, r *http.Request) {
		ok(w, map[string]any{"data": map[string]any{
			"domains": []map[string]any{
				{"domain_name": "Plain.test", "is_active": 1, "visibility": "public"},
				{"domain_name": "wild.test", "is_active": 1, "visibility": "public"},
				{"domain_name": "nodate.test", "is_active": 1, "visibility": "public"},
				{"domain_name": "off.test", "is_active": 0, "visibility": "public"},
				{"domain_name": "hidden.test", "is_active": 1, "visibility": "private"},
			},
			"subdomains": []map[string]any{{"domain": "wild.test", "wildcard": true}},
		}})
	})
	mux.HandleFunc("/api/domains/status", func(w http.ResponseWriter, r *http.Request) {
		if f.statusDown {
			fail(w, http.StatusInternalServerError, "boom")
			return
		}
		stamp := func(age time.Duration) string { return time.Now().UTC().Add(-age).Format("2006-01-02 15:04:05") }
		ok(w, map[string]any{"data": map[string]any{"domains": []map[string]any{
			{"domain_name": "plain.test", "created_at": stamp(90 * 24 * time.Hour), "mx_valid": 1, "mx_records": "10 mx.test"},
			{"domain_name": "wild.test", "created_at": stamp(12 * time.Hour), "mx_valid": 0, "mx_records": ""},
			{"domain_name": "off.test", "created_at": stamp(time.Hour), "mx_valid": 0, "mx_records": ""},
		}}})
	})
	guard := func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasPrefix(r.Header.Get("x-inbox-token"), "tok-") || f.rejectNext.Swap(false) {
			fail(w, http.StatusForbidden, "Mailbox access denied")
			return false
		}
		return true
	}
	mux.HandleFunc("/api/emails", func(w http.ResponseWriter, r *http.Request) {
		if !guard(w, r) {
			return
		}
		if r.URL.Query().Get("before_id") != "" {
			ok(w, map[string]any{"data": map[string]any{"emails": f.emails[2:], "has_more": false, "cursor": 100}})
			return
		}
		page, more := f.emails, false
		if len(page) > 2 {
			page, more = page[:2], true
		}
		ok(w, map[string]any{"data": map[string]any{"emails": page, "has_more": more, "cursor": 100}})
	})
	mux.HandleFunc("/api/emails/changes", func(w http.ResponseWriter, r *http.Request) {
		if !guard(w, r) {
			return
		}
		ok(w, map[string]any{"data": map[string]any{"emails": f.emails, "cursor": 101}})
	})
	mux.HandleFunc("/api/email/", func(w http.ResponseWriter, r *http.Request) {
		if !guard(w, r) {
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/email/")
		for _, e := range f.emails {
			if e["id"] == id {
				ok(w, map[string]any{"data": e})
				return
			}
		}
		fail(w, http.StatusNotFound, "Email not found")
	})
	return mux
}

func newTestClient(t *testing.T, f *fakeSite) *Client {
	t.Helper()
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	c, err := New(WithBaseURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func email(id string, ts int64, subject, content string) map[string]any {
	return map[string]any{"id": id, "email_address": "a@plain.test", "from_address": "bot@svc.org",
		"subject": subject, "content": content, "timestamp": ts}
}

func TestDomainsAndCreateInbox(t *testing.T) {
	f := &fakeSite{}
	c := newTestClient(t, f)
	ctx := context.Background()

	ds, err := c.Domains(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 3 || ds[0].Name != "plain.test" || ds[0].Wildcard || !ds[1].Wildcard {
		t.Fatalf("unexpected domains: %+v", ds)
	}

	box, err := c.CreateInbox(ctx, "John.Doe", "plain.test")
	if err != nil || box.Address() != "john.doe@plain.test" {
		t.Fatalf("CreateInbox = %v, %v", box, err)
	}
	if box, err = c.CreateInbox(ctx, "x", "lab.wild.test"); err != nil || box.Address() != "x@lab.wild.test" {
		t.Fatalf("wildcard subdomain: %v, %v", box, err)
	}
	if box, err = c.CreateInbox(ctx, "", ""); err != nil || len(strings.Split(box.Address(), "@")[0]) != 12 {
		t.Fatalf("random inbox: %v, %v", box, err)
	}
	if _, err = c.CreateInbox(ctx, "x", "lab.plain.test"); !errors.Is(err, ErrUnsupportedDomain) {
		t.Errorf("subdomain of non-wildcard: err = %v", err)
	}
	if _, err = c.CreateInbox(ctx, "x", "off.test"); !errors.Is(err, ErrUnsupportedDomain) {
		t.Errorf("inactive domain: err = %v", err)
	}
	if _, err = c.CreateInbox(ctx, "bad name", "plain.test"); !errors.Is(err, ErrInvalidAddress) {
		t.Errorf("invalid local: err = %v", err)
	}
	if n := f.verifications.Load(); n != 1 {
		t.Errorf("browser verification ran %d times, want 1", n)
	}
}

func TestTokenRefreshAndPagination(t *testing.T) {
	f := &fakeSite{emails: []map[string]any{
		email("3", 30, "c", ""), email("2", 20, "b", ""), email("1", 10, "a", ""),
	}}
	c := newTestClient(t, f)
	ctx := context.Background()
	box, err := c.Inbox(ctx, "a@plain.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Inbox(ctx, "a@plain.test"); err != nil || f.tokens.Load() != 1 {
		t.Fatalf("token should be cached: tokens=%d err=%v", f.tokens.Load(), err)
	}

	f.rejectNext.Store(true) // the token is refused once: the client must fetch a new one
	page, err := box.Messages(ctx)
	if err != nil || len(page) != 2 {
		t.Fatalf("Messages = %d, %v", len(page), err)
	}
	if f.tokens.Load() != 2 {
		t.Errorf("tokens issued = %d, want 2", f.tokens.Load())
	}

	all, err := box.AllMessages(ctx)
	if err != nil || len(all) != 3 || all[2].ID != "1" {
		t.Fatalf("AllMessages = %+v, %v", all, err)
	}
}

func TestWaitFor(t *testing.T) {
	f := &fakeSite{emails: []map[string]any{
		email("1", 10, "Welcome", "Thanks for joining in 2026."),
		email("2", 20, "Your code", "Your verification code is 482913"),
	}}
	c := newTestClient(t, f)
	ctx := context.Background()
	box, err := c.Inbox(ctx, "a@plain.test")
	if err != nil {
		t.Fatal(err)
	}

	code, err := box.WaitForCode(ctx, WaitOptions{Timeout: 5 * time.Second, Interval: 10 * time.Millisecond})
	if err != nil || code != "482913" {
		t.Fatalf("WaitForCode = %q, %v", code, err)
	}
	m, err := box.WaitFor(ctx, WaitOptions{Timeout: time.Second, Subject: "WELCOME", Sender: "svc.org"})
	if err != nil || m.ID != "1" || !m.Full {
		t.Fatalf("WaitFor = %+v, %v", m, err)
	}

	_, err = box.WaitFor(ctx, WaitOptions{Timeout: 60 * time.Millisecond, Interval: 10 * time.Millisecond, Subject: "nope"})
	if !errors.Is(err, ErrWaitTimeout) {
		t.Errorf("timeout: err = %v", err)
	}
	_, err = box.WaitFor(ctx, WaitOptions{Timeout: 60 * time.Millisecond, Interval: 10 * time.Millisecond, SkipExisting: true})
	if !errors.Is(err, ErrWaitTimeout) {
		t.Errorf("SkipExisting: err = %v", err)
	}

	cctx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	_, err = box.WaitFor(cctx, WaitOptions{Timeout: 5 * time.Second, Interval: 10 * time.Millisecond, Subject: "nope"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancelled context: err = %v", err)
	}
}

func TestErrors(t *testing.T) {
	c := newTestClient(t, &fakeSite{turnstile: true})
	_, err := c.Inbox(context.Background(), "a@plain.test")
	if !errors.Is(err, ErrVerificationRequired) {
		t.Fatalf("err = %v, want ErrVerificationRequired", err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden || apiErr.Message != "Turnstile required" {
		t.Errorf("APIError = %+v", apiErr)
	}

	f := &fakeSite{}
	c = newTestClient(t, f)
	box, err := c.Inbox(context.Background(), "a@plain.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = box.Get(context.Background(), "missing"); !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Errorf("Get(missing): err = %v", err)
	}
	if _, err = c.Inbox(context.Background(), "no-at-sign"); !errors.Is(err, ErrInvalidAddress) {
		t.Errorf("invalid address: err = %v", err)
	}
}

func TestDomainDetailsAndNewDomains(t *testing.T) {
	f := &fakeSite{}
	c := newTestClient(t, f)
	ctx := context.Background()

	ds, err := c.Domains(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Domain{}
	for _, d := range ds {
		byName[d.Name] = d
	}
	plain, wild, nodate := byName["plain.test"], byName["wild.test"], byName["nodate.test"]
	if !plain.MXChecked || !plain.MXValid || plain.MXRecords != "10 mx.test" || plain.AddedAt.Location() != time.UTC {
		t.Errorf("plain.test details: %+v", plain)
	}
	if age := time.Since(plain.AddedAt); age < 89*24*time.Hour || age > 91*24*time.Hour {
		t.Errorf("plain.test AddedAt = %v", plain.AddedAt)
	}
	if !wild.MXChecked || wild.MXValid {
		t.Errorf("wild.test MX: %+v", wild)
	}
	if !nodate.AddedAt.IsZero() || nodate.MXChecked {
		t.Errorf("nodate.test should have no details: %+v", nodate)
	}

	names := func(ds []Domain) string {
		var n []string
		for _, d := range ds {
			n = append(n, d.Name)
		}
		return strings.Join(n, ",")
	}
	for within, want := range map[time.Duration]string{
		7 * 24 * time.Hour:   "wild.test",
		365 * 24 * time.Hour: "wild.test,plain.test",
		time.Hour:            "",
	} {
		got, err := c.NewDomains(ctx, within)
		if err != nil || names(got) != want {
			t.Errorf("NewDomains(%v) = %q, %v; want %q", within, names(got), err, want)
		}
	}
	if again, _ := c.Domains(ctx); len(again) != 3 || again[0].Name != "plain.test" {
		t.Errorf("NewDomains must not reorder the cached list: %v", names(again))
	}
}

func TestDomainStatusFailureIsNotFatal(t *testing.T) {
	c := newTestClient(t, &fakeSite{statusDown: true})
	ds, err := c.Domains(context.Background())
	if err != nil || len(ds) != 3 {
		t.Fatalf("Domains = %v, %v", ds, err)
	}
	for _, d := range ds {
		if !d.AddedAt.IsZero() || d.MXChecked {
			t.Errorf("%s should have no details: %+v", d.Name, d)
		}
	}
}
