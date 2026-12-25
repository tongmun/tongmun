package broker

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"tongmun/internal/apikey"
)

// 서비스가 게시한 읽기 작업과 그 배포판의 정적 OpenAPI 경로를 모두 확인한다.
type commandSet struct {
	Service  string        `json:"service"`
	Commands []commandSpec `json:"commands"`
}
type commandSpec struct {
	Operation  string            `json:"operationId"`
	Path       string            `json:"path"`
	Parameters []string          `json:"parameters"`
	Output     map[string]string `json:"output"`
}

var (
	commandID    = regexp.MustCompile("^[A-Za-z][A-Za-z0-9_]{0,63}$")
	commandField = regexp.MustCompile("^[a-z][a-z0-9_]{0,62}$")
	commandToken = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._+-]{0,62}$")
	privateField = regexp.MustCompile("(?i)token|secret|password|credential|approval|authorization|cookie|private|email|(^|_)key($|_)")
)

func (s commandSpec) valid(prefix string) bool {
	suffix, ok := strings.CutPrefix(s.Path, prefix+"/")
	if !ok || !serviceName.MatchString(suffix) || !commandID.MatchString(s.Operation) || s.Operation == "CommandSet" {
		return false
	}
	if s.Parameters == nil || len(s.Parameters) > 8 || len(s.Output) < 1 || len(s.Output) > 32 {
		return false
	}
	seen := map[string]bool{}
	for _, key := range s.Parameters {
		if !commandField.MatchString(key) || privateField.MatchString(key) || seen[key] {
			return false
		}
		seen[key] = true
	}
	for k, typ := range s.Output {
		if !commandField.MatchString(k) || privateField.MatchString(k) {
			return false
		}
		switch typ {
		case "string", "integer", "boolean", "datetime", "datetime?":
		default:
			return false
		}
	}
	return true
}

func (s commandSpec) arguments(raw string) (url.Values, bool) {
	q, err := url.ParseQuery(raw)
	if err != nil || len(raw) > 4096 || len(q) != len(s.Parameters) {
		return nil, false
	}
	for _, k := range s.Parameters {
		if len(q[k]) != 1 || !commandToken.MatchString(q.Get(k)) || strings.Contains(q.Get(k), keyPrefix) {
			return nil, false
		}
	}
	return q, true
}

func validValue(raw json.RawMessage, typ string) bool {
	if len(raw) == 0 {
		return false
	}
	if string(raw) == "null" {
		return typ == "datetime?"
	}
	switch typ {
	case "integer":
		var n int64
		return json.Unmarshal(raw, &n) == nil
	case "boolean":
		var b bool
		return json.Unmarshal(raw, &b) == nil
	case "datetime", "datetime?":
		var t time.Time
		return json.Unmarshal(raw, &t) == nil
	case "string":
		var v string
		return json.Unmarshal(raw, &v) == nil && (v == "" || commandToken.MatchString(v)) && !strings.Contains(v, keyPrefix)
	}
	return false
}

type commandRequest struct {
	b                     *browser
	app                   webService
	key                   credential
	instance, trace, host string
}

func (c commandRequest) allowed(ctx context.Context, op string) int {
	q := c.key.role(c.instance, op)
	q.lease = &roleLease{trace: c.trace}
	q.Resource = "route/" + c.app.Name
	q.Conditions = q.Conditions && c.app.permits(c.key.owner, false)
	return c.b.roles.check(ctx, q)
}

