package mailbox_test

import (
	"net"
	"net/url"
	"strings"
	"testing"

	"wakilmesh/internal/mailbox"
	"wakilmesh/internal/protocol"
)

// FuzzCheckBaseURL: a configured relay URL must never panic the
// check, and anything accepted must keep the bearer token on TLS —
// plaintext http only to loopback — with no trailing slash, so
// path joining cannot be steered by the configured value.
func FuzzCheckBaseURL(f *testing.F) {
	f.Add("https://wakilmesh.example.com")
	f.Add("https://wakilmesh.example.com/")
	f.Add("http://localhost:8787")
	f.Add("http://127.0.0.1:8787")
	f.Add("http://evil.example.com")
	f.Add("ftp://example.com")
	f.Add("")
	f.Add("https://")
	f.Fuzz(func(t *testing.T, base string) {
		got, err := mailbox.CheckBaseURL(base)
		if err != nil {
			return
		}
		if strings.HasSuffix(got, "/") {
			t.Fatalf("accepted URL keeps trailing slash: %q", got)
		}
		u, perr := url.Parse(got)
		if perr != nil || u.Host == "" {
			t.Fatalf("accepted unparseable/hostless URL %q (%v)", got, perr)
		}
		switch u.Scheme {
		case "https":
		case "http":
			host := u.Hostname()
			ip := net.ParseIP(host)
			if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
				t.Fatalf("accepted plaintext http to non-loopback %q", got)
			}
		default:
			t.Fatalf("accepted scheme %q in %q", u.Scheme, got)
		}
	})
}

// FuzzValidShapes: message IDs and member names accepted by the
// mailbox shape checks must fit the relay's bounds (length, no
// separators that could break path or header framing).
func FuzzValidShapes(f *testing.F) {
	f.Add("msg-1")
	f.Add("alice")
	f.Add("../etc/passwd")
	f.Add("a/b")
	f.Add("")
	f.Add(strings.Repeat("a", 200))
	f.Fuzz(func(t *testing.T, s string) {
		if mailbox.ValidMessageID(s) {
			if len(s) == 0 || len(s) > 128 || strings.ContainsAny(s, "/\\ \t\r\n\x00") {
				t.Fatalf("accepted message id %q breaks shape bounds", s)
			}
		}
		if protocol.ValidMemberName(s) {
			if len(s) == 0 || len(s) > 64 || strings.ContainsAny(s, "/\\ \t\r\n\x00") {
				t.Fatalf("accepted member name %q breaks shape bounds", s)
			}
		}
	})
}
