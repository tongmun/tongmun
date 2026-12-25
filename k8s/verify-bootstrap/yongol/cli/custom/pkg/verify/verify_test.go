package verify

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"

	sdk "github.com/tongmun/tongmun/go/pkg/tongmun"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestStartupGateway(t *testing.T) {
	dial := func(err error) error { return &net.OpError{Op: "dial", Err: err} }
	transient := dial(syscall.ECONNREFUSED)
	for _, tc := range []struct {
		name   string
		fail   error
		tries  int
		failAt int
		want   string
	}{
		{"DNS", dial(&net.DNSError{IsTemporary: true}), 4, 1, ""},
		{"TCP", transient, 4, 1, ""},
		{"limit", transient, 10, -1, "TCP"},
		{"unknown host", dial(&net.DNSError{IsNotFound: true}), 1, 1, "DNS"},
		{"TLS", &tls.CertificateVerificationError{Err: errors.New("do-not-print")}, 1, 1, "인증서"},
		{"read", &net.OpError{Op: "read", Err: syscall.ECONNREFUSED}, 1, 1, "mTLS"},
		{"later", transient, 2, 2, "TCP"},
		{"unexpected status", nil, 1, 1, "HTTP 400"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				cl := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
					calls++
					if r.Host != "bootstrap.tongmun.invalid" || r.URL.Host != "gateman-tongmun.gateman.svc:8444" {
						t.Fatal("wrong private Host or TLS target")
					}
					status, body := 401, ""
					if r.URL.Path == "/api/tongmun/login" {
						status, body = 503, `{"code":"service_unavailable","error":"로그인이 설정되지 않았습니다"}`
					}
					if calls == tc.failAt || tc.failAt == -1 {
						if tc.fail != nil {
							return nil, tc.fail
						}
						status, body = 400, "do-not-print"
					}
					return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
				})}
				err := checkGateway(t.Context(), cl, true)
				if calls != tc.tries || (err == nil) != (tc.want == "") || err != nil && (!strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "do-not-print")) {
					t.Fatal(calls, err)
				}
			})
		})
	}
}