// 원 요청의 헤더, 본문, 쿠키와 인증키는 복사하지 않는다. 리디렉션도 따르지 않는다.
func (c commandRequest) read(ctx context.Context, path string, q url.Values, out any) int {
	a := c.key
	current, err := a.identity(ctx, c.b.db)
	if err != nil {
		return 503
	}
	if current != c.instance || a.owner != c.key.owner {
		return 401
	}
	if c.app.Web != nil && c.b.binding(ctx, c.app, false) == "" {
		return 403
	}
	dst := *c.app.target
	dst.Path = path
	dst.RawPath = ""
	dst.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, "GET", dst.String(), nil)
	if err != nil {
		return 503
	}
	req.Host = c.host
	req.Header.Set("X-Tongmun-Email", serviceActor(c.key.owner))
	req.Header.Set(traceHeader, c.trace)
	req.Header.Set("Accept", "application/json")
	res, err := proxyTransport.RoundTrip(req)
	if err != nil {
		return 503
	}
	defer res.Body.Close()
	if res.StatusCode == 403 {
		return 403
	}
	typ, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if res.StatusCode != 200 || typ != "application/json" {
		return 502
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 65537))
	if err != nil || len(body) > 65536 || !roleJSON(body, out) {
		return 502
	}
	return 200
}

func (b *browser) commands(w http.ResponseWriter, r *http.Request, name, prefix string) {
	data, status := b.commandResult(r, name, prefix)
	if status != 200 {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}

func (b *browser) commandResult(r *http.Request, name, prefix string) (any, int) {
	if r.Method != "GET" {
		return nil, 405
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) > 0 || len(r.Header.Values("Cookie")) > 0 || len(r.Header.Values("Origin")) > 0 {
		return nil, 400
	}
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	hash, valid := apikey.Hash(key)
	if !ok || !valid || len(r.Header.Values("Authorization")) != 1 {
		return nil, 401
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	a := credential{hash: hash}
	id, err := a.initial(ctx, b.db)
	if err != nil || b.roles == nil {
		return nil, 503
	}
	if id == "" || a.owner == "" {
		return nil, 401
	}
	app, ok := b.apps[name]
	if !ok || app.Web != nil && b.binding(ctx, app, false) == "" || !app.permits(a.owner, false) || b.roles.matchOperation(name, "GET", prefix, false) != "CommandSet" {
		return nil, 403
	}
	listing := r.URL.Path == prefix
	if listing && (r.URL.RawQuery != "" || r.URL.ForceQuery) {
		return nil, 400
	}
	c := commandRequest{b, app, a, id, requestTrace(ctx), r.Host}
	if status := c.allowed(ctx, "CommandSet"); status != 200 {
		return nil, status
	}
	var list commandSet
	if status := c.read(ctx, prefix, nil, &list); status != 200 {
		return nil, status
	}
	if list.Service != name || list.Commands == nil || len(list.Commands) > 32 {
		return nil, 502
	}
	seen, paths := map[string]bool{}, map[string]bool{}
	for _, s := range list.Commands {
		if !s.valid(prefix) || seen[s.Operation] || paths[s.Path] || b.roles.matchOperation(name, "GET", s.Path, false) != s.Operation {
			return nil, 502
		}
		seen[s.Operation], paths[s.Path] = true, true
	}
	result := commandSet{name, []commandSpec{}}
	for _, s := range list.Commands {
		if !listing && r.URL.Path != s.Path {
			continue
		}
		status := c.allowed(ctx, s.Operation)
		if status == 403 && listing {
			continue
		}
		if status != 200 {
			return nil, status
		}
		if !listing {
			return c.invoke(ctx, r.URL.RawQuery, s)
		}
		result.Commands = append(result.Commands, s)
	}
	if !listing {
		return nil, 403
	}
	return result, 200
}
func (c commandRequest) invoke(ctx context.Context, raw string, s commandSpec) (any, int) {
	params, ok := s.arguments(raw)
	if !ok {
		return nil, 400
	}
	var response map[string]json.RawMessage
	if status := c.read(ctx, s.Path, params, &response); status != 200 {
		return nil, status
	}
	if len(response) != len(s.Output) {
		return nil, 502
	}
	for k, typ := range s.Output {
		if !validValue(response[k], typ) {
			return nil, 502
		}
	}
	return response, 200
}
