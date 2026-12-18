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
// the person's to choose among the entries it could be (choose: a card on her screens; on a host without one, asked
// as "did you mean"), and nothing is sent until they do; one the book does not know is
// refused, whatever anyone says: "If the address is not in her address book, she doesn't send it" (the user,
// 2026-12-13). The person adds it to their Google contacts first.
//
// The book: the person's Google contacts and "other contacts" (People API: people they mailed or who mailed them),
// and the people they sent mail to (Gmail). Read again after bookFresh; a source that cannot be read is said, and
// the others still count.
//
// Her People card lists only the person's favourites (the user, 2026-12-14: "if contacts from the calendar we display
// only favorites, and mark them like favorite contacts"; the whole book, other contacts and everyone ever mailed,
// filled it with addresses): the contacts they starred in Google Contacts (People API: a membership of
// contactGroups/starred). A name searched for, and every address checked before a deed, still use the whole book.

// Contact is one of the person's people, as the book has them; Favourite: starred in their Google contacts.
type Contact struct {
	Name, Address, Source string
	Favourite             bool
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
	seen := map[string]int{} // an address's entry in out, by its mailbox
	add := func(name, address, source string, favourite bool) {
		a := normAddr(address)
		if !isAddr(a) {
			return
		}
		if k, ok := seen[canon(a)]; ok {
			out[k].Favourite = out[k].Favourite || favourite // one starred contact of two with that address
			return
		}
		seen[canon(a)] = len(out)
		out = append(out, Contact{Name: strings.TrimSpace(name), Address: a, Source: source, Favourite: favourite})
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
				starred := false // in the group Google Contacts calls Favorites (only a contact's own: other contacts have none)
				for m := 0; m < r.n(p+".memberships"); m++ {
					g := i(p+".memberships", m) + ".contactGroupMembership"
					starred = starred || r.s(g+".contactGroupResourceName") == "contactGroups/starred" || r.s(g+".contactGroupId") == "starred"
				}
				for e := 0; e < r.n(p+".emailAddresses"); e++ {
					add(name, r.s(i(p+".emailAddresses", e)+".value"), source, starred)
				}
			}
			if token = r.s("nextPageToken"); token == "" {
				return
			}
		}
	}
	people("contacts", "/people/me/connections?personFields=names,emailAddresses,memberships", "connections")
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
					add(name, addr, "sent mail", false)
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

// Check: each address against the book.
func (g *G) Check(heard []string) []Heard {
	book, _ := g.Book()
	out := make([]Heard, 0, len(heard))
	for _, h := range heard {
		a := normAddr(h)
		r := Heard{Said: a}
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

// contactWords: an entry as she names it: "Ana Example, ana@example.org".
func contactWords(c Contact) string {
	if c.Name == "" {
		return c.Address
	}
	return c.Name + ", " + c.Address
}

// verdict: what the book says of the addresses heard, for a deed to people (an invitation, a share, a draft): the
// addresses to use (the book's own), or no: why nothing is done, said to the person. One close to an entry is asked
// as "did you mean" (on their yes she calls again with the book's address); one the book does not know is refused,
// and no yes lets it go.
func verdict(hs []Heard) (use []string, no string) {
	var asks, unknown []string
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
			unknown = append(unknown, h.Said)
		}
	}
	var say []string
	if len(asks) > 0 {
		say = append(say, strings.Join(asks, " ")+" Ask the person; on their yes call again with the contact's address.")
	}
	if len(unknown) > 0 {
		say = append(say, strings.Join(unknown, ", ")+" isn't in your contacts, so I won't send to it. Add them to your Google contacts first.")
	}
	if len(say) > 0 {
		return nil, strings.Join(say, " ") + " Nothing was sent."
	}
	return use, ""
}

// choose: an address close to contacts, with no address the book does not know among them, as the person's choice
// (nina-live core/which.go: a card on her screens; the user, 2026-12-13): each contact it could be an option, whose
// args are the call's address list (arg) with that address put in. Her host calls the tool again with the one chosen;
// one still close after it is the next card. False: nothing to choose (all known, or one unknown: refused in words).
func choose(hs []Heard, arg, what string) (string, bool) {
	at := -1
	for i, h := range hs {
		if h.Known == nil && len(h.Meant) == 0 {
			return "", false // not in the book: refused, never offered
		}
		if at < 0 && h.Known == nil {
			at = i
		}
	}
	if at < 0 {
		return "", false
	}
	var opts []string // each option's JSON, by the module's own builder (no encoding/json in the module: go.yml)
	for _, c := range hs[at].Meant {
		list := make([]string, len(hs))
		for i, h := range hs {
			switch {
			case i == at:
				list[i] = c.Address
			case h.Known != nil:
				list[i] = h.Known.Address
			default:
				list[i] = h.Said
			}
		}
		opts = append(opts, string(obj("id", optionID(c.Address), "label", or(c.Name, c.Address), "detail", c.Address,
			"args=", string(obj(arg, strings.Join(list, ", "))))))
	}
	b := obj("choose=", string(obj("options=", "["+strings.Join(opts, ",")+"]",
		"what", what+": "+strconv.Quote(hs[at].Said)+" is not in the person's contacts; which of them did they mean")))
	return string(b), true
}

