//go:build live

package gptmail

// Live end-to-end test against the real site. It is excluded from the normal
// test run; enable it with:
//
//	go test -tags live -run TestLive -v
//
// The delivery step needs outbound access to port 25.

import (
	"context"
	"errors"
	"fmt"
	"net/smtp"
	"strings"
	"testing"
	"time"
)

const mx = "email.chatgpt.org.uk:25"

func deliver(to string) error {
	msg := strings.Join([]string{
		"From: Test <probe@example.org>",
		"To: " + to,
		"Subject: Your verification code is 482913",
		"MIME-Version: 1.0",
		`Content-Type: multipart/mixed; boundary="outer"`,
		"",
		"--outer",
		`Content-Type: multipart/alternative; boundary="inner"`,
		"",
		"--inner",
		"Content-Type: text/plain; charset=utf-8",
		"",
		"Hello,",
		"",
		"Your code is 482913.",
		"Link: https://example.org/verify?t=abc123",
		"--inner",
		"Content-Type: text/html; charset=utf-8",
		"",
		`<p>Your code is <b>482913</b>.</p><a href="https://example.org/verify?t=abc123">Verify</a>`,
		"--inner--",
		"--outer",
		"Content-Type: text/plain",
		`Content-Disposition: attachment; filename="note.txt"`,
		"",
		"test content",
		"--outer--",
		"",
	}, "\r\n")
	c, err := smtp.Dial(mx)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Hello("probe.example.org"); err != nil {
		return err
	}
	if err := c.Mail("probe@example.org"); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := fmt.Fprint(w, msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

func TestLive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	c, err := New()
	if err != nil {
		t.Fatal(err)
	}

	domains, err := c.Domains(ctx)
	if err != nil || len(domains) == 0 {
		t.Fatalf("Domains: %d, %v", len(domains), err)
	}
	wild, dated, mx := 0, 0, 0
	for _, d := range domains {
		if d.Wildcard {
			wild++
		}
		if !d.AddedAt.IsZero() {
			dated++
		}
		if d.MXChecked && d.MXValid {
			mx++
		}
	}
	t.Logf("domains: %d (%d wildcard, %d with added date, %d with valid MX)", len(domains), wild, dated, mx)
	if dated < len(domains)/2 {
		t.Errorf("only %d of %d domains carry an added date", dated, len(domains))
	}
	recent, err := c.NewDomains(ctx, 30*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(recent); i++ {
		if recent[i].AddedAt.After(recent[i-1].AddedAt) {
			t.Fatalf("NewDomains is not newest first at %d", i)
		}
	}
	if len(recent) > 0 {
		t.Logf("added in the last 30 days: %d, newest: %s (%s)", len(recent), recent[0].Name, recent[0].AddedAt.Format(time.RFC3339))
		if nb, err := c.CreateInbox(ctx, "", recent[0].Name); err != nil {
			t.Errorf("inbox on the newest domain: %v", err)
		} else if _, err := nb.Messages(ctx); err != nil {
			t.Errorf("reading an inbox on the newest domain: %v", err)
		}
	}

	box, err := c.CreateInbox(ctx, "", domains[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("inbox: %s", box.Address())
	if msgs, err := box.Messages(ctx); err != nil || len(msgs) != 0 {
		t.Fatalf("new inbox should be empty: %d, %v", len(msgs), err)
	}
	if _, err := box.WaitFor(ctx, WaitOptions{Timeout: 4 * time.Second}); !errors.Is(err, ErrWaitTimeout) {
		t.Fatalf("expected a timeout on the empty inbox, got %v", err)
	}

	if err := deliver(box.Address()); err != nil {
		t.Fatalf("SMTP delivery failed (is port 25 open?): %v", err)
	}
	msg, err := box.WaitFor(ctx, WaitOptions{Timeout: 90 * time.Second, Sender: "example.org"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("received: %s | code: %s | links: %v", msg.Subject, msg.Code(), msg.Links())
	if !msg.Full || msg.Code() != "482913" || msg.HTML == "" {
		t.Errorf("unexpected message: %+v", msg)
	}
	if links := msg.Links(); len(links) == 0 || links[0] != "https://example.org/verify?t=abc123" {
		t.Errorf("Links() = %v", links)
	}
	if len(msg.Attachments) != 1 || msg.Attachments[0].Filename != "note.txt" {
		t.Fatalf("attachments = %+v", msg.Attachments)
	}
	data, err := box.Download(ctx, msg.Attachments[0])
	if err != nil || strings.TrimSpace(string(data)) != "test content" {
		t.Errorf("Download = %q, %v", data, err)
	}
	if all, err := box.AllMessages(ctx); err != nil || len(all) != 1 || all[0].ID != msg.ID {
		t.Errorf("AllMessages = %+v, %v", all, err)
	}

	// A rejected token must be replaced transparently.
	c.mu.Lock()
	c.tokens[box.Address()] = tokenEntry{"invalid-token", time.Now().Add(time.Hour)}
	c.mu.Unlock()
	if msgs, err := box.Messages(ctx); err != nil || len(msgs) != 1 {
		t.Errorf("after token rejection: %d, %v", len(msgs), err)
	}

	if err := box.Delete(ctx, msg.ID); err != nil {
		t.Errorf("Delete: %v", err)
	}
	if msgs, err := box.Messages(ctx); err != nil || len(msgs) != 0 {
		t.Errorf("after delete: %d, %v", len(msgs), err)
	}
	if n, err := box.Clear(ctx); err != nil || n != 0 {
		t.Errorf("Clear = %d, %v", n, err)
	}

	for _, d := range domains {
		if d.Wildcard {
			sub, err := c.CreateInbox(ctx, "test", "lab."+d.Name)
			if err != nil {
				t.Errorf("wildcard subdomain: %v", err)
			} else {
				t.Logf("subdomain: %s", sub.Address())
			}
			break
		}
	}
}
