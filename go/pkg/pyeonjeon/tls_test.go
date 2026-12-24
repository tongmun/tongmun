package pyeonjeon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// authority는 시험마다 새로 만드는 합성 사설 CA다.
type authority struct {
	t    *testing.T
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
}

func newAuthority(t *testing.T) *authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "synthetic-private-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &authority{t, cert, key, pool}
}

func (a *authority) issue(name string, usage x509.ExtKeyUsage, notAfter time.Time, sans ...string) *tls.Certificate {
	a.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		a.t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-2 * time.Hour), NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	for _, san := range sans {
		u, err := url.Parse(san)
		if err != nil {
			a.t.Fatal(err)
		}
		template.URIs = append(template.URIs, u)
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, &key.PublicKey, a.key)
	if err != nil {
		a.t.Fatal(err)
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func (a *authority) server() *tls.Certificate {
	return a.issue("synthetic-server", x509.ExtKeyUsageServerAuth, time.Now().Add(time.Hour))
}

func (a *authority) client() *tls.Certificate {
	return a.issue("synthetic-person", x509.ExtKeyUsageClientAuth, time.Now().Add(time.Hour))
}

// secureServer는 HTTP 계층까지 도착한 요청 수를 센다. 0이면 헤더도 도착하지 않았다.
func secureServer(t *testing.T, tc *tls.Config, h http.Handler) (addr string, requests *atomic.Int32) {
	t.Helper()
	requests = new(atomic.Int32)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		h.ServeHTTP(w, r)
	}))
	s.TLS = tc
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	t.Cleanup(s.Close)
	return s.Listener.Addr().String(), requests
}

func secureConfig(addr string, roots *x509.CertPool, cert *tls.Certificate) Config {
	cfg := testConfig("wss://" + addr + "/ws")
	cfg.RootCAs, cfg.ClientCertificate = roots, cert
	return cfg
}

func TestMutualTLS(t *testing.T) {
	ca := newAuthority(t)
	cert := ca.client()
	version := uint16(tls.VersionTLS13)
	t.Run(tls.VersionName(version), func(t *testing.T) {
		ws := handler(t, func(p *peer) { p.register(); p.untilClosed() })
		addr, requests := secureServer(t, &tls.Config{
			Certificates: []tls.Certificate{*ca.server()}, MinVersion: version, MaxVersion: version,
			ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.pool,
		}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(r.TLS.PeerCertificates) != 1 || !bytes.Equal(r.TLS.PeerCertificates[0].Raw, cert.Certificate[0]) {
				t.Error("설정한 클라이언트 인증서가 오지 않음")
			}
			if r.TLS.DidResume {
				t.Error("이전 TLS 세션을 이어 씀")
			}
			ws(w, r) // Authorization이 없는지는 handler가 확인한다
		}))
		for range 2 {
			c, err := Connect(testContext(t), secureConfig(addr, ca.pool, cert))
			if err != nil {
				t.Fatal(err)
			}
			within(t, "TLS 연결 닫기", func() { c.Close() })
		}
		if n := requests.Load(); n != 2 {
			t.Errorf("요청 수 = %d", n)
		}
	})
}

func TestNoRequestOnTLSFailure(t *testing.T) {
	ca, other := newAuthority(t), newAuthority(t)
	past := time.Now().Add(-time.Hour)
	mutual := func(server *tls.Certificate) *tls.Config {
		return &tls.Config{
			Certificates: []tls.Certificate{*server}, MinVersion: tls.VersionTLS12,
			ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.pool,
		}
	}
	limit := func(tc *tls.Config, min, max uint16) *tls.Config {
		tc.MinVersion, tc.MaxVersion = min, max
		return tc
	}
	optional := func(version uint16) *tls.Config {
		return limit(&tls.Config{Certificates: []tls.Certificate{*ca.server()}}, version, version)
	}
	for name, tt := range map[string]struct {
		server *tls.Config
		cert   *tls.Certificate
		host   string
		want   string
	}{
		"TLS 1.2 전용 서버":           {limit(mutual(ca.server()), tls.VersionTLS12, tls.VersionTLS12), ca.client(), "127.0.0.1", ""},
		"인증서를 요구하지 않는 서버 TLS 1.3": {optional(tls.VersionTLS13), ca.client(), "127.0.0.1", errNoClientAuth.Error()},
		"다른 CA의 클라이언트 TLS 1.3":    {mutual(ca.server()), other.client(), "127.0.0.1", ""},
		"만료된 클라이언트 인증서":           {mutual(ca.server()), ca.issue("synthetic-person", x509.ExtKeyUsageClientAuth, past), "127.0.0.1", ""},
		"다른 CA의 서버":               {mutual(other.server()), ca.client(), "127.0.0.1", "발급 기관을 신뢰하지 않음"},
		"만료된 서버 인증서":              {mutual(ca.issue("synthetic-server", x509.ExtKeyUsageServerAuth, past)), ca.client(), "127.0.0.1", "유효 기간"},
		"서버용이 아닌 인증서":             {mutual(ca.client()), ca.client(), "127.0.0.1", "검증하지 못함"},
		"다른 이름의 서버":               {mutual(ca.server()), ca.client(), "localhost", "이름이 주소와 다름"},
		"TLS 1.1까지만 지원하는 서버":      {limit(mutual(ca.server()), tls.VersionTLS10, tls.VersionTLS11), ca.client(), "127.0.0.1", ""},
	} {
		t.Run(name, func(t *testing.T) {
			addr, requests := secureServer(t, tt.server, http.NotFoundHandler())
			_, port, _ := net.SplitHostPort(addr)
			_, err := Connect(testContext(t), secureConfig(net.JoinHostPort(tt.host, port), ca.pool, tt.cert))
			noPrivate(t, err)
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, 원하는 문구 = %q", err, tt.want)
			}
			if requests.Load() != 0 {
				t.Error("HTTP 요청이 서버에 도착함")
			}
		})
	}
}

