package broker

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"tongmun/internal/tangdown/cli/services/policy"

	tm "github.com/tangine/tangine/go/pkg/tangine"
)

const (
	registerJSON   = `{"type":"register","version":1,"instance":"office-a","publish":["git.requested"],"subscribe":[]}`
	unregisterJSON = `{"type":"unregister","version":1,"instance":"office-a"}`
	publishJSON    = `{"type":"publish","version":1,"publisher":"office-a","id":"evt-1","topic":"git.requested","occurred_at":"2026-12-24T09:10:00+09:00","subject":"repo-17","payload":{"n":1}}`
	ackJSON        = `{"type":"ack","version":1,"publisher":"office-a","id":"evt-1"}`
)

func TestParseAccepts(t *testing.T) {
	tests := []struct {
		name, data string
		want       frame
	}{
		{"register", registerJSON, frame{Type: "register", Version: 1, Instance: "office-a", Publish: []string{"git.requested"}, Subscribe: []string{}}},
		{"unregister", unregisterJSON, frame{Type: "unregister", Version: 1, Instance: "office-a"}},
		{"publish", publishJSON, frame{Type: "publish", Version: 1, Publisher: "office-a", ID: "evt-1", Topic: "git.requested", OccurredAt: "2026-12-24T09:10:00+09:00", Subject: "repo-17", Payload: json.RawMessage(`{"n":1}`)}},
		{"reply", strings.Replace(publishJSON, `"payload":{"n":1}`, `"payload":{},"reply_to":{"publisher":"bot","id":"q"}`, 1), frame{Type: "publish", Version: 1, Publisher: "office-a", ID: "evt-1", Topic: "git.requested", OccurredAt: "2026-12-24T09:10:00+09:00", Subject: "repo-17", Payload: json.RawMessage(`{}`), ReplyTo: &ref{"bot", "q"}}},
		{"ack", ackJSON, frame{Type: "ack", Version: 1, Publisher: "office-a", ID: "evt-1"}},
		{"surrounding whitespace", " \n" + ackJSON + "\n ", frame{Type: "ack", Version: 1, Publisher: "office-a", ID: "evt-1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, object, fields := parse([]byte(tt.data))
			if !object || !fields {
				t.Fatalf("object=%v fields=%v, want true true", object, fields)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("frame = %+v, want %+v", got, tt.want)
			}
		})
	}
}

type badFrame struct{ name, data string }

// badJSON과 badFields는 서버 시험(TestInvalidFramesKeepConnection)도 쓴다.
func badJSON() []badFrame {
	return []badFrame{
		{"empty", ``},
		{"truncated", `{"type":"ack"`},
		{"null", `null`},
		{"array", `[` + ackJSON + `]`},
		{"string", `"ack"`},
		{"two objects", ackJSON + ackJSON},
		{"trailing garbage", ackJSON + `x`},
		{"invalid UTF-8", strings.Replace(ackJSON, "evt-1", "evt-\xff", 1)},
		{"duplicate key", strings.Replace(ackJSON, `"id":`, `"id":"evt-0","id":`, 1)},
		{"escaped duplicate key", strings.Replace(ackJSON, `"id":`, `"\u0069d":"evt-0","id":`, 1)},
		{"duplicate key in payload", strings.Replace(publishJSON, `{"n":1}`, `{"a":[{"n":1,"n":2}]}`, 1)},
		{"too deep", strings.Replace(publishJSON, `{"n":1}`, `{"n":`+strings.Repeat("[", 200)+strings.Repeat("]", 200)+`}`, 1)},
	}
}

func TestParseRejectsNonObject(t *testing.T) {
	for _, tt := range badJSON() {
		t.Run(tt.name, func(t *testing.T) {
			if _, object, fields := parse([]byte(tt.data)); object || fields {
				t.Fatalf("object=%v fields=%v, want false false", object, fields)
			}
		})
	}
}

