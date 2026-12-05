package gptmail

import (
	"encoding/json"
	"reflect"
	"testing"
)

// Some fixtures are deliberately written in Portuguese: they exercise the
// non-English keywords the extractor recognises.
func TestCode(t *testing.T) {
	cases := []struct {
		subject, text, html, want string
	}{
		{"Your verification code is 482913", "Hello,\n\nYour code is 482913.", "", "482913"},
		{"Order 20261205 confirmed", "", "<p>Order 20261205. Your verification code: 4471</p>", "4471"},
		{"Your OTP", "", "<p>Use 55-1234 as ref. OTP: <span>830 114</span></p>", "830114"},
		{"Verify your email", "Enter this code: 123-456 to continue. (c) 2025 Acme Inc.", "", "123456"},
		{"731905 is your verification code", "Hi, thanks for signing up in 2026!", "", "731905"},
		{"Your code", "G-582931 is your verification code", "", "582931"},
		{"Welcome", "Thanks for joining us in 2026. Call 0800 555 1234.", "", ""},
		{"Account Activation", "Account activation link: https://example.org/activate/70a1979add6a4b95af566009b5d33196", "", ""},
		{"Weekly news", "Check out 1500 offers. 12345 Main Street, ZIP 01310-100.", "", ""},
		{"Access", "Access token: 77120934. Do not share it.", "", "77120934"},
		{"Code", "", "<table><tr><td>Code</td></tr><tr><td><h1>0042</h1></td></tr></table><p>Expires in 15 minutes</p>", "0042"},
		{"Confirmação de cadastro", "", "<div>© 2026 Empresa Ltda. Atendimento 0800 123 4567.</div>" +
			"<p>Olá João, seu código de verificação é <b>918273</b>. Válido por 10 minutos.</p>", "918273"},
		{"Login", "Sua senha temporária: 90817263\nPedido 1234567", "", "90817263"},
		{"Aviso", "Ligue 0800 7001 para falar com o suporte. Código de cliente no app.", "", ""},
	}
	for _, c := range cases {
		m := Message{Subject: c.subject, Text: c.text, HTML: c.html}
		if got := m.Code(); got != c.want {
			t.Errorf("%q: Code() = %q, want %q (ranked: %+v)", c.subject, got, c.want, m.rankedCodes())
		}
	}
}

func TestCodesRanking(t *testing.T) {
	m := Message{Subject: "Verify", Text: "Enter this code: 123456. (c) 2025 Acme Inc."}
	if got, want := m.Codes(), []string{"123456", "2025"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Codes() = %v, want %v", got, want)
	}
}

func TestLinksAndBody(t *testing.T) {
	m := Message{
		Text: "See https://example.org/a. Also https://example.org/b?x=1, thanks",
		HTML: `<p>Hi &amp; welcome</p><a href="https://example.org/c?x=1&amp;y=2">go</a><a HREF='mailto:a@b.c'>mail</a>`,
	}
	want := []string{"https://example.org/c?x=1&y=2", "https://example.org/a", "https://example.org/b?x=1"}
	if got := m.Links(); !reflect.DeepEqual(got, want) {
		t.Errorf("Links() = %v, want %v", got, want)
	}
	if got := (Message{HTML: "<p>Hi &amp; welcome</p>"}).Body(); got != " Hi & welcome " {
		t.Errorf("Body() = %q", got)
	}
	if got := m.Body(); got != m.Text {
		t.Errorf("Body() should prefer the text part, got %q", got)
	}
}

func TestParseMessage(t *testing.T) {
	raw := json.RawMessage(`{"id":"c_1","email_address":"a@b.cc","from_address":"x@y.org","subject":"S",
		"content":"hello","html_content":"<p>hello</p>","has_html":true,"timestamp":1796447586,"raw_size":10,
		"attachment_count":1,"headers":"From: x","attachments":[{"id":"a1","filename":"","content_type":"",
		"size":17,"inline":false,"content_id":"","download_url":"/api/email/c_1/attachments/a1?email=a%40b.cc"}]}`)
	m, err := parseMessage(raw, true)
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "c_1" || m.To != "a@b.cc" || m.Sender != "x@y.org" || !m.HasHTML || !m.Full || m.Timestamp != 1796447586 {
		t.Errorf("unexpected message: %+v", m)
	}
	if len(m.Attachments) != 1 || m.Attachments[0].Filename != "attachment" ||
		m.Attachments[0].ContentType != "application/octet-stream" || m.Attachments[0].Size != 17 {
		t.Errorf("unexpected attachments: %+v", m.Attachments)
	}
	if got := m.ReceivedAt().Format("2006-01-02 15:04:05"); got != "2026-12-05 05:13:06" {
		t.Errorf("ReceivedAt() = %s", got)
	}
}
