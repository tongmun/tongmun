package broker

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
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

// 이 파일의 시험은 가짜 MsgMan을 뒤에 둔 통문을 띄워 두 연결의 양쪽 끝을 모두 쥐고 본다.
// MsgMan 설정이 없는 통문은 TestNoMessageFallback가 본다. spawn은 시험의 환경변수를 물려주지 않는다.

const clientCertHeader = "X-Tongmun-Client-Cert"

// innerLink는 통문이 가짜 MsgMan에 연 연결 하나다.
type innerLink struct {
	peer
	path   string
	header http.Header
	cert   []byte // 통문이 TLS로 낸 인증서
}

type fakeMsgMan struct {
	t      *testing.T
	server *httptest.Server
	cert   []byte // 통문이 내야 하는 인증서
	links  chan innerLink
}

// behind는 가짜 MsgMan을 띄우고 s의 통문이 그리로 중계하게 한다.
func (s *secured) behind(t *testing.T) *fakeMsgMan {
	t.Helper()
	own := s.ca.issue(identities("spiffe://tongmun.test/tongmun/gateway"))
	m := &fakeMsgMan{t: t, cert: own.Certificate[0], links: make(chan innerLink, 8)}
	m.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		link := innerLink{path: r.URL.RequestURI(), header: r.Header.Clone(), cert: r.TLS.PeerCertificates[0].Raw}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return // 시험은 link에서 시한을 넘긴다
		}
		ws.SetReadLimit(maxSize)
		link.peer = peer{t, ws}
		m.links <- link
	}))
	m.server.TLS = &tls.Config{
		Certificates: []tls.Certificate{s.ca.issue(func(c *x509.Certificate) {
			c.ExtKeyUsage, c.IPAddresses = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, []net.IP{net.IPv4(127, 0, 0, 1)}
		})},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: s.ca.pool(),
	}
	m.server.StartTLS()
	t.Cleanup(m.server.Close)

	key, err := x509.MarshalPKCS8PrivateKey(own.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, kind string, der []byte) string {
		path := filepath.Join(s.dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	s.env = append(s.env,
		"TONGMUN_MSGMAN_URL=wss"+strings.TrimPrefix(m.server.URL, "https")+"/ws",
		"TONGMUN_MSGMAN_CA="+write("msgman-ca.pem", "CERTIFICATE", s.ca.cert.Raw),
		"TONGMUN_MSGMAN_CERT="+write("msgman.pem", "CERTIFICATE", m.cert),
		"TONGMUN_MSGMAN_KEY="+write("msgman.key", "PRIVATE KEY", key),
	)
	return m
}

// link는 통문이 연 다음 연결이다. 통문의 인증서와, 바깥 토문의 인증서를 담은 헤더 하나를 확인한다.
func (m *fakeMsgMan) link(outer tls.Certificate) innerLink {
	m.t.Helper()
	select {
	case l := <-m.links:
		m.t.Cleanup(func() { l.ws.CloseNow() })
		if l.path != "/ws" || !bytes.Equal(l.cert, m.cert) {
			m.t.Fatalf("통문의 접속이 아닙니다: %s", l.path)
		}
		if got, want := l.header.Values(clientCertHeader), base64.StdEncoding.EncodeToString(outer.Certificate[0]); !slices.Equal(got, []string{want}) {
			m.t.Fatalf("%s: %q, want %q 하나", clientCertHeader, got, want)
		}
		for _, name := range []string{"Authorization", "Proxy-Authorization", "Cookie"} {
			if l.header.Values(name) != nil {
				m.t.Errorf("바깥의 %s가 MsgMan에 넘어갔습니다", name)
			}
		}
		return l
	case <-time.After(5 * time.Second):
		m.t.Fatal("통문이 MsgMan에 접속하지 않았습니다")
		return innerLink{}
	}
}

// untouched는 거절한 접속이 MsgMan에 닿지 않았는지 본다.
func (m *fakeMsgMan) untouched() {
	m.t.Helper()
	select {
	case <-m.links:
		m.t.Error("거절한 접속이 MsgMan에 닿았습니다")
	default:
	}
}

// pass는 한쪽 끝에서 보낸 프레임이 다른 쪽 끝에 그대로 닿는지 본다.
func pass(from, to peer, data string) {
	from.t.Helper()
	from.send(data)
	ctx, cancel := context.WithTimeout(from.t.Context(), 5*time.Second)
	defer cancel()
	typ, b, err := to.ws.Read(ctx)
	if err != nil || typ != websocket.MessageText || string(b) != data {
		from.t.Fatal("중계 메시지가 변경됐습니다", err)
	}
}

const (
	officeRegister   = `{"type":"register","version":1,"instance":"office","publish":["p"],"subscribe":["p"]}`
	officeRegistered = `{"type":"registered","version":1,"instance":"office"}`
	officeAccepted   = `{"type":"accepted","version":1,"instance":"office","publisher":"office","id":%q}`
)

// ended는 연결이 남은 프레임 없이 끝나기를 기다리고 닫기 코드를 준다. 닫기 프레임이 없으면 -1이다.
func (p peer) ended() websocket.StatusCode {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), 5*time.Second)
	defer cancel()
	_, got, err := p.ws.Read(ctx)
	if err == nil || ctx.Err() != nil {
		p.t.Fatalf("끝나기를 기다렸는데 %.300s %v", got, err)
	}
	return websocket.CloseStatus(err)
}

