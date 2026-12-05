package gptmail

import (
	"encoding/json"
	"html"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Domain is a mail domain offered by the site.
type Domain struct {
	Name string
	// Wildcard reports whether any subdomain works (e.g. x.domain.tld).
	Wildcard bool
	// AddedAt is when the site added the domain, in UTC. Zero when unknown.
	AddedAt time.Time
	// MXChecked reports whether the site published an MX check for the
	// domain; MXValid and MXRecords are meaningful only when it is true.
	MXChecked bool
	// MXValid is the result of the site's last MX check.
	MXValid bool
	// MXRecords are the MX records seen by that check, e.g. "10 email.gravityengine.cc".
	MXRecords string
}

func (d Domain) String() string { return d.Name }

// Attachment describes a file attached to a message.
type Attachment struct {
	ID          string
	Filename    string
	ContentType string
	Size        int64
	Inline      bool
	ContentID   string
	// DownloadURL is the site-relative URL used by Inbox.Download.
	DownloadURL string
}

// Message is an email received by an inbox.
//
// Messages returned by Inbox.Messages, Inbox.AllMessages and Inbox.Changes are
// summaries: flattened text, no HTML and no attachment list (Full is false).
// Inbox.Get, Inbox.WaitFor and Inbox.WaitForCode return complete messages.
type Message struct {
	ID              string
	To              string
	Sender          string
	Subject         string
	Text            string
	HTML            string
	HasHTML         bool
	Timestamp       int64 // arrival time, Unix seconds
	AttachmentCount int
	Headers         string
	Attachments     []Attachment
	Full            bool
	// Raw is the original JSON returned by the site.
	Raw json.RawMessage
}

type apiAttachment struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	Inline      bool   `json:"inline"`
	ContentID   string `json:"content_id"`
	DownloadURL string `json:"download_url"`
}

type apiMessage struct {
	ID              string          `json:"id"`
	EmailAddress    string          `json:"email_address"`
	FromAddress     string          `json:"from_address"`
	Subject         string          `json:"subject"`
	Content         string          `json:"content"`
	HTMLContent     string          `json:"html_content"`
	HasHTML         bool            `json:"has_html"`
	Timestamp       int64           `json:"timestamp"`
	AttachmentCount int             `json:"attachment_count"`
	Headers         string          `json:"headers"`
	Attachments     []apiAttachment `json:"attachments"`
}

func parseMessage(raw json.RawMessage, full bool) (Message, error) {
	var a apiMessage
	if err := json.Unmarshal(raw, &a); err != nil {
		return Message{}, err
	}
	m := Message{
		ID: a.ID, To: a.EmailAddress, Sender: a.FromAddress, Subject: a.Subject,
		Text: a.Content, HTML: a.HTMLContent, HasHTML: a.HasHTML, Timestamp: a.Timestamp,
		AttachmentCount: a.AttachmentCount, Headers: a.Headers, Full: full, Raw: raw,
	}
	for _, at := range a.Attachments {
		if at.Filename == "" {
			at.Filename = "attachment"
		}
		if at.ContentType == "" {
			at.ContentType = "application/octet-stream"
		}
		m.Attachments = append(m.Attachments, Attachment(at))
	}
	return m, nil
}

// ReceivedAt returns the arrival time in UTC.
func (m Message) ReceivedAt() time.Time { return time.Unix(m.Timestamp, 0).UTC() }

var (
	tagRe     = regexp.MustCompile(`<[^>]+>`)
	hrefRe    = regexp.MustCompile(`(?i)href\s*=\s*["']([^"']+)["']`)
	linkRe    = regexp.MustCompile(`https?://[^\s"'<>)\]]+`)
	keywordRe = regexp.MustCompile(`(?i)c[oó]digo|code|otp|pin\b|passcode|verifica|verify|senha|password|token|验证码|驗證碼|код`)
	noiseRe   = regexp.MustCompile(`(?i)pedido|order|ref\b|refer|invoice|fatura|protocolo|n[º°o]\.?\s*$|#\s*$|tel|fone|phone|0800`)
	adjBefore = regexp.MustCompile(`\d[ .()\-]{1,2}$`)
	adjAfter  = regexp.MustCompile(`^[ .()\-]{1,2}\d`)
)

// Body returns the plain text part, or the HTML with tags stripped when the
// message has no text part.
func (m Message) Body() string {
	if strings.TrimSpace(m.Text) != "" {
		return m.Text
	}
	return html.UnescapeString(tagRe.ReplaceAllString(m.HTML, " "))
}

