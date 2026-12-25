package broker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"tongmun/internal/tangdown/cli/services/policy"

	tm "github.com/tangine/tangine/go/pkg/tangine"
)

// spoken은 wss v1의 거절 사유를 https 문의 code로 옮긴다. https의 code에는 공백과 한글을 쓰지 않는다.
var spoken = map[string]string{
	"인증 안 됨":       "unauthorized",
	"등록 전 요청":      "not_registered",
	"등록 안 된 발행 주제": "topic_not_registered",
	"허용 안 된 발행 주제": "topic_not_allowed",
	"답할 요청 없음":     "reply_not_allowed",
	"발행 내용 충돌":     "message_conflict",
	"확인할 배달 없음":    "delivery_not_found",
	"파일 준비 안 됨":    "file_not_ready",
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

// Publish는 키의 이름으로 메시지 하나를 발행한다.
func legacyPublish(c tm.Context, b tm.Backing) error {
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
	fields := typed && exact(obj, publicationFields, "reply_to", "kind", "recipient") && validRouting(f, obj) && publishable(f, obj["reply_to"])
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
func legacyAck(c tm.Context, b tm.Backing) error {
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
	Kind       string          `json:"kind,omitempty"`
	Recipient  string          `json:"recipient,omitempty"`
	ReplyTo    *ref            `json:"reply_to,omitempty"`
}

// Deliveries는 쌓인 배달을 준다. 없으면 wait 초까지 기다린다. body는 응답 본문의 JSON이다.
// payload를 맥락의 값으로 풀면 수의 표기가 바뀌므로 글자 그대로 넘긴다.
func legacyDeliveries(c tm.Context, b tm.Backing) error {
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
		list[i] = entry{f.Publisher, f.ID, f.Topic, f.OccurredAt, f.Subject, f.Payload, f.Kind, f.Recipient, f.ReplyTo}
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
