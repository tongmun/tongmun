// Package verify는 비공개 설치의 정상 응답만 검사한다.
package verify

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
	sdk "github.com/tongmun/tongmun/go/pkg/tongmun"
)

const (
	gateway  = "https://gateman-tongmun.gateman.svc:8444"
	site     = "bootstrap.tongmun.invalid"
	broker   = "wss://msgman.msgman.svc:8443/ws"
	instance = "verify-bootstrap"
	auditor  = "auditman"
	observed = "audit.observed"
	incident = "audit.incident"
)

// 비공개 설치 전용 빌드만 링크 시 preflight를 지정한다.
var mode = "live"

var Funcs = tm.Registry{
	"Gateway": {Fn: Gateway, Usage: "in: {}\nout: {}\n"},
	"Audit":   {Fn: Audit, Usage: "in: {}\nout: {verified: bool}\n"},
}

func credentials(dir string) (*tls.Certificate, *x509.CertPool, error) {
	cert, err := tls.LoadX509KeyPair(dir+"/tls.crt", dir+"/tls.key")
	if err != nil {
		return nil, nil, errors.New("검증용 인증서 로드 실패")
	}
	ca, err := os.ReadFile(dir + "/ca.crt")
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(ca) {
		return nil, nil, errors.New("검증용 신뢰 기준 로드 실패")
	}
	return &cert, roots, nil
}

// 게이트웨이 검증에는 사용자 세션·위임 헤더를 사용하지 않는다.
func Gateway(c tm.Context, _ tm.Backing) error {
	leaf, ca, err := credentials("/run/gate")
	if err != nil {
		return errors.New("GateMan 전용 검증 인증서 또는 CA 미확인")
	}
	ctx, cancel := context.WithTimeout(tm.GoContext(c), 15*time.Second)
	defer cancel()
	transport := &http.Transport{DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext, TLSClientConfig: &tls.Config{
		Certificates: []tls.Certificate{*leaf}, RootCAs: ca, MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"},
	}}
	defer transport.CloseIdleConnections()
	return checkGateway(ctx, &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, mode == "preflight")
}

// 첫 요청을 보내기 전의 일시적인 DNS·TCP 연결 실패만 재시도한다.
// TLS 검증, HTTP 응답 및 감사 메시지 발행은 반복하지 않는다.
func startupDialError(err error) bool {
	var op *net.OpError
	if !errors.As(err, &op) || op.Op != "dial" {
		return false
	}
	var dns *net.DNSError
	if errors.As(op.Err, &dns) && dns.IsNotFound {
		return false
	}
	return op.Timeout() || dns != nil && dns.IsTemporary || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH)
}

func gatewayRequest(client *http.Client, req *http.Request, startup bool) (*http.Response, error) {
	for attempt := 1; ; attempt++ {
		resp, err := client.Do(req.Clone(req.Context()))
		if err == nil || !startup || attempt == 10 || !startupDialError(err) {
			return resp, err
		}
		select {
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case <-time.After(time.Second):
		}
	}
}

func gatewayError(err error) error {
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var op *net.OpError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("GateMan 응답 시간 초과")
	case errors.As(err, &dns):
		return errors.New("GateMan 서비스 DNS 조회 실패")
	case errors.As(err, &cert):
		return errors.New("GateMan 서버 인증서 검증 실패")
	case errors.As(err, &op) && op.Op == "dial":
		return errors.New("GateMan TCP 연결 실패")
	default:
		return errors.New("GateMan mTLS 또는 통문 중계 미확인")
	}
}

func checkGateway(ctx context.Context, client *http.Client, preflight bool) error {
	for i, path := range []string{"/api/tongmun/login", "/api/front/home", "/api/trman/catalog"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, gateway+path, nil)
		if err != nil {
			return errors.New("검증 경로 구성 실패")
		}
		req.Host = site
		resp, err := gatewayRequest(client, req, i == 0)
		if err != nil {
			return gatewayError(err)
		}
		ok := normal(path, resp, preflight)
		resp.Body.Close()
		if !ok {
			return fmt.Errorf("통문 정상 계약 미확인 %s (HTTP %d)", path, resp.StatusCode)
		}
	}
	return nil
}

