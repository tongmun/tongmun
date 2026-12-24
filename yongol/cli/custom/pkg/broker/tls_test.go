package broker

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
)

// authority는 시험용 CA다.
type authority struct {
	t    *testing.T
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newAuthority(t *testing.T) authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	a := authority{t: t, key: key}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	raw, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	a.cert, _ = x509.ParseCertificate(raw)
	return a
}

func (a authority) issue(change func(*x509.Certificate)) tls.Certificate {
	a.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		a.t.Fatal(err)
	}
	c := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	change(c)
	raw, err := x509.CreateCertificate(rand.Reader, c, a.cert, &key.PublicKey, a.key)
	if err != nil {
		a.t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(raw)
	return tls.Certificate{Certificate: [][]byte{raw}, PrivateKey: key, Leaf: leaf}
}

func identities(raw ...string) func(*x509.Certificate) {
	return func(c *x509.Certificate) {
		for _, s := range raw {
			u, _ := url.Parse(s)
			c.URIs = append(c.URIs, u)
		}
	}
}

func (a authority) pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(a.cert)
	return p
}

// secured는 wss와 https 두 문을 여는 서버의 주소와 환경이다.
type secured struct {
	ca                       authority
	url, https, httpsAt, dir string
	env                      []string
}

func secure(t *testing.T) secured {
	t.Helper()
	ca, dir := newAuthority(t), t.TempDir()
	server := ca.issue(func(c *x509.Certificate) {
		c.ExtKeyUsage, c.IPAddresses = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, []net.IP{net.IPv4(127, 0, 0, 1)}
	})
	key, err := x509.MarshalPKCS8PrivateKey(server.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, kind string, der []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	p := port(t)
	return secured{
		ca: ca, dir: dir, url: fmt.Sprintf("wss://127.0.0.1:%d/ws", port(t)), httpsAt: fmt.Sprintf("127.0.0.1:%d", p), https: fmt.Sprintf("https://127.0.0.1:%d", p),
		env: []string{
			"TONGMUN_TLS_CERT=" + write("server.pem", "CERTIFICATE", server.Certificate[0]), "TONGMUN_TLS_KEY=" + write("server.key", "PRIVATE KEY", key),
			"TONGMUN_CLIENT_CA=" + write("ca.pem", "CERTIFICATE", ca.cert.Raw), fmt.Sprintf("BACKEND_HTTP_PORT=%d", p),
		},
	}
}

func (s secured) start(t *testing.T, db *pgxpool.Pool) *process {
	t.Helper()
	p := spawn(t, db, s.url, append(signIn("e"), s.env...)...)
	return p.ready(p.addr).ready(s.httpsAt)
}

func (s secured) with(c ...tls.Certificate) *tls.Config {
	return &tls.Config{RootCAs: s.ca.pool(), Certificates: c}
}

const officeURI = "spiffe://tongmun.test/tongmun/office"

func certified(t *testing.T, db *pgxpool.Pool, name, uri string, publish, subscribe []string) {
	t.Helper()
	do(t, db, `INSERT INTO tongmun.approvals (instance, cert_uri, expires_at, publish, subscribe) VALUES ($1, $2, 'infinity', $3, $4)`, name, uri, publish, subscribe)
}

// 승인한 인증서만 연결을 연다. 나머지는 TLS에서 막히거나 업그레이드 전에 401이다.
func TestCertificateOpensConnection(t *testing.T) {
	db := store(t)
	certified(t, db, "office", officeURI, []string{"p"}, []string{"p"})
	key := grant(t, db, "desk", []string{"p"}, []string{"p"})
	s := secure(t)
	server := s.start(t, db)
	good, stranger := s.ca.issue(identities(officeURI)), newAuthority(t)
	usage := func(u ...x509.ExtKeyUsage) tls.Certificate {
		return s.ca.issue(func(c *x509.Certificate) { identities(officeURI)(c); c.ExtKeyUsage = u })
	}
	old := s.with(good)
	old.MaxVersion = tls.VersionTLS12
	for _, tt := range []struct {
		name   string
		tls    *tls.Config
		header http.Header
		status int // 0은 TLS에서 막힌 것이다
	}{
		{"승인한 인증서", s.with(good), nil, 101},
		{"인증서 없음", s.with(), nil, 0},
		{"다른 CA", s.with(stranger.issue(identities(officeURI))), nil, 0},
		{"만료된 인증서", s.with(s.ca.issue(func(c *x509.Certificate) { identities(officeURI)(c); c.NotAfter = time.Now().Add(-time.Minute) })), nil, 0},
		{"TLS 1.2", old, nil, 0},
		{"서버용 인증서", s.with(usage(x509.ExtKeyUsageServerAuth)), nil, 0},
		{"쓰임 없는 인증서", s.with(usage()), nil, 401},
		{"승인하지 않은 URI", s.with(s.ca.issue(identities(officeURI + "-b"))), nil, 401},
		{"URI 둘", s.with(s.ca.issue(identities(officeURI, officeURI+"-b"))), nil, 401},
		{"URI 없음", s.with(s.ca.issue(identities())), nil, 401},
		{"CA 인증서", s.with(s.ca.issue(func(c *x509.Certificate) { identities(officeURI)(c); c.IsCA, c.BasicConstraintsValid = true, true })), nil, 401},
		{"인증서와 Bearer", s.with(good), http.Header{"Authorization": bearer(strings.Repeat("z", 40))}, 401},
		{"인증서와 https 키", s.with(good), http.Header{"Authorization": bearer(key)}, 401},
		{"인증서와 Origin", s.with(good), http.Header{"Origin": {"https://" + server.addr}}, 404},
	} {
		server.tls = tt.tls
		if _, status, _ := server.open("/ws", tt.header); status != tt.status {
			t.Errorf("%s: %d, want %d", tt.name, status, tt.status)
		}
	}
	if c, err := net.Dial("tcp", server.addr); err == nil {
		fmt.Fprint(c, "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: AAAAAAAAAAAAAAAAAAAAAA==\r\n\r\n")
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if answer, _ := io.ReadAll(c); strings.Contains(string(answer), "101") {
			t.Error("wss 문이 평문을 받았습니다")
		}
		c.Close()
	}
}

func (s secured) call(t *testing.T, method, path, key, body string) (int, string) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, s.https+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+key)
	r.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: s.with()}, Timeout: 25 * time.Second}
	defer client.CloseIdleConnections()
	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, strings.TrimSpace(string(data))
}