// noLedger는 통문의 저장소에 등록도 메시지도 배달도 남지 않았는지 본다.
func noLedger(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	for _, table := range []string{"registrations", "messages", "deliveries"} {
		if n := one[int](t, db, `SELECT count(*) FROM tongmun.`+table); n != 0 {
			t.Errorf("통문의 %s에 %d건이 남았습니다", table, n)
		}
	}
}

// 프레임은 양쪽으로 그대로 지나가고 통문에는 남지 않는다. 승인을 거두면 두 연결이 모두 닫힌다.
func TestMsgManRelay(t *testing.T) {
	db := store(t)
	certified(t, db, "office", officeURI, []string{"p"}, []string{"p"})
	s := secure(t)
	m := s.behind(t)
	server := s.start(t, db)
	cert := s.ca.issue(identities(officeURI))
	server.tls = s.with(cert)
	s.roleDecision(t, "deny")
	if _, status, _ := server.open("/ws", nil); status != 403 {
		t.Fatal(status)
	}
	m.untouched()
	s.roleDecision(t, "allow")
	outer, status, err := server.open("/ws", nil)
	if err != nil {
		t.Fatal(status, err)
	}
	// 선택 필드를 포함한 원문도 재해석하지 않고 그대로 중계한다.
	register := officeRegister[:len(officeRegister)-1] + `,"subscription_rules":[{"topic":"p","tangdown":"## tangdown:주제\n"}]}`
	outer.send(register)
	inner := m.link(cert)
	inner.read(register)
	pass(inner.peer, outer, officeRegistered)

	payload := `{"z":18446744073709551616,"a":1.50,"키":"<&>"}`
	pass(outer, inner.peer, fmt.Sprintf(publication, "office", "1", "p", payload))
	// 답을 기다리는 동안에도 배달은 온다.
	pass(inner.peer, outer, deliveryOf("desk", "7", "p", payload))
	pass(inner.peer, outer, fmt.Sprintf(officeAccepted, "1"))
	pass(outer, inner.peer, `{"type":"ack","version":1,"publisher":"desk","id":"7"}`)
	pass(inner.peer, outer, `{"type":"acked","version":1,"publisher":"desk","id":"7"}`)
	pass(inner.peer, outer, deliveryOf("desk", "8", "p", `{}`)) // 청하지 않아도 온다

	do(t, db, `UPDATE tongmun.approvals SET revoked_at = now() WHERE instance = 'office'`)
	outer.closed(2*time.Second, policyViolation)
	inner.ended()
	noLedger(t, db)
}

