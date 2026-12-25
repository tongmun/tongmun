package broker

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func (s *secured) roleFixture(t *testing.T) {
	ca := newAuthority(t)
	crt := ca.issue(func(c *x509.Certificate) { c.Subject.CommonName = "tongmun"; c.DNSNames = []string{"tongmun"} })
	server := ca.issue(func(c *x509.Certificate) {
		c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		c.IPAddresses = []net.IP{net.IPv4(127, 0, 0, 1)}
	})
	key, err := x509.MarshalPKCS8PrivateKey(crt.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, kind string, data []byte) string {
		p := filepath.Join(s.dir, name)
		if kind != "" {
			data = pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data})
		}
		if err := os.WriteFile(p, data, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, spec := range map[string]string{
		"frontman": "GET / RootPage GET /front FrontPage GET /front/ FrontSlashPage GET /api/front/home Home",
		"pushman":  "GET /pushman/ ManagePage GET /api/pushman/repos ListRepos PUT /api/pushman/policy SavePolicy",
		"office":   "GET /office/ Office", "msgman": "GET /msgman/ Msg", "erp": "GET /erp/ ERP GET /api/erp/orders Orders",
		"trman":   "POST /api/trman/change Change",
		"tongmun": "GET /v1/whoami Whoami POST /v1/files StartFile GET /v1/files/{id} GetFile PUT /v1/files/content WriteFile POST /v1/files/content ReadFile POST /v1/files/complete CompleteFile POST /v1/files/download DownloadFile",
	} {
		var ops []map[string]string
		for parts := strings.Fields(spec); len(parts) > 0; parts = parts[3:] {
			ops = append(ops, map[string]string{"method": parts[0], "path": parts[1], "operation_id": parts[2]})
		}
		data, _ := json.Marshal(map[string]any{"schema": "yongol-authz/v1", "service": name, "operations": ops})
		write(name+".json", "", data)
	}
	s.calls = new(atomic.Int64)
	s.versions = new(atomic.Int64)
	s.lastTrace = new(atomic.Value)
	auth := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/v1/version" {
			s.versions.Add(1)
			v := 1
			if raw, err := os.ReadFile(filepath.Join(s.dir, "role-response")); err == nil && string(raw) == "deny" {
				v = 2
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"version": v})
			return
		}
		var q roleCheck
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		if r.Method != "POST" || r.URL.RequestURI() != "/v1/authorize" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || d.Decode(&q) != nil || !q.Conditions || len(q.Paths) != 0 || q.ID == "" || q.Session == "" || q.Action == "" || q.Resource == "" || q.Actor == "" || q.Actor == "forged" || strings.HasPrefix(q.Actor, "frontier/") != (q.Grantor != "") {
			t.Error("인가 요청 계약 불일치")
			w.WriteHeader(400)
			return
		}
		decision := "allow"
		s.calls.Add(1)
		s.lastTrace.Store(q.ID)
		if raw, err := os.ReadFile(filepath.Join(s.dir, "role-response")); err == nil {
			decision = string(raw)
		}
		if decision == "unavailable" {
			w.WriteHeader(503)
			return
		}
		if decision == "listOnly" {
			decision = "deny"
			if q.Action == "CommandSet" {
				decision = "allow"
			}
		}

		w.Header().Set("Content-Type", "application/json")
		if q.ID != r.Header.Get(traceHeader) || len(q.ID) != 32 || q.ID == strings.Repeat("a", 32) {
			t.Error("trace mismatch")
		}
		if decision == "wrong" {
			decision = "allow"
			q.ID = "wrong"
		}
		result := map[string]any{"decision": decision, "request_id": q.ID, "trace": []string{"test"}, "version": 1}
		if decision == "allow" {
			result["valid_until"] = time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)
		}
		json.NewEncoder(w).Encode(result)
	}))
	auth.TLS = &tls.Config{Certificates: []tls.Certificate{server}, ClientCAs: ca.pool(), ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS13}
	auth.StartTLS()
	t.Cleanup(auth.Close)
	s.env = append(s.env, "TONGMUN_ROLEMAN_URL="+auth.URL+"/v1/authorize", "TONGMUN_ROLEMAN_CA="+write("role.ca", "CERTIFICATE", ca.cert.Raw), "TONGMUN_ROLEMAN_CERT="+write("role.crt", "CERTIFICATE", crt.Certificate[0]), "TONGMUN_ROLEMAN_KEY="+write("role.key", "PRIVATE KEY", key), "TONGMUN_ROLEMAN_ROUTES="+s.dir)
}
func (s secured) roleDecision(t *testing.T, v string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, "role-response"), []byte(v), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRoleOperation(t *testing.T) {
	s := secure(t)
	g := roleGate{routes: s.dir}
	for _, tc := range []struct{ name, method, path, want string }{
		{"front", "GET", "/", "RootPage"}, {"front", "GET", "/front", "FrontPage"}, {"front", "GET", "/front/", "FrontSlashPage"},
		{"frontman", "GET", "/", ""}, {"front", "POST", "/api/front/home", ""}, {"erp", "GET", "/api/front/home", ""},
		{"tongmun", "GET", "/v1/files/abc", "GetFile"}, {"tongmun", "GET", "/v1/files/", ""}, {"tongmun", "GET", "/v1/files/a/b", ""},
		{"tongmun", "PUT", "/v1/files/content", "WriteFile"}, {"tongmun", "POST", "/v1/files/content", "ReadFile"},
	} {
		if got := g.operation(tc.name, tc.method, tc.path); got != tc.want {
			t.Fatal(tc, got)
		}
	}
}