// 한 프로세스의 두 문이 메시지를 주고받고, 종료 신호에 둘 다 하던 일을 마치고 닫힌다.
func TestDoorsRunTogether(t *testing.T) {
	db := store(t)
	certified(t, db, "office", officeURI, []string{"answer"}, []string{"ask"})
	key := grant(t, db, "desk", []string{"ask"}, []string{"answer"})
	s := secure(t)
	server := s.start(t, db)
	server.tls = s.with(s.ca.issue(identities(officeURI)))
	office, status, err := server.open("/ws", nil)
	if err != nil {
		t.Fatal(status, err)
	}
	office.register("office", `"answer"`, `"ask"`)
	if status, body := s.call(t, "POST", "/v1/messages", key, message("q", "ask", `{"n":1.50,"b":1,"a":2}`, "")); status != 200 {
		t.Fatal(status, body)
	}
	office.read(`{"type":"delivery","version":1,"publisher":"desk","id":"q","topic":"ask","occurred_at":"2026-12-24T09:10:00.5+09:00","subject":"s","payload":{"n":1.50,"b":1,"a":2}}`)
	office.ack("desk", "q")
	answer := fmt.Sprintf(publication, "office", "a", "answer", `{"z":1,"a":18446744073709551616}`)
	office.send(strings.TrimSuffix(answer, "}") + replyTo("desk", "q") + "}")
	office.read(`{"type":"accepted","version":1,"instance":"office","publisher":"office","id":"a"}`)
	if status, body := s.call(t, "GET", "/v1/deliveries?reply_to_id=q&wait=5", key, ""); status != 200 || !strings.Contains(body, `"payload":{"z":1,"a":18446744073709551616}`) {
		t.Fatal(status, body)
	}
	if status, body := s.call(t, "POST", "/v1/deliveries/ack", key, `{"publisher":"office","id":"a"}`); status != 200 {
		t.Fatal(status, body)
	}

	waited := make(chan string, 1)
	go func() {
		status, body := s.call(t, "GET", "/v1/deliveries?wait=20", key, "")
		waited <- fmt.Sprint(status, " ", body)
	}()
	time.Sleep(300 * time.Millisecond)
	server.cmd.Process.Signal(syscall.SIGTERM)
	office.closed(5*time.Second, websocket.StatusGoingAway)
	if got := <-waited; got != `200 {"deliveries":[]}` {
		t.Error("종료할 때 기다리던 조회:", got)
	}
	if err := server.wait(); err != nil {
		t.Error("종료 신호로 끝난 상태:", err)
	}
}

// 승인과 인증서는 열린 연결에서도 다시 본다. 인증서는 시한이 지나면 닫는다.
func TestCertificateIsRechecked(t *testing.T) {
	db := store(t)
	s := secure(t)
	server := s.start(t, db)
	open := func(name string, lifetime time.Duration) peer {
		certified(t, db, name, officeURI+"/"+name, []string{}, []string{})
		server.tls = s.with(s.ca.issue(func(c *x509.Certificate) {
			identities(officeURI + "/" + name)(c)
			c.NotAfter = time.Now().Add(lifetime)
		}))
		c, status, err := server.open("/ws", nil)
		if err != nil {
			t.Fatal(status, err)
		}
		c.register(name, ``, ``)
		return c
	}
	short, revoked := open("short", 3*time.Second), open("revoked", time.Hour)
	do(t, db, `UPDATE tongmun.approvals SET revoked_at = now() WHERE instance = 'revoked'`)
	revoked.closed(2*time.Second, policyViolation)
	short.closed(5*time.Second, policyViolation)
}

// 한 문을 열지 못하면 다른 문만 남기지 않고 오류로 끝난다. 설정이 모자라도 그렇다.
func TestServerNeedsBothDoors(t *testing.T) {
	db := store(t)
	s := secure(t)
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	used := taken.Addr().(*net.TCPAddr).Port
	empty := filepath.Join(s.dir, "empty.pem")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, url string
		env       []string
	}{
		{"wss 주소를 못 씀", fmt.Sprintf("wss://127.0.0.1:%d/ws", used), nil},
		{"https 포트를 못 씀", s.url, []string{fmt.Sprintf("BACKEND_HTTP_PORT=%d", used)}},
		{"클라이언트 CA 없음", s.url, []string{"TONGMUN_CLIENT_CA="}},
		{"빈 클라이언트 CA", s.url, []string{"TONGMUN_CLIENT_CA=" + empty}},
		{"인증서 없음", s.url, []string{"TONGMUN_TLS_CERT="}},
		{"로그인 설정이 일부뿐", s.url, []string{"TONGMUN_OIDC_CLIENT_ID=x"}},
		{"루프백 아닌 평문", "ws://0.0.0.0:1/ws", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := spawn(t, db, tt.url, append(slices.Clone(s.env), tt.env...)...)
			p.fails = true
			if err := p.wait(); err == nil {
				t.Fatal("오류로 끝나지 않았습니다")
			}
		})
	}
}
