package gptmail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// Inbox is one disposable mailbox. It is safe for concurrent use.
type Inbox struct {
	c       *Client
	address string
	q       string // URL-escaped address

	mu     sync.Mutex
	cursor int64
}

// Address returns the full email address.
func (b *Inbox) Address() string { return b.address }

func (b *Inbox) String() string { return b.address }

type listing struct {
	Emails  []json.RawMessage `json:"emails"`
	Cursor  int64             `json:"cursor"`
	HasMore bool              `json:"has_more"`
	Count   int               `json:"count"`
}

func (b *Inbox) call(ctx context.Context, method, path string, into any) error {
	r, err := b.c.inboxRequest(ctx, method, path, b.address)
	if err != nil {
		return err
	}
	env, err := decode(r)
	if err != nil {
		return err
	}
	if into == nil || len(env.Data) == 0 {
		return nil
	}
	if err := json.Unmarshal(env.Data, into); err != nil {
		return fmt.Errorf("gptmail: unexpected response: %w", err)
	}
	return nil
}

func (b *Inbox) setCursor(v int64) {
	if v > 0 {
		b.mu.Lock()
		b.cursor = v
		b.mu.Unlock()
	}
}

func parseAll(raws []json.RawMessage) ([]Message, error) {
	out := make([]Message, 0, len(raws))
	for _, raw := range raws {
		m, err := parseMessage(raw, false)
		if err != nil {
			return nil, fmt.Errorf("gptmail: unexpected message: %w", err)
		}
		out = append(out, m)
	}
	return out, nil
}

// Messages returns the most recent page of the inbox as summaries. Call Get
// for the complete content of a message.
func (b *Inbox) Messages(ctx context.Context) ([]Message, error) {
	var l listing
	if err := b.call(ctx, http.MethodGet, "/api/emails?email="+b.q, &l); err != nil {
		return nil, err
	}
	b.setCursor(l.Cursor)
	return parseAll(l.Emails)
}

// AllMessages returns every message, newest first, following pagination.
func (b *Inbox) AllMessages(ctx context.Context) ([]Message, error) {
	var out []Message
	path := "/api/emails?email=" + b.q
	for {
		var l listing
		if err := b.call(ctx, http.MethodGet, path, &l); err != nil {
			return nil, err
		}
		page, err := parseAll(l.Emails)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) == 0 || !l.HasMore {
			return out, nil
		}
		last := page[len(page)-1]
		path = fmt.Sprintf("/api/emails?email=%s&before_timestamp=%d&before_id=%s", b.q, last.Timestamp, url.QueryEscape(last.ID))
	}
}

// Changes returns the messages that arrived since the last poll made through
// this Inbox (Messages, Changes or a wait).
func (b *Inbox) Changes(ctx context.Context) ([]Message, error) {
	b.mu.Lock()
	since := b.cursor
	b.mu.Unlock()
	return b.ChangesSince(ctx, since)
}

// ChangesSince returns the messages that arrived since the given Unix time.
func (b *Inbox) ChangesSince(ctx context.Context, since int64) ([]Message, error) {
	if since--; since < 0 {
		since = 0
	}
	var l listing
	if err := b.call(ctx, http.MethodGet, fmt.Sprintf("/api/emails/changes?email=%s&since=%d", b.q, since), &l); err != nil {
		return nil, err
	}
	b.setCursor(l.Cursor)
	return parseAll(l.Emails)
}

// Get returns the complete message: text, HTML, headers and attachments.
func (b *Inbox) Get(ctx context.Context, id string) (Message, error) {
	var raw json.RawMessage
	path := fmt.Sprintf("/api/email/%s?email=%s&include_raw=0", url.PathEscape(id), b.q)
	if err := b.call(ctx, http.MethodGet, path, &raw); err != nil {
		return Message{}, err
	}
	return parseMessage(raw, true)
}

// Download returns the content of an attachment.
func (b *Inbox) Download(ctx context.Context, a Attachment) ([]byte, error) {
	path := a.DownloadURL
	if strings.HasPrefix(path, b.c.baseURL) {
		path = strings.TrimPrefix(path, b.c.baseURL)
	}
	if !strings.HasPrefix(path, "/") {
		return nil, fmt.Errorf("gptmail: attachment %q has no download URL", a.Filename)
	}
	r, err := b.c.inboxRequest(ctx, http.MethodGet, path, b.address)
	if err != nil {
		return nil, err
	}
	if r.status >= 400 {
		_, err := decode(r)
		return nil, err
	}
	return r.body, nil
}