// MsgMan이 받는 신원은 통문이 확인한 인증서뿐이다. 바깥에서 같은 이름의 헤더를 보내도 바뀌지 않는다.
func TestMsgManIdentityIsNotForged(t *testing.T) {
	db := store(t)
	certified(t, db, "office", officeURI, []string{"p"}, []string{"p"})
	s := secure(t)
	m := s.behind(t)
	server := s.start(t, db)
	cert := s.ca.issue(identities(officeURI))
	forged := base64.StdEncoding.EncodeToString(s.ca.issue(identities(officeURI + "-b")).Certificate[0])

	server.tls = s.with(s.ca.issue(identities(officeURI + "-b")))
	if _, status, _ := server.open("/ws", nil); status != 401 {
		t.Errorf("승인하지 않은 인증서: %d", status)
	}
	server.tls = s.with(cert)
	if _, status, _ := server.open("/ws", http.Header{"Authorization": bearer(strings.Repeat("z", 40))}); status != 401 {
		t.Errorf("인증서와 Bearer: %d", status)
	}
	m.untouched()

	for _, tt := range []struct {
		name   string
		header http.Header
		refuse bool // 접속을 거절해도 된다
	}{
		{"다른 자격", http.Header{"Cookie": {"session=synthetic"}, "Proxy-Authorization": {"Basic synthetic"}}, false},
		{"위조한 헤더", http.Header{clientCertHeader: {forged}}, true},
		{"위조한 헤더 둘", http.Header{clientCertHeader: {forged, forged}}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			outer, status, err := server.open("/ws", tt.header)
			if err != nil {
				if !tt.refuse || status < 400 || status > 499 {
					t.Fatal(status, err)
				}
				m.untouched()
				return
			}
			outer.send(officeRegister)
			inner := m.link(cert)
			inner.read(officeRegister)
			pass(inner.peer, outer, officeRegistered)
			outer.ws.CloseNow()
			inner.ended()
		})
	}
}

// MsgMan이 끊기면 바깥 연결도 끝난다. 통문이 대신 받아 두거나 답하지 않는다.
func TestMsgManLossIsNotReplaced(t *testing.T) {
	db := store(t)
	certified(t, db, "office", officeURI, []string{"p"}, []string{"p"})
	s := secure(t)
	m := s.behind(t)
	server := s.start(t, db)
	cert := s.ca.issue(identities(officeURI))
	server.tls = s.with(cert)
	outer, status, err := server.open("/ws", nil)
	if err != nil {
		t.Fatal(status, err)
	}
	outer.send(officeRegister)
	inner := m.link(cert)
	inner.read(officeRegister)
	pass(inner.peer, outer, officeRegistered)
	pass(outer, inner.peer, fmt.Sprintf(publication, "office", "1", "p", `{}`))
	inner.ws.CloseNow() // 발행을 받고 답하기 전에 끊긴다
	if code := outer.ended(); code == policyViolation {
		t.Error("승인을 잃은 것으로 알렸습니다:", code)
	}

	// 꺼진 MsgMan에는 새로 붙지 못한다. 접속에서 거절해도 되고, 열었다가 답 없이 닫아도 된다.
	m.server.Close()
	again, status, err := server.open("/ws", nil)
	if err == nil {
		again.ws.Write(t.Context(), websocket.MessageText, []byte(officeRegister)) // 이미 닫혔을 수 있다
		if code := again.ended(); code == policyViolation {
			t.Error("승인을 잃은 것으로 알렸습니다:", code)
		}
	} else if status < 500 {
		t.Error("MsgMan이 꺼졌을 때의 접속:", status, err)
	}
	noLedger(t, db)
}

func TestMsgManExplicitRouting(t *testing.T) {
	db := store(t)
	ask := grant(t, db, "ask", []string{"q"}, []string{"r"})
	bot := grant(t, db, "bot", []string{"r"}, []string{"q"})
	grant(t, db, "other", []string{"r"}, []string{"q"})
	for _, bad := range []string{`,"recipient":""`, `,"recipient":" "`, `,"recipient":null`, `,"kind":"query"`, `,"kind":"command","reply_to":{"publisher":"ask","id":"m"}`} {
		want(t, opPublish, ask, message("m", "q", `{}`, bad), 400, "bad_request")
	}
	body := message("m", "q", `{}`, `,"kind":"command","recipient":"bot"`)
	for range 2 {
		want(t, opPublish, ask, body, 200, "")
	}
	expect(t, holders(t, db, "ask", "m"), "bot")
	got := pull(t, bot, map[string]any{"limit": int64(1)})
	if len(got) != 1 || got[0].Kind != "command" || got[0].Recipient != "bot" {
		t.Fatal(got)
	}
	want(t, opPublish, ask, message("m", "q", `{}`, ""), 409, "message_conflict")
}
func TestMsgManPartialSetup(t *testing.T) {
	for _, k := range []string{"URL", "CERT", "KEY", "CA"} {
		t.Setenv("TONGMUN_MSGMAN_"+k, "")
	}
	if g, err := msgmanSettings(true); err != nil || g != nil {
		t.Fatal("구성하지 않은 MsgMan")
	}
	for _, k := range []string{"URL", "CERT", "KEY", "CA"} {
		t.Setenv("TONGMUN_MSGMAN_"+k, "invalid")
		if _, err := msgmanSettings(true); err == nil {
			t.Fatal(k)
		}
		t.Setenv("TONGMUN_MSGMAN_"+k, "")
	}
}