func TestGateway(t *testing.T) {
	for _, fail := range []string{"", "login", "front", "trman", "transport", "type", "html"} {
		t.Run("case-"+fail, func(t *testing.T) {
			calls := 0
			cl := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
				paths := []string{"/api/tongmun/login", "/api/front/home", "/api/trman/catalog"}
				if calls >= 3 || r.URL.String() != gateway+paths[calls] || r.Host != site || r.Method != "GET" || len(r.Header) > 0 {
					t.Fatal("unexpected request")
				}
				calls++
				if fail == "transport" {
					return nil, errors.New("internal-error")
				}
				status, typ, body := 401, "text/html; charset=utf-8", ""
				if calls == 1 {
					status, body = 200, "web-login"
				}
				switch fail {
				case "login":
					status = 302
				case "type":
					typ = "application/json"
				case "html":
					body = "internal-error"
				case "front", "trman":
					if strings.Contains(r.URL.Path, fail) {
						status = 200
					}
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{typ}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			err := checkGateway(context.Background(), cl, false)
			if (err == nil) != (fail == "") || err == nil && calls != 3 || err != nil && strings.Contains(err.Error(), "internal-error") {
				t.Fatal(err)
			}
		})
	}
}

type simulated struct {
	preflight       bool
	t               *testing.T
	fail, id        string
	received, acked int
}

func (s *simulated) Publish(_ context.Context, m sdk.Message) error {
	action := "heartbeat"
	if s.preflight {
		action = "preflight"
	}
	if m.Recipient == nil || *m.Recipient != auditor || m.Topic != observed || m.Subject != auditor || m.Kind != "command" || len(m.ID) != 32 || m.OccurredAt.IsZero() || m.ReplyTo != nil || string(m.Payload) != `{"synthetic":false,"source":"runtime","service":"auditman","action":"`+action+`"}` {
		s.t.Fatal("request")
	}
	s.id = m.ID
	if s.fail == "publish" {
		return errors.New("internal-error")
	}
	return nil
}
func (s *simulated) Receive(context.Context) (sdk.Message, error) {
	s.received++
	if s.fail == "receive" || s.received > 2 {
		return sdk.Message{}, errors.New("internal-error")
	}
	id := s.id
	if (s.fail == "old" || s.fail == "retry") && s.received == 1 {
		id = strings.Repeat("a", 32)
	}
	if s.fail == "old" && s.received == 2 {
		return sdk.Message{}, errors.New("stale")
	}
	m := sdk.Message{Publisher: auditor, Kind: "report", Topic: incident, Subject: auditor, ReplyTo: &sdk.MessageRef{Publisher: instance, ID: id}, Payload: []byte(`{"synthetic":false,"status":"ready","roleman_manage_page_200":true,"roleman_read_state_200":true,"message":"` + id + `"}`)}
	if s.preflight != (s.fail == "wrong-mode") {
		m.Payload = []byte(`{"synthetic":false,"status":"preflight","message":"` + id + `"}`)
	}
	switch s.fail {
	case "publisher":
		m.Publisher = "other"
	case "kind":
		m.Kind = "command"
	case "subject":
		m.Subject = "other"
	case "topic":
		m.Topic = observed
	case "missing":
		m.ReplyTo = nil
	case "origin":
		m.ReplyTo.Publisher = "other"
	case "recipient":
		other := "other"
		m.Recipient = &other
	case "correlation":
		m.ReplyTo.ID = strings.Repeat("b", 32)
	case "legacy":
		m.Payload = []byte(strings.Replace(string(m.Payload), `"roleman_manage_page_200":true,"roleman_read_state_200":true,`, "", 1))
	case "page", "state":
		field := map[string]string{"page": "roleman_manage_page_200", "state": "roleman_read_state_200"}[s.fail]
		m.Payload = []byte(strings.Replace(string(m.Payload), field+`":true`, field+`":false`, 1))
	case "synthetic":
		m.Payload = []byte(strings.Replace(string(m.Payload), "false", "true", 1))
	case "duplicate":
		m.Payload = []byte(`{"synthetic":true,` + string(m.Payload[1:]))
	case "extra":
		m.Payload = append(m.Payload, '{', '}')
	case "status":
		m.Payload = []byte(strings.Replace(string(m.Payload), "ready", "pending", 1))
	case "omitted":
		m.Payload = []byte(strings.Replace(string(m.Payload), `"synthetic":false,`, "", 1))
	}
	return m, nil
}
func (s *simulated) Ack(context.Context, sdk.Message) error {
	s.acked++
	if s.fail == "ack" {
		return errors.New("internal-error")
	}
	return nil
}
func TestAudit(t *testing.T) {
	seen := map[string]bool{}
	for _, fail := range []string{"", "retry", "old", "publish", "receive", "publisher", "kind", "subject", "topic", "missing", "origin", "recipient", "correlation", "synthetic", "duplicate", "extra", "status", "omitted", "legacy", "page", "state", "ack", "wrong-mode"} {
		t.Run("case-"+fail, func(t *testing.T) {
			s := &simulated{t: t, fail: fail}
			err := checkAudit(context.Background(), s, false)
			if seen[s.id] {
				t.Fatal("reused ID")
			}
			seen[s.id] = true
			wantAck := map[string]int{"": 1, "retry": 2, "old": 1, "ack": 1}[fail]
			if (err == nil) != (fail == "" || fail == "retry") || s.acked != wantAck || err != nil && strings.Contains(err.Error(), "internal-error") {
				t.Fatal(err, s.acked)
			}
		})
	}
}

func TestPreflight(t *testing.T) {
	for _, fail := range []string{"", "wrong-mode", "old", "retry", "publisher", "recipient", "correlation", "synthetic", "duplicate", "extra", "omitted", "ack", "receive", "publish"} {
		t.Run("case-"+fail, func(t *testing.T) {
			s := &simulated{t: t, fail: fail, preflight: true}
			err := checkAudit(context.Background(), s, true)
			if (err == nil) != (fail == "" || fail == "retry") {
				t.Fatal("사전 점검 결과", err)
			}
			if fail == "wrong-mode" && s.acked != 0 {
				t.Fatal("실측 회신 사용")
			}
		})
	}
}

func TestPreflightLogin(t *testing.T) {
	const disabled = `{"code":"service_unavailable","error":"로그인이 설정되지 않았습니다"}`
	for _, test := range []struct {
		status      int
		media, body string
		early, live bool
	}{
		{503, "application/json", disabled, true, false},
		{503, "application/json", strings.Replace(disabled, "설정", "기타", 1), false, false},
		{503, "application/json", strings.Replace(disabled, "service_unavailable", "unknown", 1), false, false},
		{503, "application/json", disabled + disabled, false, false},
		{503, "text/html", disabled, false, false},
		{200, "application/json", disabled, false, false},
		{200, "text/html", strings.Repeat("x", 1536<<10) + "web-login", false, true},
		{200, "text/html", strings.Repeat("x", 2<<20) + "web-login", false, false},
	} {
		for _, pre := range []bool{true, false} {
			resp := &http.Response{StatusCode: test.status, Header: http.Header{"Content-Type": []string{test.media}}, Body: io.NopCloser(strings.NewReader(test.body))}
			if normal("/api/tongmun/login", resp, pre) != (pre && test.early || !pre && test.live) {
				t.Fatal("로그인 응답 계약 위반", test.status, pre)
			}
		}
	}
}
