package gmod

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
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

// drive: a fake of Drive's REST for the visitor form: the Nina collection (a folder "Nina" with the Doc "Visitor
// form"), the visitors folder (made at the first signing), the Doc made from HTML, its PDF, the PDF's place, the
// Doc's delete. Every call is seen in order; fail names a step that answers 500.
type drive struct {
	t                 *testing.T
	seen              []string
	nina, visitors    bool   // the folder "Nina" with its template; the visitors folder made
	fail              string // "pdf", "doc", "delete"
	uploaded, patched string // the HTML sent as the Doc; the PDF's PATCH (query and body)
	docs, deleted     int
}

func (d *drive) server() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		q := r.URL.Query()
		step := r.Method + " " + r.URL.Path
		d.seen = append(d.seen, step)
		if r.Header.Get("Authorization") != "Bearer at-1" {
			w.WriteHeader(401)
			return
		}
		js := func(v string) { w.Header().Set("Content-Type", "application/json"); io.WriteString(w, v) }
		switch {
		case step == "GET /files" && strings.Contains(q.Get("q"), "name = 'Nina'"):
			if d.nina {
				js(`{"files":[{"id":"NINA"}]}`)
			} else {
				js(`{"files":[]}`)
			}
		case step == "GET /files" && strings.Contains(q.Get("q"), "name = 'Visitor form'") && strings.Contains(q.Get("q"), "'NINA' in parents"):
			js(`{"files":[{"id":"TPL0123456"}]}`)
		case step == "GET /files" && strings.Contains(q.Get("q"), "key='nina' and value='visitors'"):
			if d.visitors {
				js(`{"files":[{"id":"VIS"}]}`)
			} else {
				js(`{"files":[]}`)
			}
		case step == "POST /files":
			if !strings.Contains(string(b), `"name":"Visitors"`) || !strings.Contains(string(b), `"nina":"visitors"`) {
				d.t.Errorf("the visitors folder made as %s", b)
			}
			d.visitors = true
			js(`{"id":"VIS"}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/export") && q.Get("mimeType") == "text/html":
			if r.URL.Path != "/files/1AbC_dEf-123456789/export" && r.URL.Path != "/files/TPL0123456/export" {
				d.t.Errorf("exported %s", r.URL.Path)
			}
			io.WriteString(w, template)
		case step == "POST /upload/files" && q.Get("uploadType") == "multipart":
			if d.fail == "doc" {
				w.WriteHeader(500)
				return
			}
			d.docs++
			d.uploaded = string(b)
			js(`{"id":"DOC1"}`)
		case step == "GET /files/DOC1/export" && q.Get("mimeType") == "application/pdf":
			if d.fail == "pdf" {
				w.WriteHeader(500)
				return
			}
			io.WriteString(w, "%PDF-1.4 fake")
		case step == "POST /upload/files" && q.Get("uploadType") == "media":
			if string(b) != "%PDF-1.4 fake" || r.Header.Get("Content-Type") != "application/pdf" {
				d.t.Errorf("the PDF uploaded as %q %q", r.Header.Get("Content-Type"), b)
			}
			js(`{"id":"PDF1","parents":["ROOT"]}`)
		case step == "PATCH /files/PDF1":
			d.patched = r.URL.RawQuery + " " + string(b)
			js(`{"id":"PDF1"}`)
		case step == "DELETE /files/DOC1":
			if d.fail == "delete" {
				w.WriteHeader(500)
				return
			}
			d.deleted++
			w.WriteHeader(204)
		default:
			d.t.Errorf("an unexpected call: %s ?%s", step, r.URL.RawQuery)
			w.WriteHeader(404)
		}
	}))
}

// visitorSetup: the plugin with the form's settings, on the fake Drive.
func visitorSetup(t *testing.T, cfg string) (*G, *fake, *drive) {
	f := &fake{t: t, env: map[string]string{"NINA_PLUGIN_CONFIG": cfg}, now: at, files: map[string]string{}, access: "at-1"}
	d := &drive{t: t, nina: true}
	s := d.server()
	t.Cleanup(s.Close)
	g := New(f)
	g.DriveAPI, g.DriveUploadAPI = s.URL, s.URL+"/upload"
	return g, f, d
}

const visitorCfg = `{"visitor_template": "https://docs.google.com/document/d/1AbC_dEf-123456789/edit"}`

func ui(t *testing.T, g *G, method, path, body string) map[string]any {
	t.Helper()
	code, b := g.UI(method, path, []byte(body))
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s %s: %d %s: %v", method, path, code, b, err)
	}
	return m
}

func TestTheFormIsOffWithoutItsTemplate(t *testing.T) {
	// no link set and no folder "Nina" in her Drive; a link that is no Doc's is as none
	for _, cfg := range []string{`{}`, `{"visitor_template": "not a doc"}`} {
		g, _, d := visitorSetup(t, cfg)
		d.nina = false
		if _, err := g.Tool("google_visitor_form", []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "the visitor form is off") {
			t.Fatalf("%s: %v", cfg, err)
		}
		if m := ui(t, g, "GET", "/ui/visitor", ""); !strings.Contains(m["error"].(string), "off") {
			t.Fatalf("%s: the card: %v", cfg, m)
		}
		if d.docs != 0 {
			t.Fatalf("%s: a Doc was made", cfg)
		}
	}
}

func TestTheTemplateIsTheNinaCollectionsVisitorForm(t *testing.T) {
	g, _, d := visitorSetup(t, `{}`)
	m := ui(t, g, "GET", "/ui/visitor", "")
	if m["on"] != true || m["html"] != template {
		t.Fatalf("the Doc \"Visitor form\" in her folder \"Nina\": %v (%q)", m, d.seen)
	}
}

func TestTheCardSignsAndForgets(t *testing.T) {
	g, f, d := visitorSetup(t, visitorCfg)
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
	if m["done"] != true || d.docs != 1 {
		t.Fatalf("signed: %v, Docs made %d", m, d.docs)
	}
	if !strings.Contains(d.uploaded, `"name":"Visitor form 2026-12-16 15:52:07"`) || !strings.Contains(d.uploaded, "Name: "+visitorName0) || !strings.Contains(d.uploaded, `<img src="`+pen) {
		t.Fatalf("the Doc made from: %.300s", d.uploaded)
	}
	want := []string{"GET /files/1AbC_dEf-123456789/export", "GET /files/1AbC_dEf-123456789/export", "GET /files", "POST /files",
		"POST /upload/files", "GET /files/DOC1/export", "POST /upload/files", "PATCH /files/PDF1", "DELETE /files/DOC1"}
	if strings.Join(d.seen, ", ") != strings.Join(want, ", ") {
		t.Fatalf("Drive's calls:\n got  %q\n want %q", d.seen, want)
	}
	if d.patched != `fields=id&addParents=VIS&removeParents=ROOT {"name":"Visitor form 2026-12-16 15:52:07"}` || d.deleted != 1 {
		t.Fatalf("the PDF into the visitors folder %q, the Doc deleted %d", d.patched, d.deleted)
	}
	task := f.told[len(f.told)-1]
	if !strings.HasPrefix(task, "plugin_task ") || !strings.Contains(task, "each of your groups") || !strings.Contains(task, `\"Visitor arrived at 15:52. Please be polite.\"`) {
		t.Fatalf("her task to tell the staff group: %q", task)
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

func TestTheDocIsDeletedWhenThePDFFails(t *testing.T) {
	g, f, d := visitorSetup(t, visitorCfg)
	d.fail = "pdf"
	m := ui(t, g, "POST", "/ui/visitor/sign", `{"fields": {"name": "`+visitorName0+`", "organisation": "`+visitorOrg+`"}, "signature": "`+pen+`"}`)
	if m["done"] == true || !strings.Contains(fmt.Sprint(m["error"]), "not kept") {
		t.Fatalf("a PDF that failed is said: %v", m)
	}
	if d.deleted != 1 {
		t.Fatalf("the Doc with the signature left behind (deleted %d): %q", d.deleted, d.seen)
	}
	for _, l := range f.told {
		if strings.HasPrefix(l, "plugin_task") {
			t.Fatalf("the staff told of a form not kept: %q", l)
		}
	}
}

// A form not kept tells nobody: her groups hear of a visitor only once the signed form is in her Drive.
func TestNotKeptNoTask(t *testing.T) {
	g, f, d := visitorSetup(t, visitorCfg)
	d.fail = "pdf"
	if m := ui(t, g, "POST", "/ui/visitor/sign", `{"fields": {"name": "`+visitorName0+`", "organisation": "`+visitorOrg+`"}, "signature": "`+pen+`"}`); m["done"] == true {
		t.Fatalf("kept, though its PDF failed: %v", m)
	}
	for _, l := range f.told {
		if strings.HasPrefix(l, "plugin_task") {
			t.Fatalf("not kept, yet her groups told: %q", l)
		}
	}
	if code, _ := g.UI("POST", "/nina/answer", []byte(`{"id": "visitor-1", "text": "sent"}`)); code != 200 {
		t.Fatalf("her answer's route: %d", code)
	}
}

// The CONTROL: whatever happens on the card (signed, refused, not kept), no field's value is in her log, in what
// she is told, or in an error the card shows staff.
func TestTheVisitorIsNeverInHerLog(t *testing.T) {
	g, f, d := visitorSetup(t, visitorCfg)
	var said []string
	sign := func(body string) {
		_, b := g.UI("POST", "/ui/visitor/sign", []byte(body))
		said = append(said, string(b))
	}
	g.Tool("google_visitor_form", []byte(`{"fields": {"name": "`+visitorName0+`", "organisation": "`+visitorOrg+`"}}`))
	full := `{"fields": {"name": "` + visitorName0 + `", "organisation": "` + visitorOrg + `"}, "signature": "` + pen + `"}`
	sign(`{"fields": {"name": "` + visitorName0 + `"}, "signature": "` + pen + `"}`)                             // a field missing
	sign(`{"fields": {"name": "` + visitorName0 + `", "organisation": "` + visitorOrg + `"}, "signature": "x"}`) // no drawing
	sign(`{"fields": {"name": "` + strings.Repeat(visitorName0, 20) + `", "organisation": "` + visitorOrg + `"}, "signature": "` + pen + `"}`)
	d.fail = "pdf"
	sign(full) // not kept
	d.fail = "doc"
	sign(full) // no Doc made
	d.fail = ""
	sign(full) // kept: her task to tell the staff
	g.UI("POST", "/nina/answer", []byte(`{"id": "visitor-1", "error": "held"}`))
	if len(f.logs) < 5 {
		t.Fatalf("each refusal is in her log: %q", f.logs)
	}
	for _, line := range append(append(f.logs, f.told...), said...) {
		if strings.Contains(line, "Ada") || strings.Contains(line, visitorOrg) {
			t.Fatalf("the visitor in her log, her telling or the card's error: %q", line)
		}
	}
}

// The office's template of 2026-12-26 (a dummy notice, testdata/visitor-gdpr.html): {{visitor_name}} is the
// visitor's one field; {{visit_date}} is hers, and the pen goes at {{visitor_signature}}.
func TestTheOfficesTemplate(t *testing.T) {
	b, err := os.ReadFile("testdata/visitor-gdpr.html")
	if err != nil {
		t.Fatal(err)
	}
	names, err := Placeholders(string(b))
	if err != nil || strings.Join(names, ",") != "visitor_name" {
		t.Fatalf("the card's fields: %q %v", names, err)
	}
	out, err := FillForm(string(b), map[string]string{"visitor_name": visitorName0}, pen, at)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<td class="field-value">` + visitorName0 + `</td>`, `<td class="field-value">2026-12-16</td>`,
		`<td class="sig-line" colspan="3"><img src="` + pen} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if strings.Contains(out, "{{") || strings.Count(out, `<img src="`) != 1 {
		t.Fatalf("a placeholder left, or the pen twice")
	}
}