func normal(path string, resp *http.Response, preflight bool) bool {
	if path != "/api/tongmun/login" {
		return resp.StatusCode == 401
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if preflight {
		if resp.StatusCode != http.StatusServiceUnavailable || media != "application/json" {
			return false
		}
		raw, e := io.ReadAll(io.LimitReader(resp.Body, 1025))
		var compact bytes.Buffer
		if e != nil || len(raw) > 1024 || json.Compact(&compact, raw) != nil {
			return false
		}
		return compact.String() == `{"code":"service_unavailable","error":"로그인이 설정되지 않았습니다"}` || compact.String() == `{"error":"로그인이 설정되지 않았습니다","code":"service_unavailable"}`
	}
	if resp.StatusCode != 200 || media != "text/html" {
		return false
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, (2<<20)+1))
	return err == nil && len(b) <= 2<<20 && bytes.Contains(b, []byte("web-login"))
}

func Audit(c tm.Context, b tm.Backing) error {
	leaf, ca, err := credentials("/run/msgman")
	if err != nil {
		return errors.New("MsgMan 전용 검증 인증서 또는 CA 미확인")
	}
	ctx, cancel := context.WithTimeout(tm.GoContext(c), 40*time.Second)
	defer cancel()
	cl, err := sdk.Connect(ctx, sdk.Config{URL: broker, Instance: instance, Publish: []string{observed}, Subscribe: []string{incident}, ClientCertificate: leaf, RootCAs: ca})
	if err != nil {
		return errors.New("MsgMan mTLS 또는 검증 주제 등록 미확인")
	}
	defer cl.Close()
	if mode != "preflight" && mode != "live" {
		return errors.New("알 수 없는 검증 방식")
	}
	if err = checkAudit(ctx, cl, mode == "preflight"); err != nil {
		return err
	}
	if mode == "preflight" {
		os.Stderr.WriteString("preflight 통과, 실감사 미확인\n")
	}
	return b.Set(c, "verified", mode == "live")
}

type channel interface {
	Publish(context.Context, sdk.Message) error
	Receive(context.Context) (sdk.Message, error)
	Ack(context.Context, sdk.Message) error
}

func checkAudit(ctx context.Context, cl channel, preflight bool) error {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return errors.New("검증 요청 식별자 생성 실패")
	}
	id := hex.EncodeToString(nonce[:])
	target := auditor
	action := "heartbeat"
	if preflight {
		action = "preflight"
	}
	req := sdk.Message{ID: id, Kind: "command", Topic: observed, Subject: auditor, Recipient: &target, OccurredAt: time.Now().UTC(), Payload: json.RawMessage(`{"synthetic":false,"source":"runtime","service":"auditman","action":"` + action + `"}`)}
	if cl.Publish(ctx, req) != nil {
		return errors.New("MsgMan의 감사 요청 접수 미확인")
	}
	wait, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for {
		m, err := cl.Receive(wait)
		if err != nil {
			if preflight {
				return errors.New("AuditMan 설치 사전 점검 응답 미확인")
			}
			return errors.New("AuditMan 실감사 미확인: 방어 활성 및 FrontMan·RoleMan·TRMan 정상 접근 증거 또는 회신 확인 필요")
		}
		if m.Publisher != auditor || m.Subject != auditor || m.Kind != "report" || m.Topic != incident || m.ReplyTo == nil || m.ReplyTo.Publisher != instance || m.Recipient != nil && *m.Recipient != instance {
			return errors.New("검증 전용 응답의 발행자·회신 대상 불일치")
		}
		// 지난 실행의 미확인 회신은 검증 전용 계정에 온 정상 응답만 정리한다.
		if !ready(m.Payload, m.ReplyTo.ID, preflight) {
			return errors.New("AuditMan 요청한 검증 단계의 근거 미확인")
		}
		if cl.Ack(ctx, m) != nil {
			return errors.New("MsgMan 응답 인수 확인 실패")
		}
		if m.ReplyTo.ID == id {
			return nil
		}
	}
}

func ready(payload []byte, id string, preflight bool) bool {
	if len(id) != 32 || len(payload) > 512 {
		return false
	}
	if _, err := hex.DecodeString(id); err != nil {
		return false
	}
	fields := map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(payload))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	for dec.More() {
		key, err := dec.Token()
		k, ok := key.(string)
		_, duplicate := fields[k]
		var value any
		if err != nil || !ok || duplicate || dec.Decode(&value) != nil {
			return false
		}
		fields[k] = value
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') || dec.Decode(new(any)) != io.EOF || fields["synthetic"] != false || fields["message"] != id {
		return false
	}
	if preflight {
		return len(fields) == 3 && fields["status"] == "preflight"
	}
	return len(fields) == 5 &&
		fields["roleman_manage_page_200"] == true && fields["roleman_read_state_200"] == true &&
		fields["status"] == "ready"
}