func TestRoleUnavailable(t *testing.T) {
	var g *roleGate
	if g.check(t.Context(), roleCheck{}) != 503 {
		t.Fatal("missing configuration")
	}
	s := secure(t)
	for _, pair := range s.env {
		key, value, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(key, "TONGMUN_ROLEMAN_") {
			t.Setenv(key, value)
		}
	}
	g = roleSettings()
	if g == nil {
		t.Fatal("configuration")
	}
	a := credential{owner: "two@example.org", principal: "u2", hash: "synthetic", revision: "123"}
	q := a.role("desk", "Whoami")
	if q.Actor != "frontier/desk" || q.Session != "approval/desk/123" || q.Grantor != "two@example.org" || !q.Conditions {
		t.Fatal("frontier")
	}
	q.Conditions = false
	if g.check(t.Context(), q) != 403 {
		t.Fatal("conditions")
	}
	t.Setenv("TONGMUN_ROLEMAN_KEY", "")
	if roleSettings() != nil {
		t.Fatal("partial configuration")
	}
}

func TestDeviceApproval(t *testing.T) {
	db := store(t)
	s := secure(t)
	s.start(t, db)
	key := grant(t, db, "phoneman", []string{"phoneman.photo.created"}, []string{})
	check := func(key, kind string, status int) {
		t.Helper()
		got, raw := s.call(t, "GET", "/v1/whoami", key, "")
		if got != status {
			t.Fatal(got, status)
		}
		if got != 200 {
			return
		}
		var data struct {
			Actor string `json:"actor_kind"`
		}
		if json.Unmarshal([]byte(raw), &data) != nil || data.Actor != kind {
			t.Fatal("actor_kind", data.Actor)
		}
	}
	check(key, "frontier", 200)
	do(t, db, `INSERT INTO tongmun.device_approvals(instance,owner,token_hash,approval_revision,expires_at)
	SELECT instance,owner,token_hash,xmin::text,now()+interval '1 hour' FROM tongmun.approvals WHERE instance='phoneman'`)
	check(key, "tomun", 200)
	a := credential{hash: digest([]byte(key))}
	id, err := a.initial(t.Context(), db)
	if err != nil || id != "phoneman" {
		t.Fatal("기기 인증 실패")
	}
	q := a.role(id, "connect")
	if q.Actor != "tomun/phoneman" || q.Grantor != "" || !q.Conditions {
		t.Fatal("기기와 위임 키 분류 불일치")
	}
	do(t, db, "UPDATE tongmun.device_approvals SET revoked_at=now()")
	if id, err := a.identity(t.Context(), db); err != nil || id != "" {
		t.Fatal("기기 회수 미반영")
	}
	check(key, "", 401)
	do(t, db, "UPDATE tongmun.device_approvals SET revoked_at=NULL,expires_at=now()-interval '1 hour'")
	check(key, "", 401)
	do(t, db, "UPDATE tongmun.device_approvals SET expires_at=now()+interval '1 hour',owner='other'")
	check(key, "", 401)
	do(t, db, "UPDATE tongmun.device_approvals SET owner='u1'")
	check(key, "tomun", 200)
	next := testKey("replacement")
	do(t, db, "UPDATE tongmun.approvals SET token_hash=$1 WHERE instance='phoneman'", digest([]byte(next)))
	check(key, "", 401)
	check(next, "", 401)
}

func TestRoleLease(t *testing.T) {
	s := secure(t)
	for _, pair := range s.env {
		key, value, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(key, "TONGMUN_ROLEMAN_") {
			t.Setenv(key, value)
		}
	}
	g := roleSettings()
	l := &roleLease{trace: requestTrace(t.Context())}
	q := roleCheck{lease: l, Actor: "one@example.org", Session: "test", Action: "connect", Resource: "route/erp", Conditions: true}
	if g.check(t.Context(), q) != 200 {
		t.Fatal("initial")
	}
	for i := 0; i < 100; i++ {
		if !g.current(t.Context(), l, q) {
			t.Fatal(i)
		}
	}
	if s.calls.Load() != 1 || s.versions.Load() != 1 {
		t.Fatal("repeated decisions", s.calls.Load(), s.versions.Load())
	}
	l.renew = time.Now()
	if !g.current(t.Context(), l, q) || s.calls.Load() != 2 {
		t.Fatal("renew")
	}
	l.until = time.Now()
	if g.current(t.Context(), l, q) {
		t.Fatal("expired")
	}
}
