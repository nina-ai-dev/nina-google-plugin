//go:build wasip1

// nina-google-module: the google-services plugin as a WASM module on Nina's contract (nina-live wasmplug/ABI.md),
// loaded into her own process (TinyGo: tinygo build -target=wasip1 -buildmode=c-shared). This file is the edge: her
// facilities (imports, module "nina") as the plugin's Host, and its exports over buffers made once. The plugin itself
// is package gmod.
package main

import (
	"errors"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"github.com/nina-ai-dev/nina-google-plugin/gmod"
)

func main() {} // a reactor: Nina calls its exports

var (
	in  [256 << 10]byte // Nina writes a request here (nina_in)
	out [4 << 20]byte   // an answer (a Gmail thread can be long)
	why [4 << 10]byte   // a facility's reason
	g   *gmod.G
)

func ptr(b []byte) uint32 {
	if cap(b) == 0 {
		return 0
	}
	return uint32(uintptr(unsafe.Pointer(unsafe.SliceData(b[:1]))))
}

func sptr(s string) uint32 {
	if len(s) == 0 {
		return 0
	}
	return uint32(uintptr(unsafe.Pointer(unsafe.StringData(s))))
}

func answer(b []byte) uint64 { return uint64(ptr(out[:]))<<32 | uint64(copy(out[:], b)) }

func fail(reason string) uint64 {
	return 1<<63 | uint64(ptr(out[:]))<<32 | uint64(copy(out[:], reason))
}

//go:wasmexport nina_in
func ninaIn(n uint32) uint32 {
	if int(n) > len(in) {
		return 0
	}
	return ptr(in[:])
}

//go:wasmexport nina_start
func ninaStart() uint64 {
	g = gmod.New(host{})
	if err := g.Start(); err != nil {
		return fail(err.Error())
	}
	return answer(nil)
}

//go:wasmexport nina_tick
func ninaTick(now int64) { g.Tick(time.UnixMilli(now)) }

//go:wasmexport nina_tool
func ninaTool(nlen, alen uint32) uint64 {
	s, err := g.Tool(string(in[:nlen]), in[nlen:nlen+alen])
	if err != nil {
		return fail(err.Error())
	}
	if len(s) > len(out) {
		return fail("its answer is larger than its buffer")
	}
	return answer(unsafe.Slice(unsafe.StringData(s), len(s)))
}

//go:wasmexport nina_ui
func ninaUI(n uint32) uint64 { // no card of its own here: its cards are Nina's (web/cards.json), its sign-in binding/'s
	return answer([]byte("404\nno card endpoint"))
}

// Nina's facilities.

//go:wasmimport nina http
func hostHTTP(reqP, reqN, outP, outCap uint32) int64

//go:wasmimport nina json
func hostJSON(docP, docN, pathP, pathN, outP, outCap uint32) int32

//go:wasmimport nina mcp
func hostMCP(reqP, reqN, outP, outCap uint32) int32

//go:wasmimport nina data_get
func hostDataGet(nameP, nameN, outP, outCap uint32) int32

//go:wasmimport nina token
func hostToken(specP, specN, outP, outCap uint32) int32

//go:wasmimport nina http_relay
func hostRelay(fromP, fromN, toP, toN, outP, outCap uint32) int64

//go:wasmimport nina clock
func hostClock(outP, outCap uint32) int32

//go:wasmimport nina tell
func hostTell(actP, actN, argP, argN, outP, outCap uint32) int32

//go:wasmimport nina log
func hostLog(p, n uint32)

type host struct{}

func n32(b []byte) uint32 { return uint32(len(b)) }

// result is a facility's length, or its reason (in the buffer it wrote into) as an error.
func result(n int32, buf []byte) (int, error) {
	if n < 0 {
		return 0, errors.New(string(buf[:min(int(-n), len(buf))]))
	}
	return int(n), nil
}

func (host) HTTP(req, o []byte) (int, int, error) {
	r := hostHTTP(ptr(req), n32(req), ptr(o), n32(o))
	runtime.KeepAlive(req)
	if r < 0 {
		_, err := result(int32(r), o)
		return 0, 0, err
	}
	return int(r >> 32), int(uint32(r)), nil
}

func (host) JSON(doc []byte, path string, o []byte) (int, error) {
	n := hostJSON(ptr(doc), n32(doc), sptr(path), uint32(len(path)), ptr(o), n32(o))
	runtime.KeepAlive(doc)
	runtime.KeepAlive(path)
	return result(n, o)
}

func (host) MCP(req, o []byte) (int, error) {
	n := hostMCP(ptr(req), n32(req), ptr(o), n32(o))
	runtime.KeepAlive(req)
	return result(n, o)
}

func (host) DataGet(name string, o []byte) (int, error) {
	n := hostDataGet(sptr(name), uint32(len(name)), ptr(o), n32(o))
	runtime.KeepAlive(name)
	return result(n, o)
}

func (host) Token(spec string, o []byte) (int, error) {
	n := hostToken(sptr(spec), uint32(len(spec)), ptr(o), n32(o))
	runtime.KeepAlive(spec)
	return result(n, o)
}

func (host) Relay(from, to, o []byte) (int, int, error) {
	r := hostRelay(ptr(from), n32(from), ptr(to), n32(to), ptr(o), n32(o))
	runtime.KeepAlive(from)
	runtime.KeepAlive(to)
	if r < 0 {
		_, err := result(int32(r), o)
		return 0, 0, err
	}
	return int(r >> 32), int(uint32(r)), nil
}

func (host) Clock(o []byte) (int, error) { return result(hostClock(ptr(o), n32(o)), o) }

func (host) Tell(action string, arg []byte) error {
	_, err := result(hostTell(sptr(action), uint32(len(action)), ptr(arg), n32(arg), ptr(why[:]), n32(why[:])), why[:])
	runtime.KeepAlive(arg)
	return err
}

func (host) Log(line string) { hostLog(sptr(line), uint32(len(line))); runtime.KeepAlive(line) }

func (host) Env(key string) string { v, _ := syscall.Getenv(key); return v }
