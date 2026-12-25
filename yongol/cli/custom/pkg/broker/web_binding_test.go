package broker

import (
	"encoding/base64"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 임시 PostgreSQL에서 등록표와 TCP 수신 소켓만 대역으로 둔다.
func TestWebBinding(t *testing.T) {
	db := store(t)
	old := ownerAllowed
	ownerAllowed = func(string) bool { return true }
	defer func() { ownerAllowed = old }()
	local, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	_, port, _ := net.SplitHostPort(local.Addr().String())
	const owner = "one@example.org"
	const code = "12345678-1234-1234-1234-123456789abc"
	const doc = `{"schema":"yongol-authz/v1","service":"demo","operations":[{"method":"GET","path":"/demo/","operation_id":"View"}]}`
	dir := t.TempDir()
	file := filepath.Join(dir, "demo.json")
	if err := os.WriteFile(file, []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	hash := "sha256:" + strings.Repeat("a", 64)
	pin := "sha256:" + digest([]byte(doc))
	dynamic := webService{Name: "demo", Group: "MAN", Title: "Demo", Origin: "http://demo.demo.svc:" + port, Emails: []string{owner}, Web: &webRelease{Version: "1", Digest: hash, OpenAPI: hash, Policy: hash, Authz: pin}}
	front := webService{Name: "front", Group: "MAN", Title: "Front", Origin: "http://frontman.frontman.svc:8080", Emails: []string{owner}}
	raw, _ := json.Marshal([]webService{front, dynamic})
	b, err := browserConfig(string(raw), "https://gateway.test/v1/login")
	if err != nil {
		t.Fatal(err)
	}
	app := b.apps["demo"]
	if b.binding(t.Context(), app, false) != "" {
		t.Fatal("no DB")
	}
	b.observer = db
	b.roles = &roleGate{routes: dir, pins: map[string]string{"demo": pin}}
	app.target.Host = local.Addr().String()
	do(t, db, `CREATE SCHEMA trman;
 CREATE TABLE trman.web_receipts(name text,token uuid,observer text DEFAULT 'tongmun',confirmed boolean,PRIMARY KEY(name,observer));
 CREATE TABLE trman.desired(name text,token uuid,generation bigint,gate_ready boolean,role_ready boolean,version text,digest text,web jsonb,path text,api_path text,service text,expires_at timestamptz);
 CREATE VIEW trman.web_desired AS SELECT d.*, EXISTS(SELECT 1 FROM trman.web_receipts r WHERE r.name=d.name AND r.token=d.token AND confirmed AND observer='tongmun') route_ready FROM trman.desired d;`)
	do(t, db, `INSERT INTO trman.desired VALUES ('demo',$1,1,true,true,'1',$2,jsonb_build_object('port',$3::text::int,'openapi_sha256',$2::text,'policy_sha256',$2::text),'/demo/','/api/demo/','demo.demo.svc',now()+interval '50 seconds')`, code, hash, port)
	check := func(want bool) {
		t.Helper()
		items, err := base64.RawURLEncoding.DecodeString(b.listing(t.Context(), owner))
		if err != nil || strings.Contains(string(items), code) != want {
			t.Fatalf("unexpected listing want=%t", want)
		}
	}
	check(false)
	b.binding(t.Context(), app, true)
	check(true)
	do(t, db, "UPDATE trman.desired SET generation=2")
	check(false)
	do(t, db, "UPDATE trman.desired SET generation=1")
	if b.listing(t.Context(), "other@example.org") != base64.RawURLEncoding.EncodeToString([]byte("[]")) {
		t.Fatal("unlisted email")
	}
	for _, field := range []string{"gate_ready=false", "role_ready=false", "generation=0", "digest='other'", "version='2'", "web='{}'", "service='other'", "path='/other/'", "api_path='/api/other/'", "token=gen_random_uuid()", "expires_at=now()"} {
		do(t, db, "UPDATE trman.desired SET "+field)
		check(false)
		do(t, db, `UPDATE trman.desired SET gate_ready=true,role_ready=true,generation=1,version='1',digest=$2,web=jsonb_build_object('port',$3::text::int,'openapi_sha256',$2::text,'policy_sha256',$2::text),service='demo.demo.svc',path='/demo/',api_path='/api/demo/',token=$1,expires_at=now()+interval '50 seconds'`, code, hash, port)
		check(true)
	}
	if err := os.WriteFile(file, []byte(doc+" "), 0600); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := os.WriteFile(file, []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	local.Close()
	b.binding(t.Context(), app, true)
	check(false)
	do(t, db, "ALTER VIEW trman.web_desired RENAME TO offline")
	check(false)
}
