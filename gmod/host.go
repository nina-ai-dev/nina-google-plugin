// Package gmod is the google-services plugin as a WASM module in Nina's process (nina-live wasmplug/ABI.md): the
// person's Calendar, Tasks and Gmail through Google's own MCP servers, Workspace search, YouTube for her screen and the
// Photos picker for her albums, with the same tools and answers as its process had (cmd/nina-google). Nina carries
// the frameworks: HTTP with TLS, JSON, her MCP client, its files, a photo's relay, her clock. It keeps to what TinyGo
// builds small: no encoding/json, fmt, net/http or net/url here.
package gmod

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// Host is Nina's facilities as the module uses them (the wasm imports; tests: a fake).
type Host interface {
	HTTP(req, out []byte) (status, n int, err error)
	JSON(doc []byte, path string, out []byte) (int, error)
	MCP(req, out []byte) (int, error)
	DataGet(name string, out []byte) (int, error)
	Token(spec string, out []byte) (int, error) // an access token of a sign-in Nina holds ("google", "google renew"; "google project": its quota project, 0 bytes none)
	Relay(from, to, out []byte) (status, n int, err error)
	Tell(action string, arg []byte) error
	Clock(out []byte) (int, error)
	Log(line string)
	Env(key string) string
}

// buffers made once: an answer (a Gmail thread can be long), a value read from one
var (
	ansBuf [4 << 20]byte
	valBuf [1 << 20]byte
)

// doc is a JSON document as Nina reads it (her json facility, by path).
type doc struct {
	h Host
	b []byte
}

// s: the value at path (a string unquoted, anything else its JSON; "" missing).
func (d doc) s(path string) string {
	n, err := d.h.JSON(d.b, path, valBuf[:])
	if err != nil {
		return ""
	}
	return string(valBuf[:n])
}

// n: how many members the array or object at path has (0: none, or missing).
func (d doc) n(path string) int {
	v, _ := strconv.Atoi(d.s(path + "#"))
	return v
}

func (d doc) has(path string) bool {
	_, err := d.h.JSON(d.b, path, valBuf[:])
	return err == nil
}

// i: path, its index: "events.3".
func i(path string, k int) string { return path + "." + strconv.Itoa(k) }

// q appends s as a JSON string.
func q(b []byte, s string) []byte {
	b = append(b, '"')
	for k := 0; k < len(s); k++ {
		c := s[k]
		switch {
		case c == '"' || c == '\\':
			b = append(b, '\\', c)
		case c == '\n':
			b = append(b, '\\', 'n')
		case c == '\r':
			b = append(b, '\\', 'r')
		case c == '\t':
			b = append(b, '\\', 't')
		case c < 0x20:
			const hex = "0123456789abcdef"
			b = append(b, '\\', 'u', '0', '0', hex[c>>4], hex[c&15])
		default:
			b = append(b, c)
		}
	}
	return append(b, '"')
}

// obj builds a JSON object of strings (and raw values: a key ending in "=" takes its value as JSON), "" left out.
func obj(kv ...string) []byte {
	b := []byte{'{'}
	for k := 0; k+1 < len(kv); k += 2 {
		key, v := kv[k], kv[k+1]
		raw := strings.HasSuffix(key, "=")
		if v == "" {
			continue
		}
		if len(b) > 1 {
			b = append(b, ',')
		}
		b = append(q(b, strings.TrimSuffix(key, "=")), ':')
		if raw {
			b = append(b, v...)
		} else {
			b = q(b, v)
		}
	}
	return append(b, '}')
}

// strs: a JSON array of strings.
func strs(l []string) string {
	b := []byte{'['}
	for k, s := range l {
		if k > 0 {
			b = append(b, ',')
		}
		b = q(b, s)
	}
	return string(append(b, ']'))
}

// esc: a URL query value escaped.
func esc(s string) string {
	const hex = "0123456789ABCDEF"
	b := make([]byte, 0, len(s)+8)
	for k := 0; k < len(s); k++ {
		c := s[k]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' {
			b = append(b, c)
		} else {
			b = append(b, '%', hex[c>>4], hex[c&15])
		}
	}
	return string(b)
}

// clock: her local time now (a FixedZone at her offset) and its zone's name.
func (g *G) clock() (time.Time, string) {
	n, err := g.H.Clock(valBuf[:])
	if err == nil {
		at, zone, _ := strings.Cut(string(valBuf[:n]), " ")
		if t, err := time.Parse(time.RFC3339, at); err == nil {
			return t, zone
		}
	}
	return time.Now(), ""
}

// get: an HTTP request, its answer (a copy) and status. head: "METHOD URL", then header lines.
func (g *G) get(head []string, body []byte) (int, []byte, error) {
	req := []byte(strings.Join(head, "\n"))
	req = append(append(req, '\n', '\n'), body...)
	status, n, err := g.H.HTTP(req, ansBuf[:])
	if err != nil {
		return 0, nil, err
	}
	return status, append([]byte(nil), ansBuf[:n]...), nil
}

// apiErr: a Google API's error answer in its words.
func (g *G) apiErr(what string, status int, b []byte) error {
	m := doc{g.H, b}.s("error.message")
	if m == "" {
		m = doc{g.H, b}.s("error_description")
	}
	return errors.New("google: " + what + ": " + strconv.Itoa(status) + " " + m)
}