func TestClientCertificateRequiredBeforeDial(t *testing.T) {
	ca := newAuthority(t)
	cert := ca.client()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var dials atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			conn.Close()
		}
	}()
	defer ln.Close()
	addr := ln.Addr().String()
	plain := testConfig("ws://" + addr + "/ws")
	plain.ClientCertificate = cert
	upper := secureConfig(addr, ca.pool, nil)
	upper.URL = "WSS://" + addr + "/ws"
	for name, cfg := range map[string]Config{
		"wss에 인증서 없음": secureConfig(addr, ca.pool, nil),
		"대문자 WSS":     upper,
		"빈 인증서":       secureConfig(addr, ca.pool, &tls.Certificate{}),
		"개인 키 없음":     secureConfig(addr, ca.pool, &tls.Certificate{Certificate: cert.Certificate}),
		"인증서를 설정한 ws": plain,
	} {
		_, err := Connect(testContext(t), cfg)
		noPrivate(t, err)
		if !strings.Contains(err.Error(), "인증서") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if dials.Load() != 0 {
		t.Error("설정 오류인데 접속함")
	}
}

func TestNoDowngradeToPlain(t *testing.T) {
	var requests atomic.Int32
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.Start()
	defer s.Close()
	ca := newAuthority(t)
	_, err := Connect(testContext(t), secureConfig(s.Listener.Addr().String(), ca.pool, ca.client()))
	noPrivate(t, err)
	if requests.Load() != 0 {
		t.Error("wss 실패 뒤 평문으로 요청함")
	}
}

// 만료와 권한 철회는 서버가 판단해 연결을 끊는다. SDK는 끊긴 사실을 알린다.
func TestServerEndsSession(t *testing.T) {
	ca := newAuthority(t)
	for name, end := range map[string]func(*peer){
		"닫기 코드": func(p *peer) { p.ws.Close(websocket.StatusPolicyViolation, "synthetic-person "+testToken) },
		"소켓 단절": func(p *peer) { p.ws.CloseNow() },
	} {
		t.Run(name, func(t *testing.T) {
			addr, _ := secureServer(t, &tls.Config{
				Certificates: []tls.Certificate{*ca.server()}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.pool,
			}, handler(t, func(p *peer) { p.register(); p.expect("publish"); end(p) }))
			c, err := Connect(testContext(t), secureConfig(addr, ca.pool, ca.client()))
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			waiting := make(chan error, 2)
			go func() { _, err := c.Receive(testContext(t)); waiting <- err }()
			go func() { waiting <- c.Publish(testContext(t), outgoing("e1")) }()
			within(t, "단절 보고", func() {
				for range 2 {
					err := <-waiting
					noPrivate(t, err)
					if !errors.Is(err, errClosed) || (name == "닫기 코드" && !strings.Contains(err.Error(), "1008")) {
						t.Errorf("err = %v", err)
					}
				}
			})
			if err := c.Publish(testContext(t), outgoing("e2")); !errors.Is(err, errClosed) {
				t.Errorf("끊긴 뒤 Publish = %v", err)
			}
		})
	}
}

func TestDialErrorHidesDetails(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	_, err = Connect(testContext(t), testConfig("ws://"+addr+"/ws"))
	noPrivate(t, err)
	if !strings.Contains(err.Error(), "refused") {
		t.Errorf("err = %v", err)
	}
	noPrivate(t, dialError(context.Background(), nil, &net.OpError{
		Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "synthetic-person.invalid", Server: "127.0.0.1:53"},
	}))
}

