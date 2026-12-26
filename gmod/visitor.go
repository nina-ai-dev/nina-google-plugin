package gmod

// nina-visitor-form (beta), the visitor form (nina-narratives s-9e82adeb, design v2): the office's Google Doc template, its {{placeholders}}
// filled on her card at reception, signed there with a pen, and kept as a PDF in the office's own Drive. Her part is
// one tool, google_visitor_form, which brings the card up; the signature is the visitor's act on the card, never a
// tool's. Nothing of a visitor is kept here: the fields wait in memory only until the card signs or clears them, and
// no field's value is ever in her log, a health line or an error (the CONTROL: TestTheVisitorIsNeverInHerLog).

import (
	"errors"
	"strings"
	"time"
)

const (
	maxFields    = 20        // placeholders a template may have
	maxValue     = 200       // bytes of one field's value
	maxSignature = 192 << 10 // the pen's PNG as a data URL (the module's in-buffer is 256 KB)
	pngData      = "data:image/png;base64,"
)

// visitor: the form's settings and the fields Nina was told, waiting for the card.
type visitor struct {
	template, folder string // the settings' Doc and folder ("": the Nina collection's "Visitor form", the folder "Visitors")
	group            string // visitor_group: the chat group she tells that a visitor is in the house ("": nobody)
	told             []byte // the tool's fields, as JSON, until the card signs or clears them
	asked            int    // her quiet tasks asked (their ids)
}

// templateID: a Google Doc's id from its link (…/document/d/ID/…) or the id itself; "" when it is neither.
func templateID(s string) string {
	s = strings.TrimSpace(s)
	if _, rest, ok := strings.Cut(s, "/d/"); ok {
		s, _, _ = strings.Cut(rest, "/")
	}
	if len(s) < 10 || len(s) > 128 {
		return ""
	}
	for k := 0; k < len(s); k++ {
		c := s[k]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
			return ""
		}
	}
	return s
}

// role: what a placeholder is when it is not a field: "date", "time" or "signature", by its name or its last word
// ({{visit_date}}, {{visitor_signature}}: the office's template of 2026-12-26); "" a field the visitor fills in.
func role(name string) string {
	for _, r := range []string{"date", "time", "signature"} {
		if name == r || strings.HasSuffix(name, "_"+r) {
			return r
		}
	}
	return ""
}

// hers: the placeholders she fills herself, not fields of the card.
func hers(name string) bool { return role(name) != "" }

// placeholder: the name inside {{ }} as the card asks for it ("" when it is not one: Google split it with formatting).
func placeholder(in string) string {
	n := strings.ToLower(strings.TrimSpace(in))
	if n == "" || len(n) > 40 {
		return ""
	}
	for k := 0; k < len(n); k++ {
		c := n[k]
		if !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '_' || c == '-' || c == ' ') {
			return ""
		}
	}
	return strings.ReplaceAll(n, " ", "_")
}

// Placeholders: the card's fields, each {{name}} of the template once, in order (date, time and signature are hers).
// A {{…}} that is not a name is said: its words were split by the template's formatting (one word bold, say), and the
// office retypes it in one style.
func Placeholders(html string) ([]string, error) {
	var names []string
	seen := map[string]bool{}
	for rest := html; ; {
		a := strings.Index(rest, "{{")
		if a < 0 {
			break
		}
		b := strings.Index(rest[a+2:], "}}")
		if b < 0 {
			return nil, errors.New("the template has a {{ with no }}")
		}
		raw := rest[a+2 : a+2+b]
		n := placeholder(raw)
		if n == "" {
			return nil, errors.New("the template's {{" + clip(stripTags(raw), 40) + "}} is not one name: retype it in one style, as {{name}}")
		}
		if !hers(n) && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
		rest = rest[a+2+b+2:]
	}
	if len(names) > maxFields {
		return nil, errors.New("the template has more than 20 fields")
	}
	return names, nil
}