// optionID: an option's id, FNV-1a of its address (crypto would link os into the module).
func optionID(address string) string {
	const hexd = "0123456789abcdef"
	h := uint32(2166136261)
	for _, x := range []byte(canon(address)) {
		h = (h ^ uint32(x)) * 16777619
	}
	id := []byte("g-")
	for k := 28; k >= 0; k -= 4 {
		id = append(id, hexd[h>>uint(k)&15])
	}
	return string(id)
}

// pick: a name where an address goes (a mail, an invitation, a share to Erin) is the person's to choose among that
// contact's addresses, never hers (nina-narratives ontology/behavior/reach; nina-live core/pick.go): a choose answer
// that says pick {channel: by_mail, subject: person}, each option the list (arg) with one of the addresses the book
// has for the name in its place. Her host asks her rules: several, a card; one, taken without asking; none, she says
// so. False: every one said is an address (the book's check goes on).
func (g *G) pick(said []string, arg, what string) (string, bool) {
	at := -1
	for i, e := range said {
		if !isAddr(normAddr(e)) && !addressLike(e) {
			at = i
			break
		}
	}
	if at < 0 {
		return "", false
	}
	cs, _ := g.Find(said[at])
	var opts []string
	for _, c := range cs {
		list := append([]string(nil), said...)
		list[at] = c.Address
		opts = append(opts, string(obj("id", optionID(c.Address), "label", or(c.Name, c.Address), "detail", c.Address,
			"args=", string(obj(arg, strings.Join(list, ", "))))))
	}
	b := obj("choose=", string(obj("pick=", string(obj("channel", "by_mail", "subject", "person")),
		"options=", "["+strings.Join(opts, ",")+"]", "what", what+": which address of "+said[at])))
	return string(b), true
}

// addressLike: words that are an address as heard ("@", or " at " spoken).
func addressLike(w string) bool {
	w = strings.ToLower(w)
	return strings.Contains(w, "@") || strings.Contains(w, " at ")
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

// contactID: a contact's id in her contacts facility (nina-live app/contacts.go): "g-" and ten hex digits of its
// address, as the book compares addresses (no address in it).
func contactID(c Contact) string {
	h := uint64(14695981039346656037) // FNV-1a
	for _, b := range []byte(canon(c.Address)) {
		h ^= uint64(b)
		h *= 1099511628211
	}
	const hex = "0123456789abcdef"
	out := []byte("g-")
	for k := 0; k < 10; k++ {
		out = append(out, hex[(h>>(60-4*uint(k)))&15])
	}
	return string(out)
}

// Entries: the book's entries the words answer (Find's, the whole book's), or with no words the person's favourites
// by name (at most 500): her People card's list (the user, 2026-12-14).
func (g *G) Entries(words string) ([]Contact, []string) {
	if strings.TrimSpace(words) != "" {
		return g.Find(words)
	}
	book, unread := g.Book()
	var out []Contact
	for _, c := range book {
		if c.Favourite {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(x, y int) bool {
		a, b := strings.ToLower(firstOr(out[x].Name, out[x].Address)), strings.ToLower(firstOr(out[y].Name, out[y].Address))
		return a < b
	})
	if len(out) > 500 {
		out = out[:500]
	}
	return out, unread
}

// Entry: the book's entry by its id (contactID).
func (g *G) Entry(id string) (Contact, bool) {
	book, _ := g.Book()
	for _, c := range book {
		if contactID(c) == id {
			return c, true
		}
	}
	return Contact{}, false
}

// entryJSON: an entry as her contacts facility reads it ("favourite": true, a starred contact's).
func entryJSON(c Contact) string {
	fav := ""
	if c.Favourite {
		fav = "true"
	}
	return string(obj("id", contactID(c), "name", c.Name, "mail", c.Address, "source", c.Source, "favourite=", fav))
}

func firstOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
