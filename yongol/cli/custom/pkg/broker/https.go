package broker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	tm "github.com/tangine/tangine/go/pkg/tangine"
	service "github.com/tangine/tangstd/go/pkg/errors"
	"tongmun/internal/apikey"
	"tongmun/internal/tangdown/cli/services/policy"
)

const keyPrefix = "tmk1_"

// door는 https 문의 작업이 쓰는 저장소다. closing이 닫히면 기다리던 조회를 끝낸다.
type door struct {
	db      *pgxpool.Pool
	closing <-chan struct{}
	waits   waits
}

// 동시에 기다리는 조회의 상한. 하나가 0.5초마다 DB를 보고 연결과 고루틴을 붙든다.
// tongctl은 명령 하나가 조회 하나를 기다리므로 한 키로 열여섯 명령을 함께 돌릴 수 있다.
const (
	maxKeyWaits = 16
	maxWaits    = 128
)

// waits는 기다리는 조회의 수다. 이 프로세스의 것만 센다.
type waits struct {
	mu    sync.Mutex
	total int
	byKey map[string]int
}

func (w *waits) enter(name string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.total >= maxWaits || w.byKey[name] >= maxKeyWaits {
		return false
	}
	if w.byKey == nil {
		w.byKey = map[string]int{}
	}
	w.total++
	w.byKey[name]++
	return true
}

func (w *waits) leave(name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.total--
	if w.byKey[name]--; w.byKey[name] == 0 {
		delete(w.byKey, name)
	}
}

var opened atomic.Pointer[door]

// spoken은 wss v1의 거절 사유를 https 문의 code로 옮긴다. https의 code에는 공백과 한글을 쓰지 않는다.
var spoken = map[string]string{
	"인증 안 됨":       "unauthorized",
	"등록 전 요청":      "not_registered",
	"등록 안 된 발행 주제": "topic_not_registered",
	"허용 안 된 발행 주제": "topic_not_allowed",
	"답할 요청 없음":     "reply_not_allowed",
	"발행 내용 충돌":     "message_conflict",
	"확인할 배달 없음":    "delivery_not_found",
}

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
	"rate_limit_exceeded":  {429, "동시에 기다리는 조회가 너무 많습니다"},
	"unavailable":          {503, "잠시 처리할 수 없습니다"},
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

// body는 요청 본문을 받은 그대로 읽는다. 맥락의 값은 수를 float64로 바꾼 뒤라 쓰지 않는다.
func (a caller) body() ([]byte, error) {
	if a.request.GetBody == nil {
		return nil, refuse("bad_request")
	}
	r, err := a.request.GetBody()
	if err != nil {
		return nil, refuse("bad_request")
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, maxSize+1))
	if err != nil {
		return nil, refuse("bad_request")
	}
	if len(data) > maxSize {
		return nil, refuse("payload_too_large")
	}
	return data, nil
}

// send는 요청을 wss와 같은 판정과 기록(handle)에 넘긴다.
func (a caller) send(f frame, bytes int, fields bool) (frame, error) {
	f.Version = 1
	c := tm.NewContext()
	// 키는 발급될 때 등록됐다. HTTP 요청은 하나씩 끝나므로 앞 요청을 기다릴 일이 없다.
	c.Set("connection", facts{"authenticated": true, "registered": true, "idle": true})
	c.Set("message", facts{"text": true, "size": bytes, "json": true, "type": f.Type, "version": f.Version, "fields": fields})
	if !holds(c, policy.CheckingYocheongBateum) {
		return frame{}, refuse("bad_request")
	}
	ctx, cancel := context.WithTimeout(a.request.Context(), 5*time.Second)
	defer cancel()
	res, err := handle(ctx, a.db, a.name, a.credential, true, f)
	if err != nil {
		return frame{}, failed(err)
	}
	if res.Type == "error" {
		code, ok := spoken[res.Code]
		if !ok {
			return frame{}, errors.New("https 문에 없는 거절 사유: " + res.Code)
		}
		return frame{}, refuse(code)
	}
	return res, nil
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
	return set(c, b, map[string]any{"name": a.name, "publish": acl.publish, "subscribe": acl.subscribe, "expires-at": expires})
}