func badFields(t *testing.T) (frames []badFrame) {
	tests := []struct{ name, base, old, new string }{
		{"missing type", ackJSON, `"type":"ack",`, ``},
		{"missing version", ackJSON, `"version":1,`, ``},
		{"string version", ackJSON, `"version":1`, `"version":"1"`},
		{"fractional version", ackJSON, `"version":1`, `"version":1.5`},
		{"unknown type", ackJSON, `"type":"ack"`, `"type":"other"`},
		{"server type", ackJSON, `"type":"ack"`, `"type":"acked"`},
		{"extra field", ackJSON, `"version":1`, `"version":1,"extra":true`},
		{"different key case", ackJSON, `"id"`, `"ID"`},
		{"ack without id", ackJSON, `,"id":"evt-1"`, ``},
		{"ack with null id", ackJSON, `"evt-1"`, `null`},
		{"ack with numeric id", ackJSON, `"evt-1"`, `1`},
		{"ack with empty id", ackJSON, `"evt-1"`, `""`},
		{"ack with padded id", ackJSON, `"evt-1"`, `" evt-1"`},
		{"ack with newline id", ackJSON, `"evt-1"`, `"evt\n1"`},
		{"ack with NUL id", ackJSON, `"evt-1"`, `"evt\u00001"`},
		{"ack with long id", ackJSON, `evt-1`, strings.Repeat("a", 257)},
		{"unregister without instance", unregisterJSON, `,"instance":"office-a"`, ``},
		{"unregister with blank instance", unregisterJSON, `office-a`, ` `},
		{"register without subscribe", registerJSON, `,"subscribe":[]`, ``},
		{"register with null subscribe", registerJSON, `"subscribe":[]`, `"subscribe":null`},
		{"register with string publish", registerJSON, `["git.requested"]`, `"git.requested"`},
		{"register with null topic", registerJSON, `["git.requested"]`, `[null]`},
		{"register with empty topic", registerJSON, `["git.requested"]`, `[""]`},
		{"register with duplicate topic", registerJSON, `["git.requested"]`, `["a","a"]`},
		{"publish without publisher", publishJSON, `"publisher":"office-a",`, ``},
		{"publish without payload", publishJSON, `,"payload":{"n":1}`, ``},
		{"publish with null payload", publishJSON, `{"n":1}`, `null`},
		{"publish with array payload", publishJSON, `{"n":1}`, `[1]`},
		{"publish with string payload", publishJSON, `{"n":1}`, `"n"`},
		{"publish with empty topic", publishJSON, `"git.requested"`, `""`},
		{"publish with empty subject", publishJSON, `"repo-17"`, `""`},
		{"publish time without zone", publishJSON, `09:10:00+09:00`, `09:10:00`},
		{"publish with null reply_to", publishJSON, `"payload"`, `"reply_to":null,"payload"`},
		{"publish with partial reply_to", publishJSON, `"payload"`, `"reply_to":{"id":"q"},"payload"`},
		{"ack with reply_to", ackJSON, `"id"`, `"reply_to":{"publisher":"a","id":"q"},"id"`},
		{"publish with invalid date", publishJSON, `2026-12-24`, `2026-13-24`},
	}
	for _, tt := range tests {
		data := strings.Replace(tt.base, tt.old, tt.new, 1)
		if data == tt.base {
			t.Fatal(tt.name, "test input was not changed")
		}
		frames = append(frames, badFrame{tt.name, data})
	}
	return frames
}

func TestParseRejectsFields(t *testing.T) {
	for _, tt := range badFields(t) {
		t.Run(tt.name, func(t *testing.T) {
			if _, object, fields := parse([]byte(tt.data)); !object || fields {
				t.Fatalf("object=%v fields=%v, want true false", object, fields)
			}
		})
	}
}

func TestParseNameLimit(t *testing.T) {
	data := strings.Replace(ackJSON, "evt-1", strings.Repeat("a", 256), 1)
	if _, object, fields := parse([]byte(data)); !object || !fields {
		t.Fatalf("object=%v fields=%v, want true true", object, fields)
	}
}

