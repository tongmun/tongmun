package broker

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

// proxyPair는 합성 서비스와 그 앞의 문을 띄운다.
func proxyPair(t *testing.T, services string, ws bool, ctx context.Context, service http.HandlerFunc) *httptest.Server {
	t.Helper()
	back := httptest.NewServer(service)
	t.Cleanup(back.Close)
	target, err := url.Parse(back.URL)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ctx != nil {
			r = r.WithContext(ctx)
		}
		proxyService(w, r, target, "a@example.com", services, ws)
	}))
	t.Cleanup(front.Close)
	return front
}

func proxyDo(t *testing.T, method, address string, h http.Header) (*http.Response, string) {
	t.Helper()
	r, err := http.NewRequest(method, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	if h != nil {
		r.Header = h
	}
	res, err := (&http.Transport{DisableKeepAlives: true}).RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, string(body)
}

func TestProxyRequest(t *testing.T) {
	for _, services := range []string{"", "mdman,gozhip"} {
		var got *http.Request
		front := proxyPair(t, services, false, nil, func(w http.ResponseWriter, r *http.Request) { got = r })
		h := http.Header{"Accept": {"text/html"}, "Origin": {"https://tm.example"}, "Connection": {"X-Tongmun-Email"}}
		stripped := []string{"X-Tongmun-Email", "X-Tongmun-Services", "X-Tongmun-Admin", "X_Tongmun_Email", "Cookie",
			"Authorization", "Proxy-Authorization", "Proxy-Connection", "Forwarded", "X-Forwarded-For", "X-Forwarded-User",
			"X-Real-Ip", "X-Original-Url", "X-Http-Method-Override", "Referer", "Te"}
		for _, k := range stripped {
			h[k] = []string{"forged"}
		}
		res, _ := proxyDo(t, "GET", front.URL+"/mdman/a%2Fb/%ED%95%9C?q=1&r=%20", h)
		if res.StatusCode != 200 || got == nil {
			t.Fatalf("상태 %d", res.StatusCode)
		}
		if got.RequestURI != "/mdman/a%2Fb/%ED%95%9C?q=1&r=%20" {
			t.Errorf("경로가 바뀜: %s", got.RequestURI)
		}
		for k, v := range got.Header {
			if strings.Contains(strings.Join(v, ","), "forged") {
				t.Errorf("%s가 넘어감", k)
			}
		}
		if v := got.Header.Values("X-Tongmun-Email"); !reflect.DeepEqual(v, []string{"a@example.com"}) {
			t.Errorf("메일 %v", v)
		}
		if _, ok := got.Header["X-Tongmun-Services"]; ok != (services != "") || got.Header.Get("X-Tongmun-Services") != services {
			t.Errorf("서비스 %v", got.Header["X-Tongmun-Services"])
		}
		if got.Header.Get("Accept") != "text/html" || got.Header.Get("Origin") != "https://tm.example" {
			t.Error("필요한 헤더가 빠짐")
		}
	}
}

func TestProxyResponseHeaders(t *testing.T) {
	const strict = "default-src 'none'; script-src 'nonce-abc'"
	front := proxyPair(t, "", false, nil, func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Link", "</evil>; rel=preload")
		h.Set("Set-Cookie", "early=1")
		w.WriteHeader(http.StatusEarlyHints)
		for _, k := range []string{"Set-Cookie", "Service-Worker-Allowed", "Access-Control-Allow-Origin",
			"Access-Control-Allow-Credentials", "Clear-Site-Data", "Refresh", "Link", "Server", "X-Powered-By",
			"Www-Authenticate", "Strict-Transport-Security", "X-Tongmun-Email", "Content-Location", "Alt-Svc"} {
			h.Set(k, "leaked")
		}
		h.Set("Content-Security-Policy", strict)
		h.Set("X-Frame-Options", "ALLOWALL")
		h.Set("Referrer-Policy", "unsafe-url")
		h.Set("Cross-Origin-Resource-Policy", "cross-origin")
		h.Set("Cache-Control", "public, max-age=60, s-maxage=90")
		h.Set("Content-Type", "text/html")
		h.Set("Etag", `"1"`)
		h.Set("Trailer", "X-Late")
		io.WriteString(w, "<script>1</script>")
		h.Set("X-Late", "leaked")
		h.Set(http.TrailerPrefix+"Set-Cookie", "leaked")
	})
	res, body := proxyDo(t, "GET", front.URL+"/front/", nil)
	if res.StatusCode != 200 || body != "<script>1</script>" {
		t.Fatalf("%d %q", res.StatusCode, body)
	}
	for k, v := range res.Header {
		if s := strings.Join(v, ","); strings.Contains(s, "leaked") || strings.Contains(s, "early") {
			t.Errorf("%s가 나감", k)
		}
	}
	if len(res.Trailer) != 0 || res.Header.Get("Link") != "" {
		t.Errorf("트레일러 %v", res.Trailer)
	}
	if v := res.Header.Values("Content-Security-Policy"); !reflect.DeepEqual(v, []string{strict, proxyPolicy}) {
		t.Errorf("CSP %q", v)
	}
	for k, want := range map[string]string{"X-Frame-Options": "DENY", "Referrer-Policy": "same-origin",
		"Cross-Origin-Resource-Policy": "same-origin", "X-Content-Type-Options": "nosniff",
		"Cache-Control": "private, max-age=60", "Etag": `"1"`} {
		if v := res.Header.Values(k); !reflect.DeepEqual(v, []string{want}) {
			t.Errorf("%s %q", k, v)
		}
	}
	if strings.Contains(proxyPolicy, "script-src") || strings.Contains(proxyPolicy, "style-src") || strings.Contains(proxyPolicy, "default-src") {
		t.Error("덧붙인 CSP가 인라인 자산을 끊음")
	}
}

