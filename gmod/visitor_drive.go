package gmod

// The visitor form's Drive half (s-9e82adeb design v2; the user, 2026-12-26: one template document from the Nina
// collection, the signed form kept in the visitor collection of her Google Drive, then her word to the staff group).
// The probe of 2026-12-26 answered the one unknown: Drive's HTML import keeps the pen's data: image, in the Doc and
// in its PDF. The calls, on the module's own token:
//
//	the template:  GET  drive/v3/files/{template}/export?mimeType=text/html             (drive.readonly)
//	the form:      POST upload/drive/v3/files?uploadType=multipart  HTML → a Google Doc     (drive.file)
//	the PDF:       relay GET files/{doc}/export?mimeType=application/pdf → POST upload ?uploadType=media
//	its place:     PATCH files/{pdf}?addParents={folder}&removeParents={its first parent}  {name}
//	no copy left:  DELETE files/{doc}   (a delete, not the trash; also when the PDF failed)
//
// Where they are when the settings name none: the template is the Google Doc named "Visitor form" in her folder
// "Nina" (the Nina collection); the signed PDFs go to her folder "Visitors" (the visitor collection), made by her
// at the first signing (drive.file writes only into what she made or was given), found again by its appProperties.

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

const (
	DriveAPI       = "https://www.googleapis.com/drive/v3"
	DriveUploadAPI = "https://www.googleapis.com/upload/drive/v3"
	folderMime     = "application/vnd.google-apps.folder"
	docMime        = "application/vnd.google-apps.document"
	ninaFolder     = "Nina"         // the Nina collection: where the template is
	templateName   = "Visitor form" // the template's name there
	visitorsFolder = "Visitors"     // the visitor collection: where the signed forms go
	visitorsMark   = "visitors"     // its appProperties nina=visitors: hers, found again whatever it is renamed to
	boundary       = "nina-visitor-form-boundary"
)

// drive: one Drive REST call on her token; its status and answer (a copy). ctype "" sends no body's type.
func (g *G) drive(method, u, ctype string, body []byte) (int, []byte, error) {
	tok, err := g.token()
	if err != nil {
		return 0, nil, err
	}
	head := func(tok string) []string {
		h := []string{method + " " + u, "Authorization: Bearer " + tok}
		if ctype != "" {
			h = append(h, "Content-Type: "+ctype)
		}
		return h
	}
	status, b, err := g.get(head(tok), body)
	if err == nil && status == 401 { // the token refused: a new one, once
		if tok, err = g.renew(); err != nil {
			return 0, nil, err
		}
		status, b, err = g.get(head(tok), body)
	}
	return status, b, err
}

// driveJSON: a Drive call whose answer is JSON; a status of 300 or more is an error in Google's words.
func (g *G) driveJSON(what, method, u, ctype string, body []byte) (doc, error) {
	status, b, err := g.drive(method, u, ctype, body)
	if err != nil {
		return doc{}, errors.New("google: " + what + ": " + err.Error())
	}
	if status >= 300 {
		return doc{}, g.apiErr(what, status, b)
	}
	return doc{g.H, b}, nil
}

// findOne: the id of the first file the Drive query q finds ("" none).
func (g *G) findOne(what, q string) (string, error) {
	d, err := g.driveJSON(what, "GET", g.driveAPI()+"/files?pageSize=1&fields=files(id)&q="+esc(q), "", nil)
	if err != nil {
		return "", err
	}
	return d.s("files.0.id"), nil
}

func (g *G) driveAPI() string {
	if g.DriveAPI != "" {
		return g.DriveAPI
	}
	return DriveAPI
}

func (g *G) driveUpload() string {
	if g.DriveUploadAPI != "" {
		return g.DriveUploadAPI
	}
	return DriveUploadAPI
}

// quoteQ: a value inside a Drive query's single quotes.
func quoteQ(s string) string { return strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) }

// visitorTemplateID: the template's id: the setting's, else the Doc "Visitor form" in her folder "Nina".
func (g *G) visitorTemplateID() (string, error) {
	if g.visitor.template != "" {
		return g.visitor.template, nil
	}
	nina, err := g.findOne("the Nina folder", "name = '"+ninaFolder+"' and mimeType = '"+folderMime+"' and trashed = false")
	if err != nil {
		return "", err
	}
	if nina == "" {
		return "", errors.New(`the visitor form is off: no folder "` + ninaFolder + `" in her Google Drive with the Doc "` + templateName + `" in it (or its link in the Google plugin's settings)`)
	}
	id, err := g.findOne("the visitor form's template", "name = '"+templateName+"' and mimeType = '"+docMime+"' and '"+quoteQ(nina)+"' in parents and trashed = false")
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", errors.New(`the visitor form is off: no Google Doc "` + templateName + `" in her folder "` + ninaFolder + `"`)
	}
	return id, nil
}

// exportTemplate: the template as HTML.
func (g *G) exportTemplate(id string) (string, error) {
	status, b, err := g.drive("GET", g.driveAPI()+"/files/"+esc(id)+"/export?mimeType=text%2Fhtml", "", nil)
	if err != nil {
		return "", errors.New("google: the visitor form's template: " + err.Error())
	}
	if status >= 300 {
		return "", g.apiErr("the visitor form's template", status, b)
	}
	return string(b), nil
}

