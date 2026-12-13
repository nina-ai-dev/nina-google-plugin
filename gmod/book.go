package gmod

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// The person's contact book, and the check every address she sends to passes (the user, 2026-12-13: "contact books,
// with query and verification"; an invite went to two addresses speech recognition had misheard, 2 and 4 characters
// off, possibly real people). An address heard is used only when it is one of the book's; one close to an entry is
// asked as "did you mean"; one the book does not know is spelled back to the person on her confirm card, and goes only
// on their yes (her host's held call: the model cannot give it).
//
// The book: the person's Google contacts and "other contacts" (People API: people they mailed or who mailed them),
// and the people they sent mail to (Gmail). Read again after bookFresh; a source that cannot be read is said, and
// the others still count.

// Contact is one of the person's people, as the book has them.
type Contact struct {
	Name, Address, Source string
}

const (
	bookFresh = 15 * time.Minute
	bookPages = 5
)

// PeopleURL: Google's People API (tests: a fake's).
const PeopleURL = "https://people.googleapis.com/v1"

// Book: the person's contacts, and the sources that could not be read (each with why).
func (g *G) Book() ([]Contact, []string) {
	now, _ := g.clock()
	if g.bookAt.IsZero() || now.Sub(g.bookAt) > bookFresh {
		g.book, g.bookUnread = g.readBook()
		g.bookAt = now
	}
	return g.book, g.bookUnread
}

func (g *G) readBook() ([]Contact, []string) {
	var out []Contact
	var unread []string
	seen := map[string]bool{}
	add := func(name, address, source string) {
		a := normAddr(address)
		if !isAddr(a) || seen[canon(a)] {
			return
		}
		seen[canon(a)] = true
		out = append(out, Contact{Name: strings.TrimSpace(name), Address: a, Source: source})
	}
	people := func(source, path, list string) {
		token := ""
		for page := 0; page < bookPages; page++ {
			u := g.PeopleURL + path + "&pageSize=1000"
			if token != "" {
				u += "&pageToken=" + esc(token)
			}
			r, err := g.api("GET", u, nil)
			if err != nil {
				unread = append(unread, source+": "+err.Error())
				return
			}
			for k := 0; k < r.n(list); k++ {
				p := i(list, k)
				name := r.s(i(p+".names", 0) + ".displayName")
				for e := 0; e < r.n(p+".emailAddresses"); e++ {
					add(name, r.s(i(p+".emailAddresses", e)+".value"), source)
				}
			}
			if token = r.s("nextPageToken"); token == "" {
				return
			}
		}
	}
	people("contacts", "/people/me/connections?personFields=names,emailAddresses", "connections")
	people("other contacts", "/otherContacts?readMask=names,emailAddresses", "otherContacts")
	r, err := g.call(g.GmailURL, "search_threads", obj("pageSize=", "50", "query", "in:sent newer_than:2y"))
	if err != nil {
		unread = append(unread, "sent mail: "+err.Error())
	} else {
		for k := 0; k < r.n("threads"); k++ {
			t := i("threads", k)
			for m := 0; m < r.n(t+".messages"); m++ {
				msg := i(t+".messages", m)
				names := map[string]string{}
				for d := 0; d < r.n(msg+".addressDisplayNames"); d++ {
					a := i(msg+".addressDisplayNames", d)
					names[normAddr(r.s(a+".address"))] = r.s(a + ".displayName")
				}
				for x := 0; x < r.n(msg+".toRecipients"); x++ {
					name, addr := splitAddr(r.s(i(msg+".toRecipients", x)))
					if name == "" {
						name = names[normAddr(addr)]
					}
					add(name, addr, "sent mail")
				}
			}
		}
	}
	return out, unread
}

// splitAddr: "Ana Example <ana@example.org>" → its name and address; a bare address, no name.
func splitAddr(s string) (string, string) {
	if lt := strings.LastIndexByte(s, '<'); lt >= 0 && strings.HasSuffix(strings.TrimSpace(s), ">") {
		return strings.Trim(strings.TrimSpace(s[:lt]), `"' `), strings.TrimSuffix(strings.TrimSpace(s[lt+1:]), ">")
	}
	return "", strings.TrimSpace(s)
}

// normAddr: an address as heard or written, in one form: lower case, the spoken words for its signs ("at", "dot",
// "underscore", "dash"), no spaces.
func normAddr(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "mailto:")
	if strings.ContainsRune(s, ' ') {
		f := strings.Fields(s)
		for k, w := range f {
			switch w {
			case "at":
				f[k] = "@"
			case "dot", "point":
				f[k] = "."
			case "underscore":
				f[k] = "_"
			case "dash", "hyphen", "minus":
				f[k] = "-"
			}
		}
		s = strings.Join(f, "")
	}
	return s
}

