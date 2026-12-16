package gmod

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// an invented visitor, and an invented drawing (a PNG's first bytes, base64)
const (
	visitorName0 = "Ada Example"
	visitorOrg   = "Example Ltd"
	pen          = pngData + "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"
	template     = `<html><body><h1>Visitor form</h1><p>Name: {{name}}</p><p>From: {{ Organisation }}</p>` +
		`<p>On {{date}} at {{time}}</p><p>Again: {{name}}</p><p>Signed: {{signature}}</p></body></html>`
)

var at = time.Date(2026, 12, 16, 15, 52, 7, 0, time.FixedZone("", 2*3600))

func TestThePlaceholders(t *testing.T) {
	names, err := Placeholders(template)
	if err != nil || strings.Join(names, ",") != "name,organisation" {
		t.Fatalf("fields %q, %v: want name, organisation (once each; date, time and signature are hers)", names, err)
	}
	// Google's export splits a placeholder whose words carry two styles: said, so the office retypes it
	if _, err := Placeholders(`<p>{{na<span style="font-weight:700">me</span>}}</p>`); err == nil || !strings.Contains(err.Error(), "retype") {
		t.Fatalf("a split placeholder: %v", err)
	}
	if _, err := Placeholders(`<p>{{name</p>`); err == nil {
		t.Fatal("a {{ with no }} passed")
	}
	if names, err := Placeholders(`<p>no fields</p>`); err != nil || len(names) != 0 {
		t.Fatalf("no placeholders: %q %v", names, err)
	}
}

func TestTheFillIsTextNeverMarkup(t *testing.T) {
	bad := `<script>alert(1)</script> & "Co" 'x'`
	out, err := FillForm(template, map[string]string{"name": bad, "organisation": visitorOrg}, pen, at)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "<script") || !strings.Contains(out, "&lt;script&gt;alert(1)&lt;/script&gt; &amp; &quot;Co&quot; &#39;x&#39;") {
		t.Fatalf("a field's value went in as markup: %s", out)
	}
	if strings.Count(out, "&lt;script&gt;") != 2 || !strings.Contains(out, "From: "+visitorOrg) {
		t.Fatalf("each placeholder filled, each time: %s", out)
	}
	if !strings.Contains(out, "On 2026-12-16 at 15:52") || strings.Contains(out, "{{") {
		t.Fatalf("date and time hers, nothing left unfilled: %s", out)
	}
}

func TestThePenGoesAtItsPlace(t *testing.T) {
	f := map[string]string{"name": visitorName0, "organisation": visitorOrg}
	two := strings.Replace(template, "</body>", "<p>{{signature}}</p></body>", 1)
	out, err := FillForm(two, f, pen, at)
	if err != nil || strings.Count(out, `<img src="`+pen+`"`) != 1 || !strings.Contains(out, "Signed: <img") {
		t.Fatalf("the drawing once, at the first {{signature}}: %v %s", err, out)
	}
	none := strings.Replace(template, "{{signature}}", "", 1)
	out, _ = FillForm(none, f, pen, at)
	if !strings.HasSuffix(out, `<br>2026-12-16 15:52</p></body></html>`) || strings.Count(out, "<img") != 1 {
		t.Fatalf("no {{signature}}: the drawing and the time at the end of its body: %s", out)
	}
	out, _ = FillForm("<p>{{name}}</p>", f, pen, at)
	if !strings.HasSuffix(out, `<br>2026-12-16 15:52</p>`) {
		t.Fatalf("no body: the drawing at the end: %s", out)
	}
}

func TestASignatureIsADrawingAndNothingElse(t *testing.T) {
	f := map[string]string{"name": visitorName0, "organisation": visitorOrg}
	for _, s := range []string{"", "javascript:alert(1)", "data:image/svg+xml;base64,PHN2Zz4=", pen + `" onerror="alert(1)`,
		pngData + "AAAA", pen + strings.Repeat("A", maxSignature)} {
		if _, err := FillForm(template, f, s, at); err == nil {
			t.Fatalf("taken as a signature: %.60q", s)
		}
	}
}