func stripTags(s string) string {
	var b strings.Builder
	in := false
	for _, r := range s {
		switch {
		case r == '<':
			in = true
		case r == '>':
			in = false
		case !in:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// htmlText: a value as HTML text (and safe in an attribute).
func htmlText(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\'':
			b.WriteString("&#39;")
		default:
			if r >= 0x20 || r == '\t' {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// validSignature: the pen's drawing as the card sends it, a PNG data URL (canvas.toDataURL), and nothing else.
func validSignature(s string) error {
	if !strings.HasPrefix(s, pngData+"iVBORw0KGgo") { // a PNG's first bytes in base64
		return errors.New("the signature is not a drawing (a PNG)")
	}
	if len(s) > maxSignature {
		return errors.New("the signature's drawing is too large")
	}
	for k := len(pngData); k < len(s); k++ {
		c := s[k]
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '+' || c == '/' || c == '=') {
			return errors.New("the signature is not a drawing (a PNG)")
		}
	}
	return nil
}

// FillForm: the template's HTML with each {{name}} replaced by its field (as text), {{date}} and {{time}} by the
// signing's, and {{signature}} by the pen's drawing and the time; with no {{signature}}, the drawing goes at its end.
// A missing field is said by its name; a field's value never is.
func FillForm(html string, fields map[string]string, signature string, at time.Time) (string, error) {
	names, err := Placeholders(html)
	if err != nil {
		return "", err
	}
	for _, n := range names {
		v := strings.TrimSpace(fields[n])
		if v == "" {
			return "", errors.New("the field " + n + " is empty")
		}
		if len(v) > maxValue {
			return "", errors.New("the field " + n + " is longer than 200 characters")
		}
	}
	if err := validSignature(signature); err != nil {
		return "", err
	}
	when := at.Format("2006-01-02 15:04")
	pen := `<img src="` + signature + `" alt="signature" width="240" height="80"><br>` + when
	var b strings.Builder
	placed := false
	for rest := html; ; {
		a := strings.Index(rest, "{{")
		if a < 0 {
			b.WriteString(rest)
			break
		}
		e := a + 2 + strings.Index(rest[a+2:], "}}") // Placeholders checked each closes
		b.WriteString(rest[:a])
		n := placeholder(rest[a+2 : e])
		switch role(n) {
		case "date":
			b.WriteString(at.Format("2006-01-02"))
		case "time":
			b.WriteString(at.Format("15:04"))
		case "signature":
			if !placed {
				b.WriteString(pen)
				placed = true
			}
		default:
			b.WriteString(htmlText(strings.TrimSpace(fields[n])))
		}
		rest = rest[e+2:]
	}
	out := b.String()
	if !placed {
		p := pen
		if k := strings.LastIndex(strings.ToLower(out), "</body>"); k >= 0 {
			out = out[:k] + "<p>" + p + "</p>" + out[k:]
		} else {
			out += "<p>" + p + "</p>"
		}
	}
	return out, nil
}

// visitorName: the signed PDF's name in the office's folder: the time only, never the visitor's name.
func visitorName(at time.Time) string { return "Visitor form " + at.Format("2006-01-02 15:04:05") }

// visitorForm: the tool. Her screen brings the card up (web/cards.json's tools); fields the visitor already told
// her wait for it.
func (g *G) visitorForm(raw func(string) string) (string, error) {
	if _, err := g.visitorTemplateID(); err != nil {
		return "", err
	}
	g.visitor.told = nil
	if f := strings.TrimSpace(raw("fields")); strings.HasPrefix(f, "{") && len(f) <= 4<<10 {
		g.visitor.told = []byte(f)
	}
	g.H.Tell("plugin_event", obj("kind", "visitor_form", "data=", "{}")) // an open card reads it again
	return "the visitor form is on her screen: the visitor fills it in and signs it there", nil
}

// UI: its card's calls (nina_ui): GET /ui/visitor (its fields, those told, the template), POST /ui/visitor/sign
// ({fields: {name: value}, signature: a PNG data URL}), POST /ui/visitor/clear (the next visitor).
func (g *G) UI(method, path string, body []byte) (int, []byte) {
	switch {
	case method == "GET" && path == "/ui/visitor":
		return g.visitorState()
	case method == "POST" && path == "/ui/visitor/sign":
		return g.visitorSign(body)
	case method == "POST" && path == "/ui/visitor/clear":
		g.visitor.told = nil
		return 200, []byte(`{"cleared":true}`)
	case method == "POST" && path == "/nina/answer":
		return g.answered(body)
	}
	return 404, obj("error", "no such card call: "+method+" "+path)
}

func (g *G) visitorTemplate() (string, []string, error) {
	id, err := g.visitorTemplateID()
	if err != nil {
		return "", nil, err
	}
	html, err := g.exportTemplate(id)
	if err != nil {
		return "", nil, err
	}
	names, err := Placeholders(html)
	return html, names, err
}

func (g *G) visitorState() (int, []byte) {
	html, names, err := g.visitorTemplate()
	if err != nil {
		g.H.Log("visitor form: " + err.Error())
		return 200, obj("error", err.Error())
	}
	told := doc{g.H, g.visitor.told}
	b := []byte(`{"on":true,"fields":[`)
	for k, n := range names {
		if k > 0 {
			b = append(b, ',')
		}
		v := ""
		if len(g.visitor.told) > 0 {
			v = told.s(n)
		}
		b = append(b, obj("name", n, "value", v)...)
	}
	b = append(b, `],"html":`...)
	return 200, append(q(b, html), '}')
}

func (g *G) visitorSign(body []byte) (int, []byte) {
	html, names, err := g.visitorTemplate()
	if err != nil {
		g.H.Log("visitor form: " + err.Error())
		return 200, obj("error", err.Error())
	}
	d := doc{g.H, body}
	fields := make(map[string]string, len(names))
	for _, n := range names {
		fields[n] = d.s("fields." + n)
	}
	at, _ := g.clock()
	filled, err := FillForm(html, fields, d.s("signature"), at)
	if err != nil {
		g.H.Log("visitor form: " + err.Error()) // its words name a field, never its value
		return 200, obj("error", err.Error())
	}
	if err := g.keepSigned(filled, visitorName(at)); err != nil {
		g.H.Log("visitor form: not kept: " + err.Error())
		return 200, obj("error", "not kept: "+err.Error())
	}
	g.H.Log("visitor form: a signed form kept in her Drive")
	g.visitor.told = nil
	g.tellStaff()
	return 200, []byte(`{"done":true}`)
}