// 버전 값의 판정은 정책이 하므로 parse는 읽은 값을 그대로 넘겨야 한다.
func TestParseKeepsOtherVersion(t *testing.T) {
	got, object, fields := parse([]byte(strings.Replace(ackJSON, `"version":1`, `"version":2`, 1)))
	if !object || !fields || got.Version != 2 {
		t.Fatalf("version=%d object=%v fields=%v, want 2 true true", got.Version, object, fields)
	}
}

// 접수한 발행은 delivery로 바꿔도 1MiB 안에 들어가야 한다.
func TestParsePublishFitsDelivery(t *testing.T) {
	publishWith := func(text string) []byte {
		return []byte(strings.Replace(publishJSON, `{"n":1}`, `{"n":"`+text+`"}`, 1))
	}
	f, _, fields := parse(publishWith(""))
	if !fields {
		t.Fatal("base publish was rejected")
	}
	f.Type = "delivery"
	base, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	room := 1048576 - len(base)
	tests := []struct {
		name, text string
		want       bool
	}{
		{"at limit", strings.Repeat("a", room), true},
		{"over limit", strings.Repeat("a", room+1), false},
		{"not escaped", strings.Repeat("<", room), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, object, fields := parse(publishWith(tt.text)); !object || fields != tt.want {
				t.Fatalf("object=%v fields=%v, want true %v", object, fields, tt.want)
			}
		})
	}
}

func TestListen(t *testing.T) {
	tests := []struct {
		raw, addr string
		secure    bool
		ok        bool
	}{
		{"ws://127.0.0.1:8080/ws", "127.0.0.1:8080", false, true},
		{"ws://[::1]:8080/ws", "[::1]:8080", false, true},
		{"wss://127.0.0.1:8443/ws", "127.0.0.1:8443", true, true},
		{"wss://192.0.2.1:8443/ws", "192.0.2.1:8443", true, true},
		{"wss://0.0.0.0:8443/ws", "0.0.0.0:8443", true, true},
		{raw: ""},
		{raw: "127.0.0.1:8080/ws"},
		{raw: "http://127.0.0.1:8080/ws"},
		{raw: "https://127.0.0.1:8443/ws"},
		{raw: "ws://192.0.2.1:8080/ws"},
		{raw: "ws://0.0.0.0:8080/ws"},
		{raw: "ws://[::]:8080/ws"},
		{raw: "ws://localhost:8080/ws"},
		{raw: "wss://broker.example:8443/ws"},
		{raw: "ws://:8080/ws"},
		{raw: "ws://127.0.0.1/ws"},
		{raw: "ws://127.0.0.1:/ws"},
		{raw: "ws://127.0.0.1:port/ws"},
		{raw: "ws://127.0.0.1:8080"},
		{raw: "ws://127.0.0.1:8080/"},
		{raw: "ws://127.0.0.1:8080/ws/"},
		{raw: "ws://127.0.0.1:8080/%77s"},
		{raw: "ws://127.0.0.1:8080/ws?token=x"},
		{raw: "ws://127.0.0.1:8080/ws?"},
		{raw: "ws://127.0.0.1:8080/ws#x"},
		{raw: "ws://user@127.0.0.1:8080/ws"},
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			addr, secure, err := listen(tt.raw)
			if (err == nil) != tt.ok || addr != tt.addr || secure != tt.secure {
				t.Fatalf("listen = %q, %v, %v; want %q, %v, ok=%v", addr, secure, err, tt.addr, tt.secure, tt.ok)
			}
		})
	}
}