func isAddr(a string) bool {
	at := strings.LastIndexByte(a, '@')
	return at > 0 && at < len(a)-3 && strings.Count(a, "@") == 1 && strings.Contains(a[at:], ".") &&
		!strings.ContainsAny(a, " <>,;\"'()")
}

// canon: an address as its mailbox: Gmail ignores the dots of its local part, and googlemail.com is gmail.com.
func canon(a string) string {
	local, domain := splitAt(normAddr(a))
	if domain == "googlemail.com" {
		domain = "gmail.com"
	}
	if domain == "gmail.com" {
		local = strings.ReplaceAll(local, ".", "")
	}
	return local + "@" + domain
}

func splitAt(a string) (string, string) {
	at := strings.LastIndexByte(a, '@')
	if at < 0 {
		return a, ""
	}
	return a[:at], a[at+1:]
}

// near: how far a heard address is from a book's, its local parts compared without their dots (speech drops them),
// on the same domain only; -1 when the domains differ.
func near(heard, known string) int {
	hl, hd := splitAt(canon(heard))
	kl, kd := splitAt(canon(known))
	if hd != kd {
		return -1
	}
	return edits(strings.ReplaceAll(hl, ".", ""), strings.ReplaceAll(kl, ".", ""))
}

// closeTo: a heard address near enough to a book's to be the one meant: at most max(2, a third of its letters) apart,
// or alike in sound.
func closeTo(heard, known string) (int, bool) {
	d := near(heard, known)
	if d < 0 {
		return d, false
	}
	kl, _ := splitAt(canon(known))
	kl = strings.ReplaceAll(kl, ".", "")
	hl, _ := splitAt(canon(heard))
	hl = strings.ReplaceAll(hl, ".", "")
	if d <= max(2, len(kl)/3) {
		return d, true
	}
	s := sound(hl)
	return d, len(s) >= 4 && s == sound(kl)
}

// edits: the Levenshtein distance between a and b (bytes: addresses are ASCII).
func edits(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for x := 1; x <= len(a); x++ {
		prev := row[0]
		row[0] = x
		for y := 1; y <= len(b); y++ {
			cur := row[y]
			cost := 1
			if a[x-1] == b[y-1] {
				cost = 0
			}
			row[y] = min(row[y]+1, row[y-1]+1, prev+cost)
			prev = cur
		}
	}
	return row[len(b)]
}

// sound: a word's sound-alike key (Soundex's classes over every letter, the vowels and h, w, y dropped, repeats
// collapsed; digits kept): "cat" and "kat" are alike.
func sound(s string) string {
	const classes = "01230120022455012623010202" // a..z
	var b []byte
	last := byte(0)
	for k := 0; k < len(s); k++ {
		c := s[k]
		var code byte
		switch {
		case c >= 'a' && c <= 'z':
			code = classes[c-'a']
		case c >= '0' && c <= '9':
			code = c
		default:
			continue
		}
		if code == '0' {
			last = 0
			continue
		}
		if code != last {
			b = append(b, code)
		}
		last = code
	}
	return string(b)
}

// Heard is what the book says of an address the person said.
type Heard struct {
	Said  string    // as given
	Known *Contact  // the book's entry it is (exactly, once normalised)
	Meant []Contact // not in the book, but close to these
}

// Check: each address against the book. confirmed: the addresses the person said yes to on her confirm card (her
// host adds them to the call on their yes; the model's own are taken away there).
func (g *G) Check(heard, confirmed []string) []Heard {
	book, _ := g.Book()
	yes := map[string]bool{}
	for _, c := range confirmed {
		yes[canon(c)] = true
	}
	out := make([]Heard, 0, len(heard))
	for _, h := range heard {
		a := normAddr(h)
		r := Heard{Said: a}
		if yes[canon(a)] {
			r.Known = &Contact{Address: a, Source: "the person's yes"}
			out = append(out, r)
			continue
		}
		type scored struct {
			c Contact
			d int
		}
		var meant []scored
		for _, c := range book {
			if canon(c.Address) == canon(a) {
				c := c
				r.Known = &c
				break
			}
			if d, ok := closeTo(a, c.Address); ok {
				meant = append(meant, scored{c, d})
			}
		}
		if r.Known == nil {
			sort.SliceStable(meant, func(x, y int) bool { return meant[x].d < meant[y].d })
			for k, m := range meant {
				if k == 3 {
					break
				}
				r.Meant = append(r.Meant, m.c)
			}
		}
		out = append(out, r)
	}
	return out
}