// Publish는 키의 이름으로 메시지 하나를 발행한다.
func Publish(c tm.Context, b tm.Backing) error {
	a, err := admit(c)
	if err != nil {
		return err
	}
	data, err := a.body()
	if err != nil {
		return err
	}
	f, obj, typed := decode(data)
	f.Type, f.Publisher = "publish", a.name
	fields := typed && exact(obj, publicationFields, "reply_to") && publishable(f, obj["reply_to"])
	if fields && size(f) > maxSize {
		return refuse("payload_too_large")
	}
	res, err := a.send(f, len(data), fields)
	if err != nil {
		return err
	}
	return set(c, b, map[string]any{"status": res.Type, "publisher": res.Publisher, "id": res.ID})
}

// Ack는 받은 배달 하나의 수신을 기록한다.
func Ack(c tm.Context, b tm.Backing) error {
	a, err := admit(c)
	if err != nil {
		return err
	}
	data, err := a.body()
	if err != nil {
		return err
	}
	f, obj, typed := decode(data)
	f.Type = "ack"
	res, err := a.send(f, len(data), typed && exact(obj, []string{"publisher", "id"}) && valid(f.Publisher) && valid(f.ID))
	if err != nil {
		return err
	}
	return set(c, b, map[string]any{"status": res.Type, "publisher": res.Publisher, "id": res.ID})
}

type entry struct {
	Publisher  string          `json:"publisher"`
	ID         string          `json:"id"`
	Topic      string          `json:"topic"`
	OccurredAt string          `json:"occurred_at"`
	Subject    string          `json:"subject"`
	Payload    json.RawMessage `json:"payload"`
	ReplyTo    *ref            `json:"reply_to,omitempty"`
}

// Deliveries는 쌓인 배달을 준다. 없으면 wait 초까지 기다린다. body는 응답 본문의 JSON이다.
// payload를 맥락의 값으로 풀면 수의 표기가 바뀌므로 글자 그대로 넘긴다.
func Deliveries(c tm.Context, b tm.Backing) error {
	a, err := admit(c)
	if err != nil {
		return err
	}
	request, err := tm.Arg[map[string]any](c, b, "request")
	if err != nil {
		return err
	}
	limit, wait := int64(1), int64(0)
	if v, ok := request["limit"].(int64); ok {
		limit = min(max(v, 1), 100)
	}
	if v, ok := request["wait"].(int64); ok {
		wait = min(max(v, 0), 30)
	}
	replyTo, _ := request["reply-to-id"].(string)
	found, err := a.await(int(limit), time.Duration(wait)*time.Second, replyTo)
	if err != nil {
		return err
	}
	list := make([]entry, len(found))
	for i, f := range found {
		list[i] = entry{f.Publisher, f.ID, f.Topic, f.OccurredAt, f.Subject, f.Payload, f.ReplyTo}
	}
	body, err := encode(map[string]any{"deliveries": list})
	if err != nil {
		return failed(err)
	}
	return set(c, b, map[string]any{"body": string(body)})
}

func (a caller) await(limit int, wait time.Duration, replyTo string) ([]frame, error) {
	deadline := time.Now().Add(wait)
	waiting := false
	for {
		ctx, cancel := context.WithTimeout(a.request.Context(), 5*time.Second)
		found, valid, err := backlog(ctx, a.db, a.name, a.credential, limit, replyTo)
		cancel()
		if err != nil {
			return nil, failed(err)
		}
		if !valid {
			return nil, refuse("unauthorized")
		}
		left := time.Until(deadline)
		if len(found) > 0 || left <= 0 {
			return found, nil
		}
		// 줄 것이 있으면 상한과 상관없이 주고, 기다려야 할 때만 자리를 잡는다.
		if !waiting {
			if !a.waits.enter(a.name) {
				return nil, refuse("rate_limit_exceeded")
			}
			defer a.waits.leave(a.name)
			waiting = true
		}
		select {
		case <-time.After(min(left, 500*time.Millisecond)):
		case <-a.request.Context().Done():
			return nil, failed(a.request.Context().Err())
		case <-a.closing:
			return nil, nil
		}
	}
}

func set(c tm.Context, b tm.Backing, out map[string]any) error {
	for k, v := range out {
		if err := b.Set(c, k, v); err != nil {
			return err
		}
	}
	return nil
}