func TestDigest(t *testing.T) {
	tests := []struct{ in, want string }{
		{"", "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{"abc", "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
	}
	for _, tt := range tests {
		if got := digest([]byte(tt.in)); got != tt.want {
			t.Errorf("digest(%q) = %s, want %s", tt.in, got, tt.want)
		}
	}
}

// 각 사례는 모두 정상인 사실에서 적힌 값만 바꾼다. nil은 사실을 적지 않은 경우다.
func TestPolicy(t *testing.T) {
	type set map[string]any
	type verdict func(tm.Context, tm.Backing) (float64, any)
	tests := []struct {
		name    string
		verdict verdict
		change  set
		want    bool
	}{
		{"접속: 인증됨", policy.CheckingJeopsokHeoyong, nil, true},
		{"접속: 인증 안 됨", policy.CheckingJeopsokHeoyong, set{"connection.authenticated": false}, false},
		{"접속: 인증 사실 없음", policy.CheckingJeopsokHeoyong, set{"connection.authenticated": nil}, false},

		{"요청: 정상", policy.CheckingYocheongBateum, nil, true},
		{"요청: 등록 전", policy.CheckingYocheongBateum, set{"connection.registered": false}, true},
		{"요청: 인증 안 됨", policy.CheckingYocheongBateum, set{"connection.authenticated": false}, false},
		{"요청: 앞 요청 미응답", policy.CheckingYocheongBateum, set{"connection.idle": false}, false},
		{"요청: 바이너리", policy.CheckingYocheongBateum, set{"message.text": false}, false},
		{"요청: 1MiB", policy.CheckingYocheongBateum, set{"message.size": 1048576}, true},
		{"요청: 1MiB 초과", policy.CheckingYocheongBateum, set{"message.size": 1048577}, false},
		{"요청: 객체 아님", policy.CheckingYocheongBateum, set{"message.json": false}, false},
		{"요청: 버전 0", policy.CheckingYocheongBateum, set{"message.version": 0}, false},
		{"요청: 버전 2", policy.CheckingYocheongBateum, set{"message.version": 2}, false},
		{"요청: 모르는 종류", policy.CheckingYocheongBateum, set{"message.type": "delivery"}, false},
		{"요청: 필드 오류", policy.CheckingYocheongBateum, set{"message.fields": false}, false},
		{"요청: 필드 사실 없음", policy.CheckingYocheongBateum, set{"message.fields": nil}, false},

		{"등록: 정상", policy.CheckingDeungrokHeoyong, set{"message.type": "register"}, true},
		{"등록: 인증 안 됨", policy.CheckingDeungrokHeoyong, set{"message.type": "register", "connection.authenticated": false}, false},
		{"등록: 다른 이름", policy.CheckingDeungrokHeoyong, set{"message.type": "register", "message.own": false}, false},
		{"등록: 발행 권한 없음", policy.CheckingDeungrokHeoyong, set{"message.type": "register", "registration.publish-allowed": false}, false},
		{"등록: 구독 권한 없음", policy.CheckingDeungrokHeoyong, set{"message.type": "register", "registration.subscribe-allowed": false}, false},

		{"해제: 등록 전에도 허용", policy.CheckingHaejeHeoyong, set{"message.type": "unregister", "connection.registered": false}, true},
		{"해제: 다른 이름", policy.CheckingHaejeHeoyong, set{"message.type": "unregister", "message.own": false}, false},

		{"새 발행: 정상", policy.CheckingSaeBalhaeng, nil, true},
		{"새 발행: 다른 이름", policy.CheckingSaeBalhaeng, set{"message.own": false}, false},
		{"새 발행: 등록 전", policy.CheckingSaeBalhaeng, set{"connection.registered": false}, false},
		{"새 발행: 등록 안 된 주제", policy.CheckingSaeBalhaeng, set{"publication.topic-registered": false}, false},
		{"새 발행: 허용 안 된 주제", policy.CheckingSaeBalhaeng, set{"publication.topic-allowed": false}, false},
		{"새 발행: 이미 저장", policy.CheckingSaeBalhaeng, set{"publication.stored": true}, false},
		{"새 발행: 저장 사실 없음", policy.CheckingSaeBalhaeng, set{"publication.stored": nil}, false},

		{"새 발행: 처리자의 답", policy.CheckingSaeBalhaeng, set{"publication.reply": true, "publication.handler": true}, true},
		{"새 발행: 처리자 아닌 답", policy.CheckingSaeBalhaeng, set{"publication.reply": true}, false},
		{"새 발행: 요청 주제의 권한을 잃은 처리자", policy.CheckingSaeBalhaeng, set{"publication.reply": true, "publication.handler": true, "publication.handler-allowed": false}, false},
		{"새 발행: 요청 주제의 권한 사실 없음", policy.CheckingSaeBalhaeng, set{"publication.reply": true, "publication.handler": true, "publication.handler-allowed": nil}, false},
		{"새 발행: 처리자 사실 없음", policy.CheckingSaeBalhaeng, set{"publication.reply": true, "publication.handler": nil}, false},
		{"새 발행: 준비 안 된 파일", policy.CheckingSaeBalhaeng, set{"publication.files-ready": false}, false},
		{"새 발행: 파일 사실 없음", policy.CheckingSaeBalhaeng, set{"publication.files-ready": nil}, false},
		{"발행 재전송: 지운 파일", policy.CheckingBalhaengJaejeonsong, set{"publication.stored": true, "publication.same": true, "publication.files-ready": false}, true},
		{"새 발행: 답인지 사실 없음", policy.CheckingSaeBalhaeng, set{"publication.reply": nil}, false},
		{"답할 요청 없음: 일반 발행", policy.CheckingDaphalYocheongEopeum, nil, false},
		{"답할 요청 없음: 처리자의 답", policy.CheckingDaphalYocheongEopeum, set{"publication.reply": true, "publication.handler": true}, false},
		{"답할 요청 없음: 처리자 아닌 답", policy.CheckingDaphalYocheongEopeum, set{"publication.reply": true}, true},
		{"새 발행: 이력이 끝난 요청의 답", policy.CheckingSaeBalhaeng, set{"publication.reply": true, "publication.handler": true, "publication.request-closed": true}, false},
		{"새 발행: 요청의 이력 사실 없음", policy.CheckingSaeBalhaeng, set{"publication.reply": true, "publication.handler": true, "publication.request-closed": nil}, false},
		{"새 발행: 일반 발행은 요청의 이력과 무관", policy.CheckingSaeBalhaeng, set{"publication.request-closed": true}, true},
		{"발행 재전송: 이력이 끝난 요청의 저장된 답", policy.CheckingBalhaengJaejeonsong, set{"publication.stored": true, "publication.same": true, "publication.reply": true, "publication.handler": true, "publication.request-closed": true}, true},
		{"발행 재전송: 처리자 아닌 답", policy.CheckingBalhaengJaejeonsong, set{"publication.stored": true, "publication.same": true, "publication.reply": true}, false},
		{"발행 재전송: 같은 내용", policy.CheckingBalhaengJaejeonsong, set{"publication.stored": true, "publication.same": true}, true},
		{"발행 재전송: 다른 내용", policy.CheckingBalhaengJaejeonsong, set{"publication.stored": true, "publication.same": false}, false},
		{"발행 재전송: 저장 안 됨", policy.CheckingBalhaengJaejeonsong, set{"publication.same": true}, false},
		{"발행 재전송: 권한 철회", policy.CheckingBalhaengJaejeonsong, set{"publication.stored": true, "publication.same": true, "publication.topic-allowed": false}, false},
		{"발행 충돌: 다른 내용", policy.CheckingBalhaengNaeyongChungdol, set{"publication.stored": true, "publication.same": false}, true},
		{"발행 충돌: 같은 내용", policy.CheckingBalhaengNaeyongChungdol, set{"publication.stored": true, "publication.same": true}, false},
		{"발행 충돌: 저장 안 됨", policy.CheckingBalhaengNaeyongChungdol, nil, false},

		{"전달 기록: 정상", policy.CheckingJeondalGirokDaesang, nil, true},
		{"전달 기록: 연결 없음", policy.CheckingJeondalGirokDaesang, set{"connection.authenticated": false, "connection.registered": false}, true},
		{"전달 기록: 등록 없음", policy.CheckingJeondalGirokDaesang, set{"delivery.registered": false}, false},
		{"전달 기록: 구독 없음", policy.CheckingJeondalGirokDaesang, set{"delivery.subscribed": false}, false},
		{"전달 기록: 권한 없음", policy.CheckingJeondalGirokDaesang, set{"delivery.topic-allowed": false}, false},
		{"전달 기록: 요청자의 답", policy.CheckingJeondalGirokDaesang, set{"delivery.reply": true, "delivery.requester": true}, true},
		{"전달 기록: 남의 답", policy.CheckingJeondalGirokDaesang, set{"delivery.reply": true}, false},
		{"전달 기록: 답인지 사실 없음", policy.CheckingJeondalGirokDaesang, set{"delivery.reply": nil}, false},

		{"배달: 남의 답", policy.CheckingBaedalHeoyong, set{"delivery.reply": true}, false},
		{"배달: 요청자의 답", policy.CheckingBaedalHeoyong, set{"delivery.reply": true, "delivery.requester": true}, true},
		{"배달: 정상", policy.CheckingBaedalHeoyong, nil, true},
		{"배달: 인증 안 됨", policy.CheckingBaedalHeoyong, set{"connection.authenticated": false}, false},
		{"배달: 등록 전", policy.CheckingBaedalHeoyong, set{"connection.registered": false}, false},
		{"배달: 구독 없음", policy.CheckingBaedalHeoyong, set{"delivery.subscribed": false}, false},
		{"배달: 권한 철회", policy.CheckingBaedalHeoyong, set{"delivery.topic-allowed": false}, false},
		{"배달: 이미 확인", policy.CheckingBaedalHeoyong, set{"delivery.unacked": false}, false},

		{"첫 확인: 정상", policy.CheckingCheotSusinHwakin, set{"message.type": "ack", "message.own": nil}, true},
		{"첫 확인: 남의 답", policy.CheckingCheotSusinHwakin, set{"message.type": "ack", "delivery.reply": true}, false},
		{"확인 반복: 남의 답", policy.CheckingSusinHwakinBanbok, set{"message.type": "ack", "ack.recorded": true, "delivery.reply": true}, false},
		{"남의 답: 요청자 아님", policy.CheckingNamuiDap, set{"delivery.reply": true}, true},
		{"첫 확인: 등록 전", policy.CheckingCheotSusinHwakin, set{"message.type": "ack", "connection.registered": false}, false},
		{"첫 확인: 보낸 배달 없음", policy.CheckingCheotSusinHwakin, set{"message.type": "ack", "ack.delivered": false}, false},
		{"첫 확인: 이미 기록", policy.CheckingCheotSusinHwakin, set{"message.type": "ack", "ack.recorded": true}, false},
		{"첫 확인: 기록 사실 없음", policy.CheckingCheotSusinHwakin, set{"message.type": "ack", "ack.recorded": nil}, false},
		{"확인 반복: 이미 기록", policy.CheckingSusinHwakinBanbok, set{"message.type": "ack", "ack.recorded": true}, true},
		{"확인 반복: 기록 없음", policy.CheckingSusinHwakinBanbok, set{"message.type": "ack"}, false},
		{"확인 반복: 기록 사실 없음", policy.CheckingSusinHwakinBanbok, set{"message.type": "ack", "ack.recorded": nil}, false},
		{"확인할 배달 없음: 보낸 적 없음", policy.CheckingHwakinhalBaedalEopeum, set{"ack.delivered": false}, true},
		{"확인할 배달 없음: 보냄", policy.CheckingHwakinhalBaedalEopeum, nil, false},
		{"첫 확인: 기간 지남", policy.CheckingCheotSusinHwakin, set{"message.type": "ack", "ack.expired": true}, false},
		{"첫 확인: 기간 사실 없음", policy.CheckingCheotSusinHwakin, set{"message.type": "ack", "ack.expired": nil}, false},
		{"확인 반복: 기간 지남", policy.CheckingSusinHwakinBanbok, set{"message.type": "ack", "ack.recorded": true, "ack.expired": true}, true},
		{"늦은 확인: 처음", policy.CheckingNeuteunHwakin, set{"ack.expired": true}, true},
		{"늦은 확인: 반복", policy.CheckingNeuteunHwakin, set{"ack.expired": true, "ack.recorded": true}, false},
		{"늦은 확인: 기간 안", policy.CheckingNeuteunHwakin, nil, false},

		{"배달 만료: 기간 지남", policy.CheckingBaedalManryo, nil, true},
		{"배달 만료: 기간 안", policy.CheckingBaedalManryo, set{"retention.unacked-over": false}, false},
		{"배달 만료: 이미 끝남", policy.CheckingBaedalManryo, set{"retention.delivery-open": false}, false},
		{"배달 만료: 전부터 있던 메시지", policy.CheckingBaedalManryo, set{"retention.managed": false}, false},
		{"원문 비움: 모두 끝남", policy.CheckingWonmunBium, set{"retention.unacked-over": false}, true},
		{"원문 비움: 배달 남음", policy.CheckingWonmunBium, set{"retention.open": true}, false},
		{"원문 비움: 배달 사실 없음", policy.CheckingWonmunBium, set{"retention.open": nil}, false},
		{"원문 비움: 이미 비움", policy.CheckingWonmunBium, set{"retention.cleared": true}, false},
		{"원문 비움: 전부터 있던 메시지", policy.CheckingWonmunBium, set{"retention.managed": false}, false},
		{"지문 지움: 기간 지남", policy.CheckingJimunJium, set{"retention.cleared": true}, true},
		{"지문 지움: 기간 안", policy.CheckingJimunJium, set{"retention.cleared": true, "retention.duplicate-over": false}, false},
		{"지문 지움: 원문 남음", policy.CheckingJimunJium, nil, false},
		{"지문 지움: 전부터 있던 메시지", policy.CheckingJimunJium, set{"retention.cleared": true, "retention.managed": nil}, false},
		{"이력 지움: 기간 지남", policy.CheckingIryeokJium, set{"retention.cleared": true, "retention.compared": false}, true},
		{"이력 지움: 기간 안", policy.CheckingIryeokJium, set{"retention.cleared": true, "retention.compared": false, "retention.history-over": false}, false},
		{"이력 지움: 지문 남음", policy.CheckingIryeokJium, set{"retention.cleared": true}, false},
		{"이력 지움: 원문 남음", policy.CheckingIryeokJium, set{"retention.compared": false}, false},
		{"이력 지움: 산 답 있음", policy.CheckingIryeokJium, set{"retention.cleared": true, "retention.compared": false, "retention.answered": true}, false},
		{"이력 지움: 산 답 사실 없음", policy.CheckingIryeokJium, set{"retention.cleared": true, "retention.compared": false, "retention.answered": nil}, false},
		{"이력 지움: 전부터 있던 메시지", policy.CheckingIryeokJium, set{"retention.cleared": true, "retention.compared": false, "retention.managed": false}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			groups := map[string]map[string]any{
				"connection":   {"authenticated": true, "registered": true, "idle": true},
				"message":      {"text": true, "size": 100, "json": true, "type": "publish", "version": 1, "fields": true, "own": true},
				"registration": {"publish-allowed": true, "subscribe-allowed": true},
				"publication":  {"topic-registered": true, "topic-allowed": true, "stored": false, "same": false, "reply": false, "handler": false, "handler-allowed": true, "request-closed": false, "files-ready": true},
				"delivery":     {"registered": true, "subscribed": true, "topic-allowed": true, "unacked": true, "reply": false, "requester": false},
				"ack":          {"delivered": true, "recorded": false, "expired": false},
				"retention": {"managed": true, "cleared": false, "compared": true, "open": false, "delivery-open": true, "answered": false,
					"unacked-over": true, "duplicate-over": true, "history-over": true},
			}
			for path, value := range tt.change {
				group, key, _ := strings.Cut(path, ".")
				if _, ok := groups[group][key]; !ok {
					t.Fatalf("unknown fact %q", path)
				}
				if value == nil {
					delete(groups[group], key)
				} else {
					groups[group][key] = value
				}
			}
			c := tm.NewContext()
			for group, values := range groups {
				c.Set(group, values)
			}
			if v, _ := tt.verdict(c, nil); (v > 0) != tt.want {
				t.Fatalf("verdict = %v, want holds=%v", v, tt.want)
			}
		})
	}
}