// visitorsFolderID: where the signed forms go: the setting's, else her folder marked visitors, made when missing.
func (g *G) visitorsFolderID() (string, error) {
	if f := templateID(g.visitor.folder); f != "" {
		return f, nil
	}
	id, err := g.findOne("the visitors folder", "appProperties has { key='nina' and value='"+visitorsMark+"' } and mimeType = '"+folderMime+"' and trashed = false")
	if err != nil || id != "" {
		return id, err
	}
	d, err := g.driveJSON("the visitors folder", "POST", g.driveAPI()+"/files?fields=id", "application/json",
		obj("name", visitorsFolder, "mimeType", folderMime, "appProperties=", string(obj("nina", visitorsMark))))
	if err != nil {
		return "", err
	}
	if d.s("id") == "" {
		return "", errors.New("google: the visitors folder: made, but Drive gave no id")
	}
	g.H.Log(`visitor form: made her folder "` + visitorsFolder + `" in her Google Drive`)
	return d.s("id"), nil
}

// keepSigned: the filled form kept as a PDF named name in the visitors folder; the Doc made on the way is deleted
// whatever happens after it was made.
func (g *G) keepSigned(html, name string) (err error) {
	folder, err := g.visitorsFolderID()
	if err != nil {
		return err
	}
	meta := obj("name", name, "mimeType", docMime)
	body := []byte("--" + boundary + "\r\nContent-Type: application/json; charset=UTF-8\r\n\r\n")
	body = append(append(body, meta...), "\r\n--"+boundary+"\r\nContent-Type: text/html; charset=UTF-8\r\n\r\n"...)
	body = append(append(body, html...), "\r\n--"+boundary+"--"...)
	d, err := g.driveJSON("the signed form", "POST", g.driveUpload()+"/files?uploadType=multipart&fields=id", "multipart/related; boundary="+boundary, body)
	if err != nil {
		return err
	}
	docID := d.s("id")
	if docID == "" {
		return errors.New("google: the signed form: made, but Drive gave no id")
	}
	defer func() { // no second copy of the signature is left, the PDF kept or not
		if status, b, derr := g.drive("DELETE", g.driveAPI()+"/files/"+esc(docID), "", nil); derr != nil || status >= 300 && status != 404 {
			why := ""
			if derr != nil {
				why = derr.Error()
			} else {
				why = g.apiErr("", status, b).Error()
			}
			g.H.Log("visitor form: the Doc made on the way was not deleted: " + why)
			if err == nil {
				err = errors.New("google: the Doc made on the way was not deleted")
			}
		}
	}()
	tok, err := g.token()
	if err != nil {
		return err
	}
	from := "GET " + g.driveAPI() + "/files/" + esc(docID) + "/export?mimeType=application%2Fpdf\nAuthorization: Bearer " + tok + "\n\n"
	to := "POST " + g.driveUpload() + "/files?uploadType=media&fields=id,parents\nAuthorization: Bearer " + tok + "\nContent-Type: application/pdf\n\n"
	status, n, err := g.H.Relay([]byte(from), []byte(to), ansBuf[:])
	if err != nil {
		return errors.New("google: the signed form's PDF: " + err.Error())
	}
	if status >= 300 {
		return g.apiErr("the signed form's PDF", status, append([]byte(nil), ansBuf[:n]...))
	}
	pdf := doc{g.H, append([]byte(nil), ansBuf[:n]...)}
	pdfID := pdf.s("id")
	if pdfID == "" {
		return errors.New("google: the signed form's PDF: kept, but Drive gave no id")
	}
	u := g.driveAPI() + "/files/" + esc(pdfID) + "?fields=id&addParents=" + esc(folder)
	if p := pdf.s("parents.0"); p != "" && p != folder {
		u += "&removeParents=" + esc(p)
	}
	_, err = g.driveJSON("the signed form's place", "PATCH", u, "application/json", obj("name", name))
	return err
}

// tellStaff: after a signing, her quiet task: one short, polite word to the staff group that a visitor is in the
// house. Nothing of the visitor is in it; chat_send is hers, so her rules and her gate decide as for any message.
func (g *G) tellStaff() {
	if g.visitor.group == "" {
		return
	}
	g.visitor.asked++
	now, _ := g.clock()
	goal := "Send this message, exactly as written, to the group \"" + g.visitor.group + "\": \"" + staffLine(now) +
		"\" Nothing else is to be done."
	if err := g.H.Tell("plugin_task", obj("id", "visitor-"+strconv.Itoa(g.visitor.asked), "goal", goal)); err != nil {
		g.H.Log("visitor form: the staff group not told: " + err.Error())
	}
}

// staffLine: the group's message, as the office wants it: plain, the time, never who.
func staffLine(now time.Time) string {
	return "Visitor arrived at " + now.Format("15:04") + ". Please be polite."
}

// answered: her quiet task's answer (POST /nina/answer): its outcome in the log, never the message's words.
func (g *G) answered(body []byte) (int, []byte) {
	d := doc{g.H, body}
	if e := d.s("error"); e != "" {
		g.H.Log("visitor form: the staff group not told (" + d.s("id") + "): " + clip(e, 200))
	} else {
		g.H.Log("visitor form: her task to tell the staff group ended (" + d.s("id") + ")")
	}
	return 200, []byte(`{"ok":true}`)
}