// TestProxyKeepsOuterPolicy는 통문이 먼저 정한 보안 헤더가 느슨해지거나 겹치지 않는 것을 본다.
func TestProxyKeepsOuterPolicy(t *testing.T) {
	back := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Referrer-Policy", "unsafe-url")
	}))
	defer back.Close()
	target, _ := url.Parse(back.URL)
	w := httptest.NewRecorder()
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	proxyService(w, httptest.NewRequest("GET", "/front/", nil), target, "a@example.com", "", false)
	for k, want := range map[string]string{"X-Frame-Options": "DENY", "Referrer-Policy": "no-referrer", "X-Content-Type-Options": "nosniff"} {
		if v := w.Header().Values(k); !reflect.DeepEqual(v, []string{want}) {
			t.Errorf("%s %q", k, v)
		}
	}
}

func TestProxyUntypedBody(t *testing.T) {
	front := proxyPair(t, "", false, nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Content-Type"] = nil
		io.WriteString(w, "<html>")
	})
	res, _ := proxyDo(t, "GET", front.URL+"/a/", nil)
	if v := res.Header.Get("Content-Type"); v != "application/octet-stream" {
		t.Errorf("종류 %q", v)
	}
	if v := res.Header.Get("Cache-Control"); v != "private, no-store" {
		t.Errorf("캐시 %q", v)
	}
}

func TestProxyLocation(t *testing.T) {
	const inside = "http://INSIDE"
	for in, want := range map[string]string{
		inside + "/mdman/x?a=1#b": "/mdman/x?a=1#b",
		"/mdman/a%2Fb":            "/mdman/a%2Fb",
		"next":                    "/mdman/next",
		"?a=1":                    "/mdman/here?a=1",
		inside:                    "/",
		"https://evil.example/":   "",
		"//evil.example/":         "",
		inside + "//evil.example": "",
		`/\evil.example`:          "",
		"javascript:alert(1)":     "",
		"http://u:p@INSIDE/":      "",
	} {
		front := proxyPair(t, "", false, nil, func(w http.ResponseWriter, r *http.Request) {
			host := r.Context().Value(http.LocalAddrContextKey).(net.Addr).String()
			w.Header().Set("Location", strings.ReplaceAll(in, "INSIDE", host))
			w.WriteHeader(302)
			io.WriteString(w, "http://"+host)
		})
		res, body := proxyDo(t, "GET", front.URL+"/mdman/here", nil)
		status := 302
		if want == "" {
			status = 502
		}
		if res.StatusCode != status || res.Header.Get("Location") != want || strings.Contains(body, "http://") {
			t.Errorf("%q → %d %q %q", in, res.StatusCode, res.Header.Get("Location"), body)
		}
	}
}