// TLS를 푼 HTTP 요청의 원문에서 토큰과 Authorization을 찾는다.
func TestSecureRequestHasNoAuthorization(t *testing.T) {
	ca := newAuthority(t)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{*ca.server()}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.pool,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	raw := make(chan string, 1)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			var request []byte
			for buf := make([]byte, 4096); !bytes.Contains(request, []byte("\r\n\r\n")); {
				n, err := conn.Read(buf)
				request = append(request, buf[:n]...)
				if err != nil {
					break
				}
			}
			raw <- string(request)
			io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
			conn.Close()
		}
	}()
	for name, token := range map[string]string{
		"없음": "", "올바른 토큰": testToken, "헤더에 넣을 수 없는 토큰": testToken + "\r\nX-Evil: 1",
	} {
		for _, scheme := range []string{"wss", "WSS"} {
			cfg := secureConfig(ln.Addr().String(), ca.pool, ca.client())
			cfg.URL = scheme + strings.TrimPrefix(cfg.URL, "wss")
			cfg.Token = token
			_, err := Connect(testContext(t), cfg)
			noPrivate(t, err)
			if !strings.Contains(err.Error(), "HTTP 403") {
				t.Fatalf("%s, %s: 요청이 서버에 닿지 않음: %v", scheme, name, err)
			}
			request := <-raw
			if !strings.HasPrefix(request, "GET /ws HTTP/1.1\r\n") {
				t.Errorf("%s, %s: 요청 = %q", scheme, name, request)
			}
			if strings.Contains(strings.ToLower(request), "authorization") || strings.Contains(request, testToken) {
				t.Errorf("%s, %s: 요청에 토큰이나 Authorization이 있음", scheme, name)
			}
		}
	}
}

// 합성 서버가 URI SAN을 승인 목록과 대조한다. 실제 SAN의 꼴은 편전 서버가 정한다.
func TestServerApprovesBySAN(t *testing.T) {
	const approved = "urn:synthetic:instance:a"
	ca := newAuthority(t)
	issue := func(sans ...string) *tls.Certificate {
		return ca.issue("synthetic-person", x509.ExtKeyUsageClientAuth, time.Now().Add(time.Hour), sans...)
	}
	seen := make(chan []byte, 2)
	ws := handler(t, func(p *peer) {
		p.register()
		for f := p.read(); f != nil; f = p.read() {
			p.send(accepted(f["id"].(string)))
		}
	})
	addr, _ := secureServer(t, &tls.Config{
		Certificates: []tls.Certificate{*ca.server()}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.pool,
	}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cert := r.TLS.PeerCertificates[0]
		if len(cert.URIs) != 1 || cert.URIs[0].String() != approved {
			http.Error(w, "synthetic-person", http.StatusForbidden)
			return
		}
		seen <- cert.Raw
		ws(w, r)
	}))
	for _, cert := range []*tls.Certificate{issue(), issue("urn:synthetic:instance:b"), issue(approved, "urn:synthetic:instance:b")} {
		_, err := Connect(testContext(t), secureConfig(addr, ca.pool, cert))
		noPrivate(t, err)
		if !strings.Contains(err.Error(), "HTTP 403") {
			t.Errorf("승인되지 않은 SAN: %v", err)
		}
	}

	// 인증서 교체만으로 열린 연결의 신원이 바뀌지 않는다. 한 인스턴스가
	// 동시에 두 연결을 갖지 않도록 먼저 닫고 새 TLS 연결을 연다.
	cfg := secureConfig(addr, ca.pool, issue(approved))
	cfg.Token = ""
	old, err := Connect(testContext(t), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if !bytes.Equal(<-seen, cfg.ClientCertificate.Certificate[0]) {
		t.Error("처음 설정한 인증서를 쓰지 않음")
	}
	before := cfg.ClientCertificate
	cfg.ClientCertificate = issue(approved)
	if err := old.Publish(testContext(t), outgoing("e1")); err != nil {
		t.Errorf("기존 연결 = %v", err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if err := old.Publish(testContext(t), outgoing("e2")); err == nil {
		t.Fatal("교체 전 연결이 닫히지 않음")
	}
	renewed, err := Connect(testContext(t), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer renewed.Close()
	if got := <-seen; !bytes.Equal(got, cfg.ClientCertificate.Certificate[0]) || bytes.Equal(got, before.Certificate[0]) {
		t.Error("다시 접속할 때 새 인증서를 쓰지 않음")
	}
	if err := renewed.Publish(testContext(t), outgoing("e2")); err != nil {
		t.Errorf("갱신한 연결 = %v", err)
	}
}

// 토큰이 없는 wss에서도 거절 코드를 읽을 수 있어야 한다.
func TestSecureRejectionCode(t *testing.T) {
	ca := newAuthority(t)
	addr, _ := secureServer(t, &tls.Config{
		Certificates: []tls.Certificate{*ca.server()}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: ca.pool,
	}, handler(t, func(p *peer) {
		p.expect("register")
		p.send(`{"type":"error","version":1,"code":"synthetic_denied"}`)
		p.untilClosed()
	}))
	cfg := secureConfig(addr, ca.pool, ca.client())
	cfg.Token = ""
	_, err := Connect(testContext(t), cfg)
	var rejected *rejectedError
	if !errors.As(err, &rejected) || rejected.Code != "synthetic_denied" {
		t.Errorf("err = %v", err)
	}
}
