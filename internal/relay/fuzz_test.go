package relay

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

// FuzzDecodeJSONBody: untrusted relay request bodies must never
// panic, oversize bodies must be refused before parsing, and a
// body accepted into a typed shape must respect that shape —
// the send path's id/to/body fields are member-controlled.
func FuzzDecodeJSONBody(f *testing.F) {
	f.Add([]byte(`{"id":"m1","to":"alice","body":"hello"}`))
	f.Add([]byte(`{"id":1,"to":true,"body":null}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`[]`))
	f.Add([]byte("garbage"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		var shape struct {
			ID   string `json:"id"`
			To   string `json:"to"`
			Body string `json:"body"`
		}
		req := &http.Request{Body: &readCloser{Reader: bytes.NewReader(raw)}}
		ok := decodeJSONBody(req, &shape)
		if len(raw) > maxRequestBytes && ok {
			t.Fatalf("accepted %d-byte body over cap %d", len(raw), maxRequestBytes)
		}
		if ok && len(shape.Body) > maxRequestBytes {
			t.Fatalf("decoded body field over cap: %d", len(shape.Body))
		}
	})
}

type readCloser struct{ *bytes.Reader }

func (r *readCloser) Close() error { return nil }

// FuzzClientIPMarker: the auth-log marker derived from an
// untrusted remote address / proxy header must never panic and
// must never contain the raw address — only the fixed
// "ip:<32 hex>" shape or empty.
func FuzzClientIPMarker(f *testing.F) {
	f.Add("203.0.113.7:1234", "")
	f.Add("[2001:db8::1]:443", "198.51.100.9")
	f.Add("garbage", "also garbage")
	f.Add("", "")
	f.Fuzz(func(t *testing.T, remoteAddr, realIP string) {
		s := &Server{opts: Options{TrustProxyHeaders: true}}
		req := &http.Request{
			RemoteAddr: remoteAddr,
			Header:     http.Header{"X-Real-Ip": []string{realIP}},
		}
		marker := s.clientIPMarker(req)
		if marker == "" {
			return
		}
		if !strings.HasPrefix(marker, "ip:") || len(marker) != len("ip:")+32 {
			t.Fatalf("marker %q breaks ip:<32hex> shape", marker)
		}
		for _, r := range marker[3:] {
			if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
				t.Fatalf("marker %q contains non-hex %q", marker, r)
			}
		}
		// Only a full-length address could meaningfully "leak";
		// short strings occur inside hex by chance.
		if len(remoteAddr) >= 7 && strings.Contains(marker, remoteAddr) {
			t.Fatalf("marker leaks raw address %q", remoteAddr)
		}
	})
}