// Links returns the unique http(s) links found in the HTML and text parts,
// in order of appearance.
func (m Message) Links() []string {
	var found []string
	for _, g := range hrefRe.FindAllStringSubmatch(m.HTML, -1) {
		found = append(found, html.UnescapeString(g[1]))
	}
	found = append(found, linkRe.FindAllString(m.Text, -1)...)
	seen := map[string]bool{}
	var out []string
	for _, u := range found {
		u = strings.TrimRight(u, ".,;")
		if strings.HasPrefix(u, "http") && !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	return out
}

type codeCandidate struct {
	value string
	score int
	pos   int
}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

func window(rs []rune, from, to int) string {
	if from < 0 {
		from = 0
	}
	if to > len(rs) {
		to = len(rs)
	}
	if from >= to {
		return ""
	}
	return string(rs[from:to])
}

func (m Message) rankedCodes() []codeCandidate {
	rs := []rune(m.Subject + "\n" + m.Body())
	n := len(rs)
	best := map[string]codeCandidate{}

	nearKeyword := func(start, end int) int {
		if keywordRe.MatchString(window(rs, start-60, start)) {
			return 10
		}
		if keywordRe.MatchString(window(rs, end, end+30)) {
			return 5
		}
		return 0
	}
	add := func(value string, score, pos int) {
		if cur, ok := best[value]; !ok || score > cur.score {
			best[value] = codeCandidate{value, score, pos}
		}
	}
	digits := func(from, to int) bool {
		if from < 0 || to > n {
			return false
		}
		for i := from; i < to; i++ {
			if !isDigit(rs[i]) {
				return false
			}
		}
		return true
	}

	// Split codes such as "830 114" or "830-114": only accepted right after a keyword.
	var taken [][2]int
	for i := 0; i+7 <= n; i++ {
		if !digits(i, i+3) || (rs[i+3] != ' ' && rs[i+3] != '-') || !digits(i+4, i+7) {
			continue
		}
		if i > 0 && (isWord(rs[i-1]) || rs[i-1] == '-') {
			continue
		}
		if i+7 < n && (isWord(rs[i+7]) || rs[i+7] == '-') {
			continue
		}
		if nearKeyword(i, i+7) == 10 {
			add(string(rs[i:i+3])+string(rs[i+4:i+7]), 13, i)
			taken = append(taken, [2]int{i, i + 7})
		}
		i += 6
	}

	// Plain runs of 4 to 8 digits.
	for i := 0; i < n; {
		if !isDigit(rs[i]) {
			i++
			continue
		}
		s := i
		for i < n && isDigit(rs[i]) {
			i++
		}
		e := i
		if e-s < 4 || e-s > 8 {
			continue
		}
		if s > 0 {
			p := rs[s-1]
			if isWord(p) || p == '/' || p == '=' || p == '&' || p == '?' || p == '.' {
				continue
			}
			if p == '-' && s > 1 && isDigit(rs[s-2]) {
				continue
			}
		}
		if e < n && (isWord(rs[e]) || rs[e] == '-') {
			continue
		}
		inTaken := false
		for _, t := range taken {
			if t[0] <= s && s < t[1] {
				inTaken = true
				break
			}
		}
		if inTaken {
			continue
		}

		v := string(rs[s:e])
		score := nearKeyword(s, e) + 1
		if len(v) == 6 {
			score += 2
		}
		if len(v) == 4 {
			if y, _ := strconv.Atoi(v); y >= 1900 && y <= 2099 {
				score -= 6 // a year
			}
		}
		if strings.HasPrefix(v, "0800") || noiseRe.MatchString(window(rs, s-15, s)) {
			score -= 6 // order number, phone, reference
		}
		if adjBefore.MatchString(window(rs, s-3, s)) || adjAfter.MatchString(window(rs, e, e+3)) {
			score -= 4 // fragment of a longer number (phone, card)
		}
		add(v, score, s)
	}

	out := make([]codeCandidate, 0, len(best))
	for _, c := range best {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].pos < out[j].pos
	})
	return out
}

// Codes returns every code candidate (4 to 8 digits) found in the subject and
// body, most likely first.
func (m Message) Codes() []string {
	ranked := m.rankedCodes()
	out := make([]string, len(ranked))
	for i, c := range ranked {
		out[i] = c.value
	}
	return out
}

// Code returns the most likely verification code, or "" when there is none.
//
// A number only qualifies when it sits next to a word such as "code", "OTP",
// "PIN", "password" or "token" (English, Portuguese, Chinese and Russian
// keywords are recognised). Years, phone numbers and order numbers are
// discarded. For every candidate, including those with no keyword nearby,
// use Codes.
func (m Message) Code() string {
	ranked := m.rankedCodes()
	if len(ranked) > 0 && ranked[0].score > 5 {
		return ranked[0].value
	}
	return ""
}
