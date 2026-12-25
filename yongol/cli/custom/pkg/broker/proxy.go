package broker

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

// 헤더는 양쪽 모두 적힌 것만 넘긴다. 적히지 않은 쿠키, 인증, Forwarded, X-Tongmun-*,
// 밑줄로 바꿔 쓴 이름, 내부 서버의 표시는 모두 빠진다.
var (
	proxyRequestHeaders = []string{
		"Accept", "Accept-Encoding", "Accept-Language", "Cache-Control", "Content-Encoding",
		"Content-Language", "Content-Type", "Idempotency-Key", "If-Match", "If-Modified-Since",
		"If-None-Match", "If-Range", "If-Unmodified-Since", "Last-Event-Id", "Origin", "Pragma",
		"Range", "Sec-Fetch-Dest", "Sec-Fetch-Mode", "Sec-Fetch-Site", "Sec-Fetch-User",
		"User-Agent", "X-Csrf-Token", "X-Requested-With",
	}
	proxySocketRequestHeaders = []string{
		"Connection", "Upgrade", "Sec-Websocket-Extensions", "Sec-Websocket-Key",
		"Sec-Websocket-Protocol", "Sec-Websocket-Version",
	}
	proxyResponseHeaders = []string{
		"Accept-Ranges", "Allow", "Cache-Control", "Content-Disposition", "Content-Encoding",
		"Content-Language", "Content-Length", "Content-Range", "Content-Security-Policy",
		"Content-Type", "Cross-Origin-Embedder-Policy", "Cross-Origin-Opener-Policy", "Date",
		"Etag", "Expires", "Last-Modified", "Permissions-Policy", "Referrer-Policy",
		"Retry-After", "Vary",
	}
	proxySocketResponseHeaders = []string{
		"Connection", "Upgrade", "Sec-Websocket-Accept", "Sec-Websocket-Extensions",
		"Sec-Websocket-Protocol",
	}
)

// proxyPolicy는 서비스의 CSP에 하나 더 붙인다. 브라우저는 둘을 모두 지키므로 서비스의 CSP는 느슨해지지 않는다.
// script-src와 style-src를 말하지 않아 인라인 자산도 끊지 않는다.
const proxyPolicy = "base-uri 'self'; object-src 'none'; frame-ancestors 'none'"

var errProxyResponse = errors.New("넘길 수 없는 응답입니다")

// proxyTransport는 환경 변수의 프록시를 쓰지 않는다. 등록된 목적지에 바로 닿는다.
var proxyTransport http.RoundTripper = quietTransport{&http.Transport{
	DialContext:            (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	TLSHandshakeTimeout:    5 * time.Second,
	ResponseHeaderTimeout:  60 * time.Second,
	IdleConnTimeout:        90 * time.Second,
	MaxIdleConnsPerHost:    16,
	MaxResponseHeaderBytes: 64 << 10,
	DisableCompression:     true,
}}

// quietTransport는 ReverseProxy가 맥락에 거는 추적을 떼어 낸다.
// 추적이 남으면 103 같은 중간 응답의 헤더가 ModifyResponse를 거치지 않고 나간다.
type quietTransport struct{ next http.RoundTripper }

func (t quietTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return t.next.RoundTrip(r.WithContext(quietContext{r.Context()}))
}

// quietContext는 취소와 시한만 물려준다.
type quietContext struct{ context.Context }

func (quietContext) Value(any) any { return nil }

// proxySocket은 맥락이 끝나면 브라우저 쪽 연결도 끊는다. ReverseProxy는 서비스 쪽만 끊어,
// 서비스가 먼저 닫은 연결은 브라우저가 닫을 때까지 남는다.
type proxySocket struct {
	http.ResponseWriter
	ctx context.Context
}

func (s proxySocket) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s proxySocket) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(s.ResponseWriter).Hijack()
	if err == nil {
		context.AfterFunc(s.ctx, func() { conn.Close() })
	}
	return conn, rw, err
}

// proxyBody는 본문 뒤에 붙는 트레일러를 버린다.
type proxyBody struct {
	io.ReadCloser
	response *http.Response
}