// Delete removes one message.
func (b *Inbox) Delete(ctx context.Context, id string) error {
	return b.call(ctx, http.MethodDelete, fmt.Sprintf("/api/email/%s?email=%s", url.PathEscape(id), b.q), nil)
}

// Clear removes every message and returns how many were deleted.
func (b *Inbox) Clear(ctx context.Context) (int, error) {
	total := 0
	for i := 0; i < 50; i++ {
		var l listing
		if err := b.call(ctx, http.MethodDelete, "/api/emails/clear?email="+b.q, &l); err != nil {
			return total, err
		}
		total += l.Count
		if !l.HasMore {
			break
		}
	}
	return total, nil
}

// WaitOptions filters the message WaitFor is waiting for. The zero value
// waits up to two minutes for any message.
type WaitOptions struct {
	// Timeout is the longest time to wait (default 2 minutes).
	Timeout time.Duration
	// Interval is the pause between polls (default 3 seconds).
	Interval time.Duration
	// Sender must be contained in the sender address (case-insensitive).
	Sender string
	// Subject must be contained in the subject (case-insensitive).
	Subject string
	// Match is an optional predicate applied to the complete message.
	Match func(Message) bool
	// SkipExisting ignores messages already in the inbox when the wait starts.
	SkipExisting bool
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// WaitFor blocks until a message matching opts arrives and returns it in
// full. It returns an error wrapping ErrWaitTimeout when the timeout expires,
// or the context error if ctx is cancelled first.
func (b *Inbox) WaitFor(ctx context.Context, opts WaitOptions) (Message, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = 2 * time.Minute
	}
	if opts.Interval <= 0 {
		opts.Interval = 3 * time.Second
	}
	deadline := time.Now().Add(opts.Timeout)
	sender, subject := strings.ToLower(opts.Sender), strings.ToLower(opts.Subject)

	seen := map[string]bool{}
	batch, err := b.Messages(ctx)
	if err != nil {
		return Message{}, err
	}
	if opts.SkipExisting {
		for _, m := range batch {
			seen[m.ID] = true
		}
		batch = nil
	}
	for {
		sort.SliceStable(batch, func(i, j int) bool { return batch[i].Timestamp < batch[j].Timestamp })
		for _, m := range batch {
			if seen[m.ID] {
				continue
			}
			seen[m.ID] = true
			if sender != "" && !strings.Contains(strings.ToLower(m.Sender), sender) {
				continue
			}
			if subject != "" && !strings.Contains(strings.ToLower(m.Subject), subject) {
				continue
			}
			full, err := b.Get(ctx, m.ID)
			if err != nil {
				return Message{}, err
			}
			if opts.Match == nil || opts.Match(full) {
				return full, nil
			}
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return Message{}, fmt.Errorf("%w: %s after %s", ErrWaitTimeout, b.address, opts.Timeout)
		}
		pause := opts.Interval
		if remaining < pause {
			pause = remaining
		}
		if err := sleep(ctx, pause); err != nil {
			return Message{}, err
		}
		batch, err = b.Changes(ctx)
		if err != nil {
			var apiErr *APIError
			if !errors.As(err, &apiErr) || !errors.Is(err, ErrRateLimited) {
				return Message{}, err
			}
			wait := apiErr.RetryAfter
			if wait <= 0 {
				wait = 10 * time.Second
			}
			if left := time.Until(deadline); wait > left {
				wait = left
			}
			if err := sleep(ctx, wait); err != nil {
				return Message{}, err
			}
			batch = nil
		}
	}
}

// WaitForCode blocks until a message carrying a verification code arrives and
// returns the code. Messages without a code are skipped.
func (b *Inbox) WaitForCode(ctx context.Context, opts WaitOptions) (string, error) {
	user := opts.Match
	opts.Match = func(m Message) bool { return m.Code() != "" && (user == nil || user(m)) }
	m, err := b.WaitFor(ctx, opts)
	if err != nil {
		return "", err
	}
	return m.Code(), nil
}