// 키 위임은 기기 인증서와 분리한다. 두 가지 키 표기와 위조·중복 헤더, 철회·만료를 실제 생성 서버에서 확인한다.
func TestDeskGateway(t *testing.T) {
	db := empty(t)
	if err := setupGateway(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	do(t, db, "INSERT INTO tongmun.users (id,issuer,subject,email) VALUES ('개인','i','s','e')")
	s := secure(t)
	m := s.behind(t)
	s.start(t, db)
	desk := &process{t: t, addr: s.httpsAt, tls: s.with()}
	key := testKey("desk")
	if err := grantAs(t, db, "개인", "책상", key, []string{"ask"}, []string{"answer"}, 0); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path   string
		h      http.Header
		status int
	}{
		{"/ws", nil, 401},
		{"/ws", http.Header{"Authorization": bearer(testKey("unknown"))}, 401},
		{"/ws", http.Header{"Authorization": bearer(keyPrefix + strings.Repeat("0", 64))}, 401},
		{"/ws", http.Header{"Authorization": bearer(keyPrefix + strings.Repeat("A", 64))}, 401},
		{"/ws", http.Header{"Authorization": append(bearer(key), bearer(key)...)}, 401},
		{"/ws", http.Header{"Authorization": bearer(key), "Origin": {"https://" + s.httpsAt}}, 400},
		{"/ws", http.Header{"Authorization": bearer(key), "Cookie": {"a=b"}}, 400},
		{"/ws?x=1", http.Header{"Authorization": bearer(key)}, 400},
	} {
		if _, status, _ := desk.open(test.path, test.h); status != test.status {
			t.Fatal(status, test.status)
		}
	}
	s.roleDecision(t, "deny")
	if _, status, _ := desk.open("/ws", http.Header{"Authorization": bearer(key)}); status != 403 {
		t.Fatal(status)
	}
	if status, _ := s.call(t, "GET", "/v1/whoami", key, ""); status != 403 {
		t.Fatal(status)
	}
	if status, _ := s.call(t, "POST", "/v1/files", key, "skip-body"); status != 403 {
		t.Fatal(status)
	}
	s.roleDecision(t, "allow")
	m.untouched()
	previous := ""
	for _, token := range []string{key, keyPrefix + strings.Repeat("a", 64)} {
		if token != key {
			if err := grantAs(t, db, "개인", "책상", token, []string{"ask"}, []string{"answer"}, 0); err != nil {
				t.Fatal(err)
			}
		}
		rev := one[string](t, db, "SELECT xmin::text FROM tongmun.approvals WHERE instance='책상'")
		if previous == rev {
			t.Fatal("재발급 후 승인 세대 유지")
		}
		if previous != "" {
			if _, status, _ := desk.open("/ws", http.Header{"Authorization": bearer(key)}); status != 401 {
				t.Fatal(status)
			}
		}
		previous = rev
		outer, status, err := desk.open("/ws", http.Header{"Authorization": bearer(token), "X-Tongmun-Instance": {"forged", "duplicate"}, "X-Tongmun-Principal": {"fake"}, "X-Tongmun-Revision": {"99"}, clientCertHeader: {"fake"}})
		if err != nil {
			t.Fatal(status, err)
		}
		var l innerLink
		select {
		case l = <-m.links:
		case <-time.After(5 * time.Second):
			t.Fatal("위임 연결 없음")
		}
		if !bytes.Equal(l.cert, m.cert) || l.path != "/ws" {
			t.Fatal("전용 인증서 또는 경로 불일치")
		}
		for name, want := range map[string]string{"Instance": "책상", "Principal": "개인", "Revision": rev} {
			if !slices.Equal(l.header.Values("X-Tongmun-"+name), []string{base64.RawURLEncoding.EncodeToString([]byte(want))}) {
				t.Fatal(name)
			}
		}
		for _, name := range []string{"Authorization", "Cookie", clientCertHeader, "X-Tongmun-Key", "X-Tongmun-Hash"} {
			if len(l.header.Values(name)) != 0 {
				t.Fatal(name)
			}
		}
		// 중계기는 형식 판정·변환·재인코딩을 하지 않는다.
		pass(outer, l.peer, `{"type":"pull", "version":1,"limit":1,"wait":0,"reply_to_id":"요청"}`)
		pass(l.peer, outer, `{"version":1, "type":"pulled","deliveries":[{"payload":{"n":1.500,"i":9007199254740993}}]}`)
		do(t, db, "UPDATE tongmun.approvals SET expires_at=clock_timestamp() WHERE instance='책상'")
		outer.closed(2*time.Second, policyViolation)
		l.ended()
		if _, status, _ := desk.open("/ws", http.Header{"Authorization": bearer(token)}); status != 401 {
			t.Fatal(status)
		}
	}
	if one[bool](t, db, "SELECT to_regclass('tongmun.registrations') IS NOT NULL") {
		t.Fatal("키 발급으로 등록표를 만들었습니다")
	}
}