func TestProxyRefuses(t *testing.T) {
	called := false
	service := func(w http.ResponseWriter, r *http.Request) { called = true }
	plain, socket := proxyPair(t, "", false, nil, service), proxyPair(t, "", true, nil, service)
	for _, c := range []struct {
		name, method, address string
		header                http.Header
		status                int
	}{
		{"WS 아닌 곳의 websocket", "GET", plain.URL, http.Header{"Connection": {"Upgrade"}, "Upgrade": {"websocket"}}, 400},
		{"h2c", "GET", plain.URL, http.Header{"Connection": {"Upgrade"}, "Upgrade": {"h2c"}}, 400},
		{"Upgrade만", "GET", plain.URL, http.Header{"Upgrade": {"h2c"}}, 400},
		{"WS에 h2c", "GET", socket.URL, http.Header{"Connection": {"Upgrade"}, "Upgrade": {"h2c"}}, 400},
		{"WS에 일반 요청", "GET", socket.URL, http.Header{}, 400},
		{"WS에 POST", "POST", socket.URL, http.Header{"Connection": {"Upgrade"}, "Upgrade": {"websocket"}}, 400},
		{"서비스 워커", "GET", plain.URL, http.Header{"Service-Worker": {"script"}}, 403},
		{"서비스 워커 목적", "GET", plain.URL, http.Header{"Sec-Fetch-Dest": {"serviceworker"}}, 403},
		{"TRACE", "TRACE", plain.URL, http.Header{}, 405},
	} {
		if res, _ := proxyDo(t, c.method, c.address+"/x/", c.header); res.StatusCode != c.status {
			t.Errorf("%s: %d", c.name, res.StatusCode)
		}
	}
	if called {
		t.Error("거절한 요청이 서비스에 닿음")
	}
}

func TestProxyBadTargetAndSilence(t *testing.T) {
	var logged bytes.Buffer
	before := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(before)
	for _, address := range []string{"ftp://a", "http://", "http://u:p@a", "http://a/base", "http://127.0.0.1:1"} {
		target, _ := url.Parse(address)
		w := httptest.NewRecorder()
		proxyService(w, httptest.NewRequest("GET", "/secret-path?key=secret", nil), target, "a@example.com", "", false)
		if w.Code != 502 || strings.Contains(w.Body.String(), "127.0.0.1") {
			t.Errorf("%s: %d %q", address, w.Code, w.Body)
		}
	}
	if logged.Len() != 0 {
		t.Errorf("기록이 남음: %s", &logged)
	}
}

// TestProxySocketCancel은 양방향 전달과, 맥락을 거두면 양쪽 연결이 끊기는 것을 본다.
// half는 서비스가 보내기를 먼저 끝낸 연결이다.
func TestProxySocketCancel(t *testing.T) {
	for name, half := range map[string]bool{"열린 연결": false, "반만 닫힌 연결": true} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			closed := make(chan struct{})
			front := proxyPair(t, "gozhip", true, ctx, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Upgrade") != "websocket" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Tongmun-Email") != "a@example.com" {
					t.Error("연결 요청의 헤더가 틀림")
				}
				conn, rw, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: ok\r\nSet-Cookie: a=1\r\n\r\n")
				line, _ := rw.ReadString('\n')
				io.WriteString(conn, line)
				if half {
					conn.(*net.TCPConn).CloseWrite()
				}
				io.Copy(io.Discard, rw)
				close(closed)
			})
			conn, err := net.Dial("tcp", strings.TrimPrefix(front.URL, "http://"))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			io.WriteString(conn, "GET /ws/gozhip HTTP/1.1\r\nHost: tm.example\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Key: k\r\nCookie: s=1\r\n\r\n")
			in := bufio.NewReader(conn)
			res, err := http.ReadResponse(in, nil)
			if err != nil || res.StatusCode != 101 || res.Header.Get("Set-Cookie") != "" || res.Header.Get("Sec-Websocket-Accept") != "ok" {
				t.Fatalf("%v %v", res, err)
			}
			io.WriteString(conn, "안녕\n")
			if line, err := in.ReadString('\n'); err != nil || line != "안녕\n" {
				t.Fatalf("%q %v", line, err)
			}
			select {
			case <-closed:
				t.Fatal("거두기 전에 끊김")
			case <-time.After(100 * time.Millisecond):
			}
			cancel()
			select {
			case <-closed:
			case <-time.After(3 * time.Second):
				t.Fatal("서비스 쪽이 끊기지 않음")
			}
			// 브라우저 쪽도 완전히 닫혔으면 쓰기가 곧 실패한다.
			for i := 0; ; i++ {
				if _, err := conn.Write([]byte("x")); err != nil {
					break
				}
				if i == 100 {
					t.Fatal("브라우저 쪽이 끊기지 않음")
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func TestProxyStreamCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	front := proxyPair(t, "", false, ctx, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: 1\n\n")
		http.NewResponseController(w).Flush()
		<-r.Context().Done()
		close(done)
	})
	res, err := http.Get(front.URL + "/api/x/events")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if line, err := bufio.NewReader(res.Body).ReadString('\n'); err != nil || line != "data: 1\n" {
		t.Fatalf("%q %v", line, err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("흐름이 끊기지 않음")
	}
}
