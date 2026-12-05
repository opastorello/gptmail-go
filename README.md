# gptmail-go

A small Go library for disposable email inboxes on [GPTMail](https://mail.chatgpt.org.uk).

It talks to the same endpoints the GPTMail web interface uses, so there is no API key,
no account and no browser to drive. Standard library only, zero dependencies.
Create an address, wait for the message, read the verification code.

```go
c, _ := gptmail.New()
box, _ := c.CreateInbox(ctx, "", "")
fmt.Println(box.Address()) // k3v9x2m1qz7p@example-domain.tld

code, _ := box.WaitForCode(ctx, gptmail.WaitOptions{Timeout: 2 * time.Minute})
fmt.Println(code) // 482913
```

Looking for Python? See [gptmail](https://github.com/opastorello/gptmail).

## Contents

- [Features](#features)
- [Installation](#installation)
- [Quick start](#quick-start)
- [Recipes](#recipes)
- [API reference](#api-reference)
- [Verification codes](#verification-codes)
- [Error handling](#error-handling)
- [Command line](#command-line)
- [How it works](#how-it-works)
- [Limitations](#limitations)
- [Development](#development)
- [Disclaimer](#disclaimer)

## Features

- **No API key.** Uses the public web endpoints; session cookie and mailbox tokens are
  obtained and refreshed automatically.
- **Zero dependencies.** Only the Go standard library. Go 1.21+.
- **Over a thousand domains, always current.** The list is read from the site, so new
  domains appear on their own. Pick one, take the newest, let the library choose at
  random, or use any subdomain of a wildcard domain.
- **Blocking waits.** `WaitFor` and `WaitForCode` poll for new mail with filters by
  sender, subject or a custom predicate, and honour `context` cancellation.
- **Useful message helpers.** Plain text, HTML, headers, links and a verification-code
  extractor that ignores years, phone numbers and order numbers.
- **Attachments.** List and download them as bytes.
- **Inbox management.** Paginate through every message, delete one, clear all.
- **Safe for concurrent use.** One `Client` can serve many goroutines.

## Installation

```bash
go get github.com/opastorello/gptmail-go
```

```go
import "github.com/opastorello/gptmail-go"
```

The package name is `gptmail`.

## Quick start

```go
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/opastorello/gptmail-go"
)

func main() {
	ctx := context.Background()

	c, err := gptmail.New()
	if err != nil {
		log.Fatal(err)
	}

	box, err := c.CreateInbox(ctx, "", "") // random name, random domain
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("Use this address:", box.Address())

	msg, err := box.WaitFor(ctx, gptmail.WaitOptions{Timeout: 3 * time.Minute})
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println(msg.Sender)  // no-reply@service.com
	fmt.Println(msg.Subject) // Confirm your account
	fmt.Println(msg.Code())  // 482913, or "" when the email has no code
	fmt.Println(msg.Links()) // [https://service.com/confirm?t=...]
	fmt.Println(msg.Body())  // plain text (HTML stripped when there is no text part)
}
```

## Recipes

### Choose the address

```go
c.CreateInbox(ctx, "", "")                          // random name, random domain
c.CreateInbox(ctx, "john.doe", "")                  // chosen name, random domain
c.CreateInbox(ctx, "john.doe", "rael.cc")           // chosen name and domain
c.CreateInbox(ctx, "john.doe", "lab.icmails.bond")  // subdomain of a wildcard domain
c.Inbox(ctx, "john.doe@rael.cc")                    // reopen an existing address
```

### List domains

```go
domains, err := c.Domains(ctx)
for _, d := range domains {
	fmt.Println(d.Name, d.AddedAt, d.Wildcard)
}
```

Every domain carries the date the site added it (`AddedAt`, UTC) and the result of its
last MX check (`MXChecked`, `MXValid`, `MXRecords`), the same data as the site's
[domains page](https://mail.chatgpt.org.uk/domains/).

### Use the newest domains

Handy when a site has already blocked the older domains.

```go
recent, err := c.NewDomains(ctx, 3*24*time.Hour) // newest first
for _, d := range recent {
	fmt.Println(d.AddedAt.Format("2006-01-02 15:04"), d.Name)
}

box, err := c.CreateInbox(ctx, "", recent[0].Name)
```

### Wait for a specific email

```go
msg, err := box.WaitFor(ctx, gptmail.WaitOptions{
	Timeout:      5 * time.Minute,
	Sender:       "noreply@github.com", // substring, case-insensitive
	Subject:      "verify",             // substring, case-insensitive
	Match:        func(m gptmail.Message) bool { return strings.Contains(m.Body(), "token") },
	SkipExisting: true,                 // only mail that arrives from now on
})
```

### Follow a confirmation link

```go
msg, err := box.WaitFor(ctx, gptmail.WaitOptions{Subject: "activate"})
for _, link := range msg.Links() {
	if strings.Contains(link, "/activate/") {
		// open it
	}
}
```

### Download attachments

```go
for _, att := range msg.Attachments {
	data, err := box.Download(ctx, att)
	if err != nil {
		return err
	}
	os.WriteFile(att.Filename, data, 0o644)
}
```

### Read the whole inbox

```go
summaries, err := box.AllMessages(ctx) // newest first, paginated
for _, s := range summaries {
	full, err := box.Get(ctx, s.ID) // text, HTML, headers, attachments
	fmt.Println(full.ReceivedAt(), full.Sender, full.Subject)
}
```

### Configure the client

```go
c, err := gptmail.New(
	gptmail.WithProxy("http://user:pass@host:8080"),
	gptmail.WithTimeout(60*time.Second),
	gptmail.WithUserAgent("my-agent/1.0"),
)
```

## API reference

Full documentation: [pkg.go.dev/github.com/opastorello/gptmail-go](https://pkg.go.dev/github.com/opastorello/gptmail-go).

### `Client`

| Function | Description |
| --- | --- |
| `New(opts ...Option) (*Client, error)` | Create a client. |
| `WithProxy`, `WithTimeout`, `WithUserAgent`, `WithBaseURL`, `WithHTTPClient` | Options for `New`. |
| `Domains(ctx) ([]Domain, error)` | Active public domains, in the site's order, cached for 10 minutes. |
| `RefreshDomains(ctx) ([]Domain, error)` | Same, bypassing the cache. |
| `NewDomains(ctx, within) ([]Domain, error)` | Domains added within the given period, newest first. |
| `CreateInbox(ctx, local, domain) (*Inbox, error)` | Create or reopen an inbox; `""` means random. |
| `Inbox(ctx, address) (*Inbox, error)` | Open an inbox by full address. |

### `Inbox`

| Method | Description |
| --- | --- |
| `Address() string` | The full email address. |
| `Messages(ctx) ([]Message, error)` | Most recent page, as summaries. |
| `AllMessages(ctx) ([]Message, error)` | Every message, newest first, following pagination. |
| `Changes(ctx) ([]Message, error)` | Only what arrived since the last poll. |
| `ChangesSince(ctx, unix) ([]Message, error)` | What arrived since a given Unix time. |
| `Get(ctx, id) (Message, error)` | Full message: text, HTML, headers, attachments. |
| `Download(ctx, attachment) ([]byte, error)` | Attachment content. |
| `WaitFor(ctx, WaitOptions) (Message, error)` | Block until a matching message arrives; returns it in full. |
| `WaitForCode(ctx, WaitOptions) (string, error)` | Block until a message with a verification code arrives. |
| `Delete(ctx, id) error` | Delete one message. |
| `Clear(ctx) (int, error)` | Delete everything; returns the number removed. |

### `WaitOptions`

| Field | Default | Description |
| --- | --- | --- |
| `Timeout` | 2 minutes | Longest time to wait. |
| `Interval` | 3 seconds | Pause between polls. |
| `Sender` | | Substring of the sender address, case-insensitive. |
| `Subject` | | Substring of the subject, case-insensitive. |
| `Match` | | Predicate applied to the complete message. |
| `SkipExisting` | `false` | Ignore mail already in the inbox when the wait starts. |

### `Domain`

| Field | Type | Description |
| --- | --- | --- |
| `Name` | `string` | Domain name. |
| `Wildcard` | `bool` | Any subdomain works too (e.g. `lab.domain.tld`). |
| `AddedAt` | `time.Time` | When the site added the domain, UTC. Zero when unknown. |
| `MXChecked` | `bool` | The site published an MX check for the domain. |
| `MXValid` | `bool` | Result of that check (meaningful only when `MXChecked`). |
| `MXRecords` | `string` | MX records seen by that check. |

### `Message`

| Member | Type | Description |
| --- | --- | --- |
| `ID` | `string` | Message identifier. |
| `To`, `Sender` | `string` | Recipient and sender addresses. |
| `Subject` | `string` | Subject line. |
| `Text`, `HTML` | `string` | Text and HTML parts. |
| `Headers` | `string` | Raw headers (full messages only). |
| `Timestamp` | `int64` | Arrival time, Unix seconds. |
| `Attachments` | `[]Attachment` | `ID`, `Filename`, `ContentType`, `Size`, `Inline`. |
| `Full` | `bool` | `false` for summaries returned by listings. |
| `Raw` | `json.RawMessage` | The original JSON from the site. |
| `Body()` | `string` | Text part, or the HTML with tags stripped. |
| `ReceivedAt()` | `time.Time` | Arrival time in UTC. |
| `Links()` | `[]string` | Unique http(s) links, in order of appearance. |
| `Code()`, `Codes()` | `string`, `[]string` | Best verification code, and every candidate ranked. |

Messages returned by `Messages`, `AllMessages` and `Changes` are **summaries**:
flattened text, no HTML, no attachment list. Call `Get` for the complete message.
`WaitFor` already returns complete messages.

## Verification codes

`Message.Code()` returns the most likely verification code, or `""`. A number only
qualifies when it sits next to a keyword such as *code*, *OTP*, *PIN*, *password*,
*token* or *verify* (English, Portuguese, Chinese and Russian keywords are recognised).

| Email content | `Code()` |
| --- | --- |
| `Your verification code is 482913` | `482913` |
| `OTP: 830 114` | `830114` |
| `Enter this code: 123-456` | `123456` |
| `G-582931 is your verification code` | `582931` |
| `© 2026 Acme. Call 0800 555 1234.` | `""` |
| `Order 20261205. Your verification code: 4471` | `4471` |

Years, phone numbers, order and reference numbers are ranked down. If a sender ships the
code with no keyword around it, `Code()` is empty; `Codes()` still lists every 4 to 8
digit candidate, most likely first.

## Error handling

Match failures with `errors.Is`; inspect the HTTP details with `errors.As` on `*APIError`.

| Error | Returned when |
| --- | --- |
| `ErrWaitTimeout` | `WaitFor` / `WaitForCode` ran out of time. |
| `ErrAccessDenied` | The mailbox was refused: private domain, rejected token. |
| `ErrRateLimited` | HTTP 429. `APIError.RetryAfter` holds the suggested delay. |
| `ErrVerificationRequired` | The site demanded a browser challenge that plain HTTP cannot pass. |
| `ErrUnsupportedDomain` | The requested domain is not offered by the site. |
| `ErrInvalidAddress` | The local part or address is malformed. |

```go
code, err := box.WaitForCode(ctx, gptmail.WaitOptions{Timeout: time.Minute})
switch {
case errors.Is(err, gptmail.ErrWaitTimeout):
	// nothing arrived
case errors.Is(err, gptmail.ErrRateLimited):
	var apiErr *gptmail.APIError
	errors.As(err, &apiErr)
	time.Sleep(apiErr.RetryAfter)
case err != nil:
	return err
}
```

Cancelling the context aborts any call, including waits, and returns the context error.

## Command line

```bash
go install github.com/opastorello/gptmail-go/cmd/gptmail@latest
```

```bash
gptmail domains                                # list domains with the date each was added; "(*.)" marks wildcard ones
gptmail domains -new 3                         # only domains added in the last 3 days, newest first
gptmail new                                    # create a random inbox
gptmail new -newest                            # create an inbox on the newest domain
gptmail new -local john.doe -domain rael.cc
gptmail list john.doe@rael.cc                  # list every message
gptmail wait -timeout 3m john.doe@rael.cc      # print the next message and its code
```

## How it works

The library replays the three steps the web page performs:

1. `POST /api/browser-verification` with `{}` sets the `gm_browser_verified` cookie,
   valid for 24 hours.
2. `POST /api/inbox-token` with `{"email": ...}` returns a mailbox token valid for
   10 minutes. The site requires the cookie plus same-origin `Origin` / `Referer` headers.
3. Every mailbox call carries the token in the `x-inbox-token` header:

| Endpoint | Purpose |
| --- | --- |
| `GET /api/domains/public` | Domain list |
| `GET /api/domains/status` | Added date and MX check of every domain |
| `GET /api/emails?email=` | Inbox listing (paginated with `before_timestamp` / `before_id`) |
| `GET /api/emails/changes?email=&since=` | Incremental updates |
| `GET /api/email/{id}?email=` | Full message |
| `GET /api/email/{id}/attachments/{attachment_id}?email=` | Attachment download |
| `DELETE /api/email/{id}?email=` | Delete one message |
| `DELETE /api/emails/clear?email=` | Clear the inbox |

Cookie and tokens are renewed transparently, including a retry when a token is rejected
mid-request.

## Limitations

- **Receive only.** GPTMail does not send email.
- **Inboxes are not private.** There is no password: anyone who knows an address can read
  its mail. Use random names and never rely on these inboxes for anything sensitive.
- **Mail expires** according to the site's retention policy.
- **Unofficial endpoints.** They belong to the web interface and may change without notice.

## Development

```bash
git clone https://github.com/opastorello/gptmail-go.git
cd gptmail-go
go test ./...                              # offline: unit tests against a fake site
go test -tags live -run TestLive -v .      # live: full round trip against the real site
```

The live test creates an inbox, delivers a message straight to the GPTMail MX
(`email.chatgpt.org.uk:25`), reads it back, downloads the attachment, forces a token
refresh and cleans up. It needs outbound access to port 25.

```
client.go         Client, options, session and token handling
inbox.go          Inbox: listing, reading, waiting, deleting
message.go        Message, Attachment, Domain, code and link extraction
errors.go         sentinel errors and APIError
cmd/gptmail/      command-line interface
*_test.go         unit tests; live_test.go is behind the "live" build tag
```

## Disclaimer

This is an unofficial project, not affiliated with or endorsed by GPTMail. It relies on
endpoints that are not a documented public API. Use it responsibly, keep request rates
low, and respect the service's terms of use. If you need guaranteed stability, use the
official API offered by the service.
