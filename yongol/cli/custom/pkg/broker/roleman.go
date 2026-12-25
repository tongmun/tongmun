package broker

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"tongmun/internal/oplog"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"
	"tongmun/internal/apikey"
	"tongmun/internal/async"
)

type roleGate struct {
	pins      map[string]string
	versionMu sync.Mutex
	versionAt time.Time
	version   int64
	leaf      *x509.Certificate
	endpoint  string
	client    *http.Client
	routes    string
}

const traceHeader = "X-Tongmun-Trace-Id"

type proxyTrace struct{}

func requestTrace(ctx context.Context) string {
	if id := oplog.TraceID(ctx); id != "" {
		return id
	}
	var b [16]byte
	for b == [16]byte{} {
		rand.Read(b[:])
	}
	return hex.EncodeToString(b[:])
}

// 인가 결과는 다른 연결과 공유하지 않는다. 같은 통문 프로세스에서 정책 판만 공유한다.
type roleLease struct {
	trace, action string
	version       int64
	until, renew  time.Time
}

func (g *roleGate) policyVersion() int64 {
	g.versionMu.Lock()
	defer g.versionMu.Unlock()
	if time.Since(g.versionAt) < recheck {
		return g.version
	}
	g.versionAt = time.Now()
	g.version = 0
	ctx, cancel := context.WithTimeout(context.Background(), recheck)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(g.endpoint, "/authorize")+"/version", nil)
	if err != nil {
		return 0
	}
	raw, status := g.exchange(req)
	var values map[string]int64
	if status != 200 || !roleJSON(raw, &values) || len(values) != 1 || values["version"] <= 0 {
		return 0
	}
	g.version = values["version"]
	return g.version
}

func (g *roleGate) current(ctx context.Context, l *roleLease, q roleCheck) bool {
	if g == nil || l == nil || !time.Now().Before(l.until) || !q.Conditions {
		return false
	}
	v := g.policyVersion()
	if v <= 0 || v < l.version || !time.Now().Before(l.until) {
		return false
	}
	if v == l.version && time.Now().Before(l.renew) {
		return true
	}
	q.lease = l
	return g.check(ctx, q) == 200 && l.version >= v
}

type roleCheck struct {
	lease      *roleLease
	Grantor    string   `json:"grantor,omitempty"`
	ID         string   `json:"request_id"`
	Actor      string   `json:"actor"`
	Session    string   `json:"session"`
	Resource   string   `json:"resource"`
	Action     string   `json:"action"`
	Paths      []string `json:"paths"`
	Conditions bool     `json:"conditions_ok"`
}

func roleSettings() *roleGate {
	endpoint := os.Getenv("TONGMUN_ROLEMAN_URL")
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.RequestURI() != "/v1/authorize" || u.User != nil || u.Fragment != "" {
		return nil
	}
	ip := net.ParseIP(u.Hostname())
	if u.Host != "roleman.roleman.svc:8443" && (ip == nil || !ip.IsLoopback() || u.Port() == "") {
		return nil
	}
	ca, err := os.ReadFile(os.Getenv("TONGMUN_ROLEMAN_CA"))
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(ca) {
		return nil
	}
	pair, err := tls.LoadX509KeyPair(os.Getenv("TONGMUN_ROLEMAN_CERT"), os.Getenv("TONGMUN_ROLEMAN_KEY"))
	if err != nil {
		return nil
	}
	leaf := pair.Leaf
	if leaf == nil || leaf.Subject.CommonName != "tongmun" || len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != "tongmun" {
		return nil
	}
	tr := &http.Transport{DisableCompression: true, IdleConnTimeout: 30 * time.Second, DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		asked := false
		d := tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { asked = true; return &pair, nil }}}
		conn, err := d.DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		if !asked {
			conn.Close()
			return nil, invalid
		}
		return conn, nil
	}}
	return &roleGate{leaf: leaf, endpoint: endpoint, client: &http.Client{Transport: tr, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, routes: os.Getenv("TONGMUN_ROLEMAN_ROUTES")}
}

