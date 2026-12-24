package broker

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestWSAuthBoundary(t *testing.T) {
	for _, source := range []string{"127.0.0.1:50", "[::1]:50", "192.0.2.1:50", ""} {
		for _, extra := range []string{"", " extra", "\t", "duplicate"} {
			r := &http.Request{RemoteAddr: source, Header: make(http.Header)}
			r.Header.Set("X-Forwarded-For", "127.0.0.1")
			r.Header.Set("Authorization", "Bearer "+strings.Repeat("x", 64)+extra)
			if extra == "duplicate" {
				r.Header.Add("Authorization", "Bearer "+strings.Repeat("x", 64))
			}
			_, ok := credentials(r)
			want := (source == "127.0.0.1:50" || source == "[::1]:50") && extra == ""
			if ok != want {
				t.Fatal(source, extra)
			}
		}
	}
}
func TestTLSIdentity(t *testing.T) {
	u, _ := url.Parse("spiffe://pyeonjeon.test/pyeonjeon/office-a")
	cert := &x509.Certificate{URIs: []*url.URL{u}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, NotAfter: time.Now().Add(time.Hour)}
	r := &http.Request{Header: make(http.Header), TLS: &tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}}
	assert := func(want bool) {
		t.Helper()
		a, ok := credentials(r)
		if ok != want || (want && a.uri != u.String()) {
			t.Fatal("unexpected credential result")
		}
	}
	assert(false)
	r.TLS.VerifiedChains = [][]*x509.Certificate{{cert}}
	assert(true)
	r.Header.Set("Authorization", "Bearer "+strings.Repeat("x", 64))
	assert(false)
	r.Header.Del("Authorization")
	cert.URIs = nil
	assert(false)
	cert.URIs = []*url.URL{u, u}
	assert(false)
	cert.URIs = []*url.URL{u}
	cert.ExtKeyUsage = nil
	assert(false)
}