func (b proxyBody) Close() error {
	err := b.ReadCloser.Close()
	b.response.Trailer = nil
	return err
}

// proxyService는 권한, Origin, 주소를 이미 확인한 요청을 등록된 목적지로 넘긴다.
// 목적지는 scheme과 host만 쓰고 경로는 받은 그대로 둔다. 경로와 오류는 기록하지 않는다.
func proxyService(w http.ResponseWriter, r *http.Request, target *url.URL, email, services string, ws bool) {
	if target == nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" ||
		target.User != nil || (target.Path != "" && target.Path != "/") || email == "" {
		proxyRefuse(w, http.StatusBadGateway)
		return
	}
	if r.Method == http.MethodConnect || r.Method == http.MethodTrace {
		proxyRefuse(w, http.StatusMethodNotAllowed)
		return
	}
	if ws != proxyUpgrades(r.Header) || ws && (r.Method != http.MethodGet || !proxyWebSocket(r.Header)) {
		proxyRefuse(w, http.StatusBadRequest)
		return
	}
	// 서비스 워커는 등록한 화면이 닫힌 뒤에도 같은 출처의 요청을 가로챈다.
	if len(r.Header.Values("Service-Worker")) > 0 || strings.EqualFold(r.Header.Get("Sec-Fetch-Dest"), "serviceworker") {
		proxyRefuse(w, http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	if ws {
		w = proxySocket{w, ctx}
	}
	proxy := httputil.ReverseProxy{
		Transport: proxyTransport,
		ErrorLog:  log.New(io.Discard, "", 0),
		Rewrite: func(p *httputil.ProxyRequest) {
			in := p.Out.URL
			p.Out.URL = &url.URL{Scheme: target.Scheme, Host: target.Host, Path: in.Path, RawPath: in.RawPath,
				RawQuery: in.RawQuery, ForceQuery: in.ForceQuery}
			// 서비스도 Origin과 Host를 견줄 수 있게 받은 Host를 둔다.
			p.Out.Host = r.Host
			p.Out.Trailer = nil
			p.Out.Header = proxyPick(p.Out.Header, proxyRequestHeaders)
			if ws {
				for k, v := range proxyPick(r.Header, proxySocketRequestHeaders) {
					p.Out.Header[k] = v
				}
				p.Out.Header.Set("Connection", "Upgrade")
				p.Out.Header.Set("Upgrade", "websocket")
			}
			p.Out.Header.Set("X-Tongmun-Email", email)
			if origin, ok := r.Context().Value(localOrigin{}).(string); ok {
				p.Out.Header.Set("X-Tongmun-Local-Origin", origin)
			}
			if trace, _ := r.Context().Value(proxyTrace{}).(string); trace != "" {
				p.Out.Header.Set(traceHeader, trace)
			}
			if services != "" {
				p.Out.Header.Set("X-Tongmun-Services", services)
			}
		},
		ModifyResponse: func(res *http.Response) error { return proxyResponse(w, r, res, target, ws) },
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			proxyRefuse(w, http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r.WithContext(ctx))
}

func proxyRefuse(w http.ResponseWriter, status int) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, http.StatusText(status), status)
}

func proxyPick(from http.Header, names []string) http.Header {
	to := http.Header{}
	for _, k := range names {
		if v := from.Values(k); len(v) > 0 {
			to[http.CanonicalHeaderKey(k)] = append([]string(nil), v...)
		}
	}
	return to
}

// proxyUpgrades는 요청이 프로토콜을 바꾸려 하는지 본다. 한쪽 헤더만 있어도 그렇게 본다.
func proxyUpgrades(h http.Header) bool {
	return len(h.Values("Upgrade")) > 0 || proxyConnectionUpgrade(h)
}

func proxyConnectionUpgrade(h http.Header) bool {
	for _, v := range h.Values("Connection") {
		for _, token := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	return false
}

func proxyWebSocket(h http.Header) bool {
	v := h.Values("Upgrade")
	return len(v) == 1 && strings.EqualFold(v[0], "websocket") && proxyConnectionUpgrade(h)
}

// proxyResponse는 서비스의 응답에서 넘길 것만 남긴다.
func proxyResponse(w http.ResponseWriter, r *http.Request, res *http.Response, target *url.URL, ws bool) error {
	from := res.Header
	if res.StatusCode == http.StatusSwitchingProtocols {
		if !ws || !proxyWebSocket(from) {
			return errProxyResponse
		}
		res.Header = proxyPick(from, proxySocketResponseHeaders)
		return nil
	}
	h := proxyPick(from, proxyResponseHeaders)
	if v := from.Values("Location"); len(v) > 0 {
		location, ok := proxyLocation(r, target, v)
		if !ok {
			return errProxyResponse
		}
		h.Set("Location", location)
	}
	// 옮김 응답의 본문에는 내부 주소가 링크로 들어 있곤 한다.
	if res.StatusCode >= 300 && res.StatusCode < 400 && res.StatusCode != http.StatusNotModified {
		res.Body.Close()
		res.Body, res.ContentLength = http.NoBody, 0
		h.Del("Content-Encoding")
		h.Set("Content-Length", "0")
	}
	h.Add("Content-Security-Policy", proxyPolicy)
	h.Set("Cache-Control", proxyCache(h.Values("Cache-Control")))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("X-Frame-Options", "DENY")
	// 통문이나 서비스가 no-referrer로 정했으면 그대로 둔다.
	if h.Get("Referrer-Policy") != "no-referrer" && w.Header().Get("Referrer-Policy") != "no-referrer" {
		h.Set("Referrer-Policy", "same-origin")
	} else {
		h.Set("Referrer-Policy", "no-referrer")
	}
	// 비워 두면 net/http가 본문을 보고 text/html로 정할 수 있다.
	if h.Get("Content-Type") == "" && res.StatusCode != http.StatusNoContent && res.StatusCode != http.StatusNotModified {
		h.Set("Content-Type", "application/octet-stream")
	}
	// ReverseProxy는 헤더를 덧붙인다. 앞에서 정해 둔 같은 헤더와 겹치지 않게 한다. CSP는 겹쳐야 둘 다 지켜진다.
	for k := range h {
		if k != "Content-Security-Policy" {
			w.Header().Del(k)
		}
	}
	res.Header, res.Trailer = h, nil
	res.Body = proxyBody{res.Body, res}
	return nil
}

// proxyLocation은 같은 출처 안의 경로만 돌려준다. 내부 주소는 경로로 바꾸고 바깥 주소는 거절한다.
func proxyLocation(r *http.Request, target *url.URL, values []string) (string, bool) {
	if len(values) != 1 {
		return "", false
	}
	to, err := url.Parse(values[0])
	if err != nil {
		return "", false
	}
	base := &url.URL{Scheme: target.Scheme, Host: target.Host, Path: r.URL.Path, RawPath: r.URL.RawPath, RawQuery: r.URL.RawQuery}
	to = base.ResolveReference(to)
	if (to.Scheme != "http" && to.Scheme != "https") || to.Opaque != "" || to.User != nil ||
		(!strings.EqualFold(to.Host, target.Host) && !strings.EqualFold(to.Host, r.Host)) {
		return "", false
	}
	if to.Path == "" {
		to.Path = "/"
	}
	if !strings.HasPrefix(to.Path, "/") || strings.HasPrefix(to.Path, "//") || strings.HasPrefix(to.Path, `/\`) {
		return "", false
	}
	to.Scheme, to.Host = "", ""
	return to.String(), true
}

// proxyCache는 로그인한 사람의 응답이 여럿이 쓰는 캐시에 남지 않게 한다.
func proxyCache(values []string) string {
	kept := []string{"private"}
	for _, part := range strings.Split(strings.Join(values, ","), ",") {
		part = strings.TrimSpace(part)
		name, _, _ := strings.Cut(strings.ToLower(part), "=")
		switch name = strings.TrimSpace(name); name {
		case "", "public", "private", "s-maxage":
		default:
			kept = append(kept, part)
		}
	}
	if len(values) == 0 {
		kept = append(kept, "no-store")
	}
	return strings.Join(kept, ", ")
}