// 키 기반 허브는 전용 포트에 영향을 주지 않고 사용자별 상한, 메시지 상한 및 종료 코드를 지킨다.
func TestDeskRelayLimitsAndShutdown(t *testing.T) {
	db := store(t)
	key := grant(t, db, "desk", []string{"ask"}, []string{"answer"})
	certified(t, db, "office", officeURI, []string{"p"}, []string{"p"})
	s := secure(t)
	m := s.behind(t)
	server := s.start(t, db)
	desk := &process{t: t, addr: s.httpsAt, tls: s.with()}
	open := func() (peer, peer) {
		t.Helper()
		outer := desk.connect(key)
		select {
		case l := <-m.links:
			t.Cleanup(func() { l.ws.CloseNow() })
			return outer, l.peer
		case <-time.After(5 * time.Second):
			t.Fatal("중계 연결이 없습니다")
			return peer{}, peer{}
		}
	}
	first, inner := open()
	pass(first, inner, strings.Repeat("x", maxSize))
	first.ws.Write(t.Context(), websocket.MessageText, []byte(strings.Repeat("x", maxSize+1)))
	first.closed(5*time.Second, websocket.StatusMessageTooBig)
	inner.ended()

	var held []peer
	for range maxKeyWaits {
		outer, _ := open()
		held = append(held, outer)
	}
	if _, status := desk.dial(key); status != http.StatusTooManyRequests {
		t.Fatalf("키별 연결 상한 초과 시 응답 %d", status)
	}
	m.untouched()
	// 키 한도가 다 차도 별도 허브의 기기 인증과 프레임 중계는 계속된다.
	cert := s.ca.issue(identities(officeURI))
	server.tls = s.with(cert)
	device, status, err := server.open("/ws", nil)
	if err != nil {
		t.Fatal(status, err)
	}
	machine := m.link(cert)
	pass(device, machine.peer, officeRegister)
	pass(machine.peer, device, officeRegistered)
	device.ws.CloseNow()
	machine.ended()
	for _, p := range held[1:] {
		p.ws.CloseNow()
	}
	if err := server.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	held[0].closed(8*time.Second, websocket.StatusGoingAway)
	if err := server.wait(); err != nil {
		t.Fatal(err)
	}
}

func TestDeskRelayDeclinesBeforeUpgrade(t *testing.T) {
	db := store(t)
	key := grant(t, db, "desk", []string{"ask"}, []string{"answer"})
	s := secure(t)
	m := s.behind(t)
	s.start(t, db)
	m.server.Close()
	desk := &process{t: t, addr: s.httpsAt, tls: s.with()}
	// 연결 직전 중단을 반복해도 대기 자리는 새지 않는다.
	for range maxKeyWaits + 1 {
		if _, status := desk.dial(key); status != http.StatusServiceUnavailable {
			t.Fatalf("MsgMan 중단 시 응답 %d", status)
		}
	}
}
