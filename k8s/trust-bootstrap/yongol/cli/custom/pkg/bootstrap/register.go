// Package bootstrap은 승인한 최초 관리자만 추가하며 기존 Secret은 변경하지 않는다.
package bootstrap

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"os"
	"strings"
	"time"

	tm "github.com/tangine/tangine/go/pkg/tangine"
)

var Funcs = tm.Registry{
	"Register": {Fn: Register, Usage: "in: {request: object}\nout: {}\n"},
}

var (
	errInput    = errors.New("최초 관리자 입력 또는 신뢰 자료를 확인하세요")
	errConflict = errors.New("기존 관리자 정보와 일치하지 않아 등록을 중단했습니다")
	errAccess   = errors.New("관리자 등록 상태를 확인할 수 없습니다")
)

type api struct {
	client        *http.Client
	origin, token string
}

type record struct {
	APIVersion string
	Kind       string
	Metadata   struct {
		Name, Namespace   string
		DeletionTimestamp *string
	}
	Type string
	Data map[string][]byte
}

// Register는 전용 Job의 환경과 투영한 클러스터 신원만 사용한다.
func Register(c tm.Context, _ tm.Backing) error {
	const mount = "/var/run/secrets/kubernetes.io/serviceaccount/"
	email := os.Getenv("TONGMUN_INIT_ADMIN")
	if !valid(email) {
		return errInput
	}
	if old, present := os.LookupEnv("TONGMUN_OIDC_ALLOWED_EMAILS"); present && old != email {
		return errConflict
	}
	ca, e := os.ReadFile(mount + "ca.crt")
	roots := x509.NewCertPool()
	if e != nil || !roots.AppendCertsFromPEM(ca) {
		return errInput
	}
	raw, e := os.ReadFile(mount + "token")
	token := strings.TrimSpace(string(raw))
	if e != nil || token == "" {
		return errInput
	}
	a := api{origin: "https://kubernetes.default.svc", token: token, client: &http.Client{
		Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}},
	}}
	defer a.client.CloseIdleConnections()
	return a.register(tm.GoContext(c), email)
}

func valid(email string) bool {
	addr, e := mail.ParseAddress(email)
	return e == nil && addr.Address == email && len(email) <= 254 && email == strings.ToLower(email) && !strings.ContainsAny(email, ",;<>\" \t\n\r")
}

func (a api) request(ctx context.Context, ns, email string, create bool) (bool, error) {
	method, path := http.MethodGet, a.origin+"/api/v1/namespaces/"+ns+"/secrets"
	name := ns + "-admins"
	var body []byte
	if create {
		method = http.MethodPost
		body, _ = json.Marshal(map[string]any{
			"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
			"metadata": map[string]string{"namespace": ns, "name": name},
			"data":     map[string][]byte{"emails": []byte(email)},
		})
	} else {
		path += "/" + name
	}
	req, e := http.NewRequestWithContext(ctx, method, path, bytes.NewReader(body))
	if e != nil {
		return false, errAccess
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Accept", "application/json")
	if create {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, e := a.client.Do(req)
	if e != nil {
		return false, errAccess
	}
	defer resp.Body.Close()
	if create {
		if resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusConflict {
			return false, nil
		}
		return false, errAccess
	}
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return false, errAccess
	}
	var r record
	raw, e := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if e != nil || len(raw) > 65536 || json.Unmarshal(raw, &r) != nil {
		return false, errAccess
	}
	if r.APIVersion != "v1" || r.Kind != "Secret" || r.Metadata.Name != name || r.Metadata.Namespace != ns || r.Metadata.DeletionTimestamp != nil || r.Type != "Opaque" || len(r.Data) != 1 || string(r.Data["emails"]) != email {
		return false, errConflict
	}
	return true, nil
}

func (a api) register(ctx context.Context, email string) error {
	if !valid(email) {
		return errInput
	}
	namespaces := []string{"tongmun", "trman"}
	exists := map[string]bool{}
	// 두 곳 모두 미리 대조해 기존 정보가 다르면 아무것도 만들지 않는다.
	for _, ns := range namespaces {
		ok, e := a.request(ctx, ns, email, false)
		if e != nil {
			return e
		}
		exists[ns] = ok
	}
	// 항상 통문을 먼저 확정한다. 경합과 부분 실패 후에도 같은 승인만 이어서 처리한다.
	for _, ns := range namespaces {
		if !exists[ns] {
			if _, e := a.request(ctx, ns, email, true); e != nil {
				return e
			}
		}
		ok, e := a.request(ctx, ns, email, false)
		if e != nil {
			return e
		}
		if !ok {
			return errAccess
		}
	}
	return nil
}