func TestAMissingFieldIsSaidByItsName(t *testing.T) {
	_, err := FillForm(template, map[string]string{"name": visitorName0, "organisation": "  "}, pen, at)
	if err == nil || err.Error() != "the field organisation is empty" {
		t.Fatalf("%v", err)
	}
	_, err = FillForm(template, map[string]string{"name": strings.Repeat("x", 201), "organisation": visitorOrg}, pen, at)
	if err == nil || strings.Contains(err.Error(), "xxx") {
		t.Fatalf("a long value is refused by the field's name, never echoed: %v", err)
	}
}

func TestTemplateIDs(t *testing.T) {
	for in, want := range map[string]string{
		"https://docs.google.com/document/d/1AbC_dEf-123456789/edit?usp=sharing": "1AbC_dEf-123456789",
		" 1AbC_dEf-123456789 ":                     "1AbC_dEf-123456789",
		"https://example.com/document/d/x/edit":    "",
		"1AbC dEf 123456789":                       "",
		"https://docs.google.com/document/d/../..": "",
	} {
		if got := templateID(in); got != want {
			t.Errorf("templateID(%q) = %q, want %q", in, got, want)
		}
	}
}

// visitorSetup: the plugin with the form's settings, its Drive half faked: the template's HTML, and what it kept.
func visitorSetup(t *testing.T, cfg string) (*G, *fake, *[][3]string) {
	f := &fake{t: t, env: map[string]string{"NINA_PLUGIN_CONFIG": cfg}, now: at, files: map[string]string{}}
	g := New(f)
	kept := &[][3]string{}
	g.visitor.exportHTML = func(id string) (string, error) {
		if id != "1AbC_dEf-123456789" {
			t.Fatalf("exported %q", id)
		}
		return template, nil
	}
	g.visitor.keepPDF = func(html, name, folder string) error {
		*kept = append(*kept, [3]string{html, name, folder})
		return nil
	}
	return g, f, kept
}

const visitorCfg = `{"visitor_template": "https://docs.google.com/document/d/1AbC_dEf-123456789/edit", "visitor_folder": "F1"}`

func ui(t *testing.T, g *G, method, path, body string) map[string]any {
	t.Helper()
	code, b := g.UI(method, path, []byte(body))
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s %s: %d %s: %v", method, path, code, b, err)
	}
	return m
}

func TestTheFormIsOffUntilItsTemplate(t *testing.T) {
	for _, cfg := range []string{`{}`, `{"visitor_template": "not a doc"}`} {
		g, _, _ := visitorSetup(t, cfg)
		if _, err := g.Tool("google_visitor_form", []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "the visitor form is off") {
			t.Fatalf("%s: %v", cfg, err)
		}
		if m := ui(t, g, "GET", "/ui/visitor", ""); !strings.Contains(m["error"].(string), "off") {
			t.Fatalf("%s: the card: %v", cfg, m)
		}
	}
}