func roleJSON(data []byte, v any) bool {
	if !utf8.Valid(data) || unique(json.NewDecoder(bytes.NewReader(data)), 0) != nil {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}

// 인가 서비스에는 통문이 확인한 신원과 작업만 보낸다. 원 요청의 헤더, 쿼리, 본문은 복사하지 않는다.
func (g *roleGate) check(ctx context.Context, q roleCheck) int {
	if g == nil || g.leaf == nil || time.Now().Before(g.leaf.NotBefore) || !time.Now().Before(g.leaf.NotAfter) {
		return 503
	}
	if !q.Conditions || q.Actor == "" || q.Session == "" || q.Action == "" || q.Resource == "" {
		return 403
	}
	q.ID = requestTrace(ctx)
	if q.lease != nil {
		q.ID = q.lease.trace
	}
	q.Paths = []string{}
	data, err := json.Marshal(q)
	if err != nil {
		return 503
	}
	req, err := http.NewRequestWithContext(ctx, "POST", g.endpoint, bytes.NewReader(data))
	if err != nil {
		return 503
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(traceHeader, q.ID)
	raw, status := g.exchange(req)
	if status != 200 {
		return status
	}
	var result struct {
		ID       string   `json:"request_id"`
		Decision string   `json:"decision"`
		Version  int64    `json:"version"`
		Until    string   `json:"valid_until"`
		Trace    []string `json:"trace"`
	}
	var fields map[string]json.RawMessage
	if !roleJSON(raw, &result) || json.Unmarshal(raw, &fields) != nil || fields["request_id"] == nil || fields["decision"] == nil || fields["version"] == nil || fields["trace"] == nil || result.ID != q.ID || result.Version < 1 || len(result.Trace) == 0 {
		return 503
	}
	for _, step := range result.Trace {
		if strings.TrimSpace(step) == "" {
			return 503
		}
	}
	switch result.Decision {
	case "allow":
		until, e := time.Parse(time.RFC3339Nano, result.Until)
		if e != nil || len(fields) != 5 || fields["valid_until"] == nil || !time.Now().Before(until) {
			return 503
		}
		if max := time.Now().Add(time.Minute); until.After(max) {
			until = max
		}
		if q.lease != nil {
			q.lease.version = result.Version
			g.versionMu.Lock()
			if g.version < result.Version {
				g.versionAt = time.Time{}
			}
			g.versionMu.Unlock()
			q.lease.until = until
			q.lease.renew = time.Now().Add(55 * time.Second)
			q.lease.action = q.Action
		}
		return 200
	case "deny", "insufficient":
		return 403
	default:
		return 503
	}
}

func (g *roleGate) exchange(req *http.Request) ([]byte, int) {
	if g == nil || g.leaf == nil || time.Now().Before(g.leaf.NotBefore) || !time.Now().Before(g.leaf.NotAfter) {
		return nil, 503
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, 503
	}
	defer resp.Body.Close()
	if resp.TLS == nil || len(resp.TLS.VerifiedChains) == 0 {
		return nil, 503
	}
	for _, cert := range resp.TLS.VerifiedChains[0] {
		if !time.Now().Before(cert.NotAfter) {
			return nil, 503
		}
	}
	if resp.StatusCode == 403 {
		return nil, 403
	}
	typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != 200 || typ != "application/json" {
		return nil, 503
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil || len(raw) > 65536 {
		return nil, 503
	}
	return raw, 200
}

// 산출물에 등록된 경로만 허용한다. 정적 경로가 템플릿보다 우선하며 모호한 일치는 거절한다.
func (g *roleGate) operation(name, method, path string) string {
	return g.matchOperation(name, method, path, true)
}

func (g *roleGate) matchOperation(name, method, path string, templates bool) string {
	if g == nil || !filepath.IsAbs(g.routes) || !serviceName.MatchString(name) || name == "frontman" {
		return ""
	}
	if name == "front" {
		name = "frontman"
	}
	file, err := os.Open(filepath.Join(g.routes, name+".json"))
	if err != nil {
		return ""
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	if pin := g.pins[name]; pin != "" && "sha256:"+digest(raw) != pin {
		return ""
	}
	var doc struct {
		Schema     string `json:"schema"`
		Service    string `json:"service"`
		Operations []struct {
			Method string `json:"method"`
			Path   string `json:"path"`
			ID     string `json:"operation_id"`
		} `json:"operations"`
	}
	if err != nil || len(raw) > 1<<20 || !roleJSON(raw, &doc) || doc.Schema != "yongol-authz/v1" || doc.Service != name {
		return ""
	}
	exact, template := "", ""
	matches := 0
	for _, op := range doc.Operations {
		if op.Method != method {
			continue
		}
		if op.ID == "" || op.ID == "connect" {
			return ""
		}
		if op.Path == path {
			if exact != "" {
				return ""
			}
			exact = op.ID
			continue
		}
		if templates && templateMatch(op.Path, path) {
			matches++
			template = op.ID
		}
	}
	if exact != "" {
		return exact
	}
	if matches != 1 {
		return ""
	}
	return template
}
func templateMatch(pattern, path string) bool {
	a, b := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(a) != len(b) {
		return false
	}
	for i, p := range a {
		if p == b[i] {
			continue
		}
		if len(p) < 3 || p[0] != '{' || p[len(p)-1] != '}' || strings.ContainsAny(p[1:len(p)-1], "{}") || b[i] == "" {
			return false
		}
	}
	return true
}

// 승인 행의 현재 수명에만 유효한 식별자다. 비밀 키와 인증서는 전송하지 않는다.
func (a credential) role(id, action string) roleCheck {
	q := roleCheck{lease: a.lease, Action: action, Resource: "route/tongmun", Session: "approval/" + id + "/" + a.revision}
	valid := id != "" && a.revision != "" && a.principal != ""
	if a.cert != "" {
		q.Actor = "tomun/" + id
		q.Conditions = valid && a.uri != "" && a.hash == "" && time.Now().Before(a.until)
		return q
	}
	if a.deviceRevision != "" {
		q.Actor = "tomun/" + id
		q.Conditions = valid && a.hash != "" && a.owner != ""
		return q
	}
	q.Actor = "frontier/" + id
	q.Grantor = serviceActor(a.owner)
	q.Conditions = valid && a.hash != "" && a.owner != ""
	return q
}

func (g *roleGate) connect(ctx context.Context, id string, a credential) error {
	action := "connect"
	if a.cert == "" && a.deviceRevision == "" {
		action = "connectFrontier"
	}
	switch g.check(ctx, a.role(id, action)) {
	case 200:
		return nil
	case 403:
		return &async.Refusal{Status: 403, Code: "forbidden"}
	default:
		return &async.Refusal{Status: 503, Code: "unavailable"}
	}
}

func (g *roleGate) keyAPI(db *pgxpool.Pool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if !strings.HasPrefix(p, "/v1/") || p == "/v1/login" || strings.HasPrefix(p, "/v1/login/") || p == "/v1/messages" || p == "/v1/deliveries" || p == "/v1/deliveries/ack" {
			next.ServeHTTP(w, r)
			return
		}
		if !cleanWebPath(r.URL) {
			w.WriteHeader(400)
			return
		}
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		hash, valid := apikey.Hash(key)
		if !ok || !valid || len(r.Header.Values("Authorization")) != 1 {
			w.WriteHeader(401)
			return
		}
		a := credential{hash: hash}
		id, err := a.initial(r.Context(), db)
		if err != nil || g == nil {
			w.WriteHeader(503)
			return
		}
		if id == "" {
			w.WriteHeader(401)
			return
		}
		action := g.operation("tongmun", r.Method, p)
		if status := g.check(r.Context(), a.role(id, action)); status != 200 {
			w.WriteHeader(status)
			return
		}
		// 인가 중 승인 버전이 바뀌었으면 새 버전으로 대신 진행하지 않는다.
		current, err := a.identity(r.Context(), db)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		if current != id {
			w.WriteHeader(401)
			return
		}
		next.ServeHTTP(w, r)
	})
}