// Find: the book's entries whose name or address answers the words (every word of the query a name's word, or close
// to one; or an address close to it), the closest first.
func (g *G) Find(words string) ([]Contact, []string) {
	book, unread := g.Book()
	q := strings.ToLower(strings.TrimSpace(words))
	if q == "" {
		return nil, unread
	}
	type scored struct {
		c Contact
		d int
	}
	var hits []scored
	for _, c := range book {
		if strings.Contains(q, "@") || strings.Contains(q, " at ") {
			if canon(c.Address) == canon(q) {
				hits = append(hits, scored{c, 0})
			} else if d, ok := closeTo(q, c.Address); ok {
				hits = append(hits, scored{c, 1 + d})
			}
			continue
		}
		if d, ok := nameMatch(q, c); ok {
			hits = append(hits, scored{c, d})
		}
	}
	sort.SliceStable(hits, func(x, y int) bool { return hits[x].d < hits[y].d })
	out := make([]Contact, 0, len(hits))
	for k, h := range hits {
		if k == 10 {
			break
		}
		out = append(out, h.c)
	}
	return out, unread
}

// nameMatch: every word of q is one of the contact's name words (or its address's local part's), its start, or a
// letter off a word of five or more; the score: how many were not exact.
func nameMatch(q string, c Contact) (int, bool) {
	local, _ := splitAt(c.Address)
	names := strings.FieldsFunc(strings.ToLower(c.Name+" "+local), func(r rune) bool {
		return r == ' ' || r == '.' || r == '_' || r == '-' || r == ','
	})
	score := 0
	for _, w := range strings.Fields(q) {
		best := -1
		for _, n := range names {
			switch {
			case n == w:
				best = 0
			case best != 0 && len(w) >= 2 && strings.HasPrefix(n, w):
				best = 1
			case best < 0 && len(w) >= 5 && edits(w, n) <= 1:
				best = 2
			}
		}
		if best < 0 {
			return 0, false
		}
		score += best
	}
	return score, true
}

// spell: an address as she says it, letter by letter: "o w l s, at example dot org".
func spell(a string) string {
	local, domain := splitAt(a)
	var w []string
	for _, r := range local {
		switch r {
		case '.':
			w = append(w, "dot")
		case '_':
			w = append(w, "underscore")
		case '-':
			w = append(w, "dash")
		case '+':
			w = append(w, "plus")
		default:
			w = append(w, string(r))
		}
	}
	return strings.Join(w, " ") + ", at " + strings.ReplaceAll(domain, ".", " dot ")
}

// contactWords: an entry as she names it: "Ana Example, ana@example.org".
func contactWords(c Contact) string {
	if c.Name == "" {
		return c.Address
	}
	return c.Name + ", " + c.Address
}

// verdict: what the book says of the addresses heard, for a deed to people (an invitation, a share, a draft): the
// addresses to use (the book's own); or, when any is not known: ask, a question to put to the person now (no call is
// made), or hold, the addresses to spell back on her confirm card (askPerson). ask comes first: a "did you mean" is
// settled before a stranger's address is spelled.
func verdict(hs []Heard) (use []string, ask string, hold []string) {
	var asks []string
	for _, h := range hs {
		switch {
		case h.Known != nil:
			use = append(use, h.Known.Address)
		case len(h.Meant) > 0:
			var m []string
			for _, c := range h.Meant {
				m = append(m, contactWords(c))
			}
			asks = append(asks, strconv.Quote(h.Said)+" is not in the person's contacts. Did they mean "+strings.Join(m, ", or ")+"?")
		default:
			hold = append(hold, h.Said)
		}
	}
	if len(asks) > 0 {
		ask = strings.Join(asks, " ")
		if len(hold) > 0 {
			var s []string
			for _, a := range hold {
				s = append(s, a+" (spelled: "+spell(a)+")")
			}
			ask += " Not in their contacts either: " + strings.Join(s, "; ") + "."
		}
		ask += " Ask the person, then call again with the addresses they choose. Nothing was sent."
	}
	return use, ask, hold
}

// askPerson: the answer that has her host hold the call for the person's yes on her confirm card (nina-live
// app/askperson.go): what, the exact deed in words with each address spelled; confirm, the addresses their yes lets
// go. On a yes her host calls the tool again with confirmed: those addresses.
func askPerson(what string, addrs []string) string {
	var s []string
	for _, a := range addrs {
		s = append(s, a+" (spelled: "+spell(a)+")")
	}
	what += ": " + strings.Join(s, "; ") + ", an address not in the person's contacts"
	return `{"ask_person":` + string(obj("what", what, "confirm", strings.Join(addrs, ", "))) + `}`
}

// addressesOf: the addresses in a list said with commas or semicolons (spoken ones keep their spaces until normAddr).
func addressesOf(s string) []string {
	var out []string
	for _, x := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == '\n' }) {
		x = strings.TrimSpace(x)
		if strings.Count(x, "@") > 1 { // written ones with spaces between
			out = append(out, strings.Fields(x)...)
			continue
		}
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

// confirmedOf: the confirmed argument (her host's: "a@x, b@y", or a JSON array of them).
func confirmedOf(s string) []string {
	s = strings.Trim(strings.TrimSpace(s), "[]")
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.Trim(strings.TrimSpace(x), `"`); x != "" {
			out = append(out, x)
		}
	}
	return out
}