func TestTheCardSignsAndForgets(t *testing.T) {
	g, f, kept := visitorSetup(t, visitorCfg)
	s, err := g.Tool("google_visitor_form", []byte(`{"fields": {"name": "`+visitorName0+`"}}`))
	if err != nil || strings.Contains(s, visitorName0) {
		t.Fatalf("%q %v", s, err)
	}
	if len(f.told) != 1 || !strings.Contains(f.told[0], `"kind":"visitor_form"`) {
		t.Fatalf("an open card is told to read again: %q", f.told)
	}
	m := ui(t, g, "GET", "/ui/visitor", "")
	fs, _ := json.Marshal(m["fields"])
	if m["on"] != true || string(fs) != `[{"name":"name","value":"Ada Example"},{"name":"organisation"}]` || m["html"] != template {
		t.Fatalf("the card's fields, what she was told filled in: %s %v", fs, m)
	}
	m = ui(t, g, "POST", "/ui/visitor/sign", `{"fields": {"name": "`+visitorName0+`", "organisation": "`+visitorOrg+`"}, "signature": "`+pen+`"}`)
	if m["done"] != true || len(*kept) != 1 {
		t.Fatalf("signed: %v, kept %d", m, len(*kept))
	}
	k := (*kept)[0]
	if k[1] != "Visitor form 2026-12-16 15:52:07" || k[2] != "F1" || !strings.Contains(k[0], "Name: "+visitorName0) || !strings.Contains(k[0], `<img src="`+pen) {
		t.Fatalf("kept: %q %q %.200s", k[1], k[2], k[0])
	}
	fs, _ = json.Marshal(ui(t, g, "GET", "/ui/visitor", "")["fields"])
	if strings.Contains(string(fs), visitorName0) {
		t.Fatalf("the next visitor sees the last one's name: %s", fs)
	}
	// the next visitor: what she was told goes with Clear too
	g.Tool("google_visitor_form", []byte(`{"fields": {"name": "Bo Example"}}`))
	ui(t, g, "POST", "/ui/visitor/clear", "")
	if fs, _ = json.Marshal(ui(t, g, "GET", "/ui/visitor", "")["fields"]); strings.Contains(string(fs), "Bo Example") {
		t.Fatalf("cleared, yet: %s", fs)
	}
	if m := ui(t, g, "POST", "/ui/visitors", ""); m["error"] == nil {
		t.Fatalf("an unknown card call answered: %v", m)
	}
}

func TestTheDriveHalfWaitsForTheProbe(t *testing.T) {
	g, f, _ := visitorSetup(t, visitorCfg)
	g.visitor.exportHTML, g.visitor.keepPDF = nil, nil
	if m := ui(t, g, "GET", "/ui/visitor", ""); m["error"] != errVisitorDrive.Error() {
		t.Fatalf("%v", m)
	}
	if m := ui(t, g, "POST", "/ui/visitor/sign", `{"fields": {}, "signature": "`+pen+`"}`); m["error"] != errVisitorDrive.Error() {
		t.Fatalf("%v", m)
	}
	if len(f.calls) != 0 {
		t.Fatalf("something was sent: %q", f.calls)
	}
}

// The CONTROL: whatever happens on the card (signed, refused, not kept), no field's value is in her log, in what
// she is told, or in an error the card shows staff.
func TestTheVisitorIsNeverInHerLog(t *testing.T) {
	g, f, _ := visitorSetup(t, visitorCfg)
	var said []string
	sign := func(body string) {
		_, b := g.UI("POST", "/ui/visitor/sign", []byte(body))
		said = append(said, string(b))
	}
	g.Tool("google_visitor_form", []byte(`{"fields": {"name": "`+visitorName0+`", "organisation": "`+visitorOrg+`"}}`))
	full := `{"fields": {"name": "` + visitorName0 + `", "organisation": "` + visitorOrg + `"}, "signature": "` + pen + `"}`
	sign(`{"fields": {"name": "` + visitorName0 + `"}, "signature": "` + pen + `"}`)                         // a field missing
	sign(`{"fields": {"name": "` + visitorName0 + `", "organisation": "` + visitorOrg + `"}, "signature": "x"}`) // no drawing
	sign(`{"fields": {"name": "` + strings.Repeat(visitorName0, 20) + `", "organisation": "` + visitorOrg + `"}, "signature": "` + pen + `"}`)
	g.visitor.keepPDF = func(string, string, string) error { return errors.New("Drive: 503") }
	sign(full) // not kept
	g.visitor.keepPDF = nil
	sign(full) // the Drive half absent
	if len(f.logs) < 5 {
		t.Fatalf("each refusal is in her log: %q", f.logs)
	}
	for _, line := range append(append(f.logs, f.told...), said...) {
		if strings.Contains(line, "Ada") || strings.Contains(line, visitorOrg) {
			t.Fatalf("the visitor in her log, her telling or the card's error: %q", line)
		}
	}
}
