package broker

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"tongmun/internal/apikey"
	"tongmun/internal/async"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	tm "github.com/tangine/tangine/go/pkg/tangine"
	service "github.com/tangine/tangstd/go/pkg/errors"
)

const keyPrefix = "tmk1_"

// door는 https 문의 작업이 쓰는 저장소다. closing이 닫히면 기다리던 조회를 끝낸다.
type door struct {
	local   *http.Server
	roles   *roleGate
	web     *browser
	db      *pgxpool.Pool
	closing <-chan struct{}
	stop    context.CancelFunc
	desk    *async.Hub
	waits   waits
	files   *folder
}

// 동시에 열린 키 인증 WSS 연결 상한. 활성 연결은 0.5초마다 승인을 확인한다.
// tongctl은 명령 하나가 조회 하나를 기다리므로 한 키로 열여섯 명령을 함께 돌릴 수 있다.
const (
	maxKeyWaits = 16
	maxWaits    = 128
)

// waits는 기다리는 조회의 수다. 이 프로세스의 것만 센다.
type waits struct {
	mu          sync.Mutex
	total       int
	byKey       map[string]int
	stopped     bool
	connections sync.WaitGroup
}

func (w *waits) enter(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || w.total >= maxWaits || w.byKey[name] >= maxKeyWaits {
		return false
	}
	if w.byKey == nil {
		w.byKey = map[string]int{}
	}
	w.connections.Add(1)
	w.total++
	w.byKey[name]++
	return true
}

func (w *waits) leave(name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.total--
	w.connections.Done()
	if w.byKey[name]--; w.byKey[name] == 0 {
		delete(w.byKey, name)
	}
}

func (w *waits) shutdown() {
	w.mu.Lock()
	w.stopped = true
	w.mu.Unlock()
	w.connections.Wait()
}

var opened atomic.Pointer[door]

// refusals는 https 문의 거절 code마다의 상태와 설명이다.
var refusals = map[string]struct {
	status  int
	message string
}{
	"unauthorized":         {401, "키가 없거나, 끊겼거나, 만료됐습니다"},
	"bad_request":          {400, "요청의 형식이 맞지 않습니다"},
	"payload_too_large":    {413, "내용이 1 MiB를 넘습니다"},
	"not_registered":       {403, "등록되지 않은 이름입니다"},
	"topic_not_registered": {403, "이 이름으로 등록하지 않은 발행 주제입니다"},
	"topic_not_allowed":    {403, "이 키에 허락되지 않은 주제입니다"},
	"reply_not_allowed":    {403, "이 키가 받은 요청이 아니어서 답할 수 없습니다"},
	"message_conflict":     {409, "같은 식별자로 다른 내용을 이미 발행했습니다"},
	"delivery_not_found":   {404, "그런 배달이 없습니다"},
	"rate_limit_exceeded":  {429, "동시에 처리하는 요청이 너무 많습니다"},
	"unavailable":          {503, "잠시 처리할 수 없습니다"},
	"file_not_allowed":     {403, "발행할 수 없는 이름이라 파일을 올릴 수 없습니다"},
	"file_not_found":       {404, "그런 파일이 없습니다"},
	"file_not_ready":       {409, "파일 올리기가 끝나지 않았거나 시한이 지났습니다"},
	"file_too_large":       {413, "승인된 파일 크기를 넘습니다"},
	"file_quota_exceeded":  {429, "이 이름으로 올려 둔 파일이 너무 많습니다"},
	"files_unavailable":    {503, "이 파일을 둔 저장소를 지금 쓰지 않습니다"},
}

func refuse(code string) error {
	r := refusals[code]
	return service.New(r.status, code, r.message)
}

// failed는 저장소 오류를 가린다. 원인에는 자료가 섞일 수 있어 기록에도 내지 않는다.
func failed(error) error { return refuse("unavailable") }

// caller는 요청 하나를 보낸 키다.
type caller struct {
	*door
	request    *http.Request
	name       string
	credential credential
}

func init() { apikey.Lookup = lookup }

// lookup은 서버가 본문을 읽기 전에 부른다. hash는 꼴을 확인한 키 전체의 SHA-256이다.
// 돌려준 값은 맥락의 current-claim이 된다. 유효한 승인이 없으면 nil이다.
func lookup(ctx context.Context, hash string) (map[string]any, error) {
	d := opened.Load()
	if d == nil {
		return nil, errors.New("저장소가 준비되지 않았습니다")
	}
	k := credential{hash: hash}
	name, err := k.identity(ctx, d.db)
	if err != nil {
		return nil, errors.New("승인 목록을 읽지 못했습니다")
	}
	if name == "" {
		return nil, nil
	}
	return map[string]any{"api-key-id": name, "key-hash": hash, "revision": k.revision}, nil
}

// admit은 lookup이 확인한 키로 요청자를 정한다. 그 뒤 철회와 변경은 기록과 같은 트랜잭션에서 다시 본다.
func admit(c tm.Context) (caller, error) {
	r, _ := tm.GoContext(c).Value(gin.ContextRequestKey).(*http.Request)
	d := opened.Load()
	if r == nil || d == nil {
		return caller{}, refuse("unavailable")
	}
	v, _ := c.Get("current-claim")
	claim, _ := v.(map[string]any)
	name, _ := claim["api-key-id"].(string)
	hash, _ := claim["key-hash"].(string)
	revision, _ := claim["revision"].(string)
	if name == "" || hash == "" || revision == "" {
		return caller{}, refuse("unauthorized")
	}
	return caller{door: d, request: r, name: name, credential: credential{hash: hash, revision: revision}}, nil
}

// Whoami는 키의 이름과 허락된 주제를 답한다.
func Whoami(c tm.Context, b tm.Backing) error {
	a, err := admit(c)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(a.request.Context(), 5*time.Second)
	defer cancel()
	acl, err := whoami(ctx, a.db, a.name, a.credential)
	if err != nil {
		return failed(err)
	}
	if !acl.valid {
		return refuse("unauthorized")
	}
	var expires any
	if acl.expires != nil {
		expires = acl.expires.UTC().Format(time.RFC3339Nano)
	}
	kind := "frontier"
	if acl.deviceRevision != "" {
		kind = "tomun"
	}
	return set(c, b, map[string]any{"actor-kind": kind, "name": a.name, "publish": acl.publish, "subscribe": acl.subscribe, "expires-at": expires})
}

func set(c tm.Context, b tm.Backing, out map[string]any) error {
	for k, v := range out {
		if err := b.Set(c, k, v); err != nil {
			return err
		}
	}
	return nil
}
