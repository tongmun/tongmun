// Package tongmun은 토문이 통문(Tongmun) 서버와 업무 메시지를 주고받는 WebSocket 클라이언트다.
//
// 접속은 Connect를 부를 때만 하고 스스로 다시 접속하지 않는다. 받은 메시지의
// 확인(Ack)도 자동으로 보내지 않는다.
//
// 인증 방법은 주소가 정한다. ws는 루프백 IP에서 Bearer 토큰을 쓰고, wss는 외부 CA가
// 발급한 클라이언트 인증서만 쓴다. 인증서의 URI SAN이 승인된 인스턴스의 것인지는
// 통문 서버가 판단한다. 인증서의 발급과 갱신은 이 패키지가 하지 않는다.
package tongmun

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
)

const (
	protocolVersion = 1
	maxMessageBytes = 1 << 20
	kindReport      = "report"

	// disconnectLimit은 호출자의 context에 기한이 없어도 disconnect가 끝나게 한다.
	disconnectLimit = 5 * time.Second
)

var (
	errClosed   = errors.New("통문 서버 연결이 닫혀 있음")
	errProtocol = errors.New("통문 서버가 메시지 계약을 어김")
	errTooBig   = errors.New("메시지 크기 상한을 넘음")

	errNoClientAuth = errors.New("통문 서버가 클라이언트 인증서를 요구하지 않아 접속을 중단함")

	// 오류에 옮겨도 되는 거절 코드의 꼴이다. 문장이 오면 숨긴다.
	codePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

	// 통문 서버의 거절 코드다. 문장 꼴이지만 고정된 값이라 가리지 않는다.
	knownCodes = map[string]bool{
		"요청 형식 오류": true, "인증 안 됨": true, "버전 다름": true, "모르는 종류": true, "본인 아님": true,
		"발행 주제 권한 없음": true, "구독 주제 권한 없음": true, "등록 전 요청": true, "등록 안 된 발행 주제": true,
		"허용 안 된 발행 주제": true, "발행 내용 충돌": true, "확인할 배달 없음": true, "답할 요청 없음": true, "전달 불가": true, "파일 준비 안 됨": true,
	}

	// RFC 6750의 b64token. 헤더에 넣을 수 없는 글자를 접속 전에 거른다.
	tokenPattern = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
)

// rejectedError는 요청에 대한 통문 서버의 error 응답이다. 연결은 닫지 않는다.
type rejectedError struct{ Code string }

func (e *rejectedError) Error() string {
	return fmt.Sprintf("통문 서버가 요청을 거절함: %q", e.Code)
}

// SubscriptionRule은 구독 주제의 수신 범위를 좁히는 Tangdown 문서다.
type SubscriptionRule struct {
	Topic    string `json:"topic"`
	Tangdown string `json:"tangdown"`
}

// Config는 접속 하나의 설정이다. 토큰과 개인 키가 들어 있으므로 로그에 출력하지 않는다.
type Config struct {
	// URL은 ws[s]://host:port/ws 꼴이다. ws는 루프백 IP에만 쓸 수 있다.
	URL string
	// Token은 인스턴스별 Bearer 토큰이다. ws에 꼭 필요하다. wss에서는 무시하고 보내지 않는다.
	Token    string
	Instance string
	// Publish와 Subscribe는 발행하고 구독할 주제다.
	Publish   []string
	Subscribe []string
	// SubscriptionRules가 nil이면 생략하고 빈 배열이면 기존 조건을 해제한다.
	// 조건을 유지하려면 재접속할 때도 같은 문서를 전달해야 한다.
	SubscriptionRules []SubscriptionRule
	// RootCAs는 서버 인증서를 검증할 발급 기관이다. nil이면 시스템 목록을 쓴다.
	RootCAs *x509.CertPool
	// ClientCertificate는 wss에 꼭 필요하고 ws에는 쓸 수 없다. 접속할 때만 읽으므로
	// 인증서를 갱신하면 새 인증서를 넣어 Connect를 다시 부른다.
	ClientCertificate *tls.Certificate
}

// Message는 발행하거나 배달받은 업무 메시지다. Publisher와 ID로 메시지를 구분한다.
type Message struct {
	Publisher  string
	ID         string
	Topic      string
	Subject    string
	OccurredAt time.Time
	Payload    json.RawMessage
	// ReplyTo는 이 메시지가 답하는 요청이다. 답이 아니면 nil이다.
	ReplyTo *MessageRef
	// Kind는 "report"나 "command"다. 비워 발행하면 필드를 보내지 않으며 report로 다룬다.
	// 배달에 없으면 Receive가 "report"로 채운다.
	Kind string
	// Recipient는 받을 인스턴스다. 생략(nil)과 잘못 지정한 빈 이름을 구분한다.
	Recipient *string
}

// MessageRef는 답이 가리키는 요청이다. 통문 서버는 답을 그 요청의 발행자에게만 보낸다.
type MessageRef struct {
	Publisher string `json:"publisher"`
	ID        string `json:"id"`
}

type registerFrame struct {
	Type              string              `json:"type"`
	Version           int                 `json:"version"`
	Instance          string              `json:"instance"`
	Publish           []string            `json:"publish"`
	Subscribe         []string            `json:"subscribe"`
	SubscriptionRules *[]SubscriptionRule `json:"subscription_rules,omitempty"`
}

type unregisterFrame struct {
	Type     string `json:"type"`
	Version  int    `json:"version"`
	Instance string `json:"instance"`
}

type publishFrame struct {
	Type       string          `json:"type"`
	Version    int             `json:"version"`
	ID         string          `json:"id"`
	Publisher  string          `json:"publisher"`
	Topic      string          `json:"topic"`
	OccurredAt time.Time       `json:"occurred_at"`
	Subject    string          `json:"subject"`
	Payload    json.RawMessage `json:"payload"`
	ReplyTo    *MessageRef     `json:"reply_to,omitempty"`
	Kind       string          `json:"kind,omitempty"`
	Recipient  *string         `json:"recipient,omitempty"`
}

type ackFrame struct {
	Type      string `json:"type"`
	Version   int    `json:"version"`
	Publisher string `json:"publisher"`
	ID        string `json:"id"`
}

// inboundFrame의 포인터는 빠진 필드와 빈 값을 구분한다.
type inboundFrame struct {
	Type       string          `json:"type"`
	Version    int             `json:"version"`
	Instance   *string         `json:"instance"`
	Publisher  *string         `json:"publisher"`
	ID         *string         `json:"id"`
	Topic      *string         `json:"topic"`
	OccurredAt *string         `json:"occurred_at"`
	Subject    *string         `json:"subject"`
	Payload    json.RawMessage `json:"payload"`
	Code       *string         `json:"code"`
	ReplyTo    json.RawMessage `json:"reply_to"`
	Kind       json.RawMessage `json:"kind"`
	Recipient  json.RawMessage `json:"recipient"`
}

type messageKey struct{ publisher, id string }

// pendingRequest는 응답을 기다리는 요청 하나와 그 응답이 가져야 할 값이다.
type pendingRequest struct {
	reply    string
	instance string     // 비어 있으면 확인하지 않는다
	key      messageKey // 비어 있으면 확인하지 않는다
	result   chan error // 용량 1
}

// heldDelivery는 아직 acked를 받지 못한 배달이다.
type heldDelivery struct {
	key      messageKey
	received bool // receive가 호출자에게 넘겼다
}

// Client는 등록을 마친 연결 하나다. 여러 고루틴에서 함께 쓸 수 있으며 요청은 하나씩 보낸다.
// 통문 서버가 인증서 만료나 권한 철회로 연결을 끊으면 기다리던 호출과 그 뒤의 호출이 모두
// 오류를 돌려준다.
type Client struct {
	ws       *websocket.Conn
	raw      net.Conn
	instance string
	host     string
	port     string
	token    string // 오류에 비친 토큰을 가리는 데만 쓴다. wss에서는 비어 있다

	slot       chan struct{} // 요청을 하나씩 보내게 한다
	deliveries chan Message  // 용량 1. 미확인 배달은 한 건뿐이다
	done       chan struct{} // 연결을 더 쓸 수 없으면 닫힌다
	readerDone chan struct{}

	failOnce sync.Once
	err      error // done이 닫히기 전에 한 번만 쓴다

	mu         sync.Mutex
	registered bool
	pending    *pendingRequest
	held       *heldDelivery
}

// Connect는 접속, 인증, 등록을 마친 Client를 돌려준다. ctx는 이 과정에만 적용한다.
// 끊긴 Client는 되살리지 않는다. 다시 접속하려면 Connect를 다시 호출한다.
func Connect(ctx context.Context, cfg Config) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := checkConfig(cfg); err != nil {
		return nil, err
	}
	frame := registerFrame{
		Type: "register", Version: protocolVersion, Instance: cfg.Instance,
		Publish: append([]string{}, cfg.Publish...), Subscribe: append([]string{}, cfg.Subscribe...),
	}
	if cfg.SubscriptionRules != nil {
		frame.SubscriptionRules = &cfg.SubscriptionRules
	}
	register, err := encodeFrame(frame)
	if err != nil {
		return nil, err
	}
	ws, raw, err := dial(ctx, cfg)
	if err != nil {
		return nil, err
	}
	endpoint, _ := url.Parse(cfg.URL) // checkConfig에서 URL 검증을 마쳤다.
	c := &Client{
		ws: ws, raw: raw, instance: cfg.Instance,
		host: endpoint.Hostname(), port: endpoint.Port(),
		slot:       make(chan struct{}, 1),
		deliveries: make(chan Message, 1),
		done:       make(chan struct{}),
		readerDone: make(chan struct{}),
	}
	if !isSecure(cfg.URL) {
		c.token = cfg.Token
	}
	go c.readLoop()
	if err := c.request(ctx, register, pendingRequest{reply: "registered", instance: cfg.Instance}); err != nil {
		c.Close()
		return nil, fmt.Errorf("등록 실패: %w", err)
	}
	return c, nil
}

// Publish는 accepted를 받을 때까지 기다린다. Publisher를 비우면 자기 인스턴스를 쓴다.
// 전송을 시작한 뒤 ctx가 끝나면 접수 여부를 알 수 없으므로 연결을 닫는다.
// ReplyTo, Kind, Recipient를 서버가 거절해도 그 필드를 빼고 다시 보내지 않는다.
func (c *Client) Publish(ctx context.Context, m Message) error {
	if m.ReplyTo != nil && !validReference(*m.ReplyTo) {
		return errors.New("답할 요청의 publisher 또는 id가 올바르지 않음")
	}
	if m.Kind != "" && !validKind(m.Kind) {
		return errors.New("kind는 report나 command여야 함")
	}
	if m.Recipient != nil && !validName(*m.Recipient) {
		return errors.New("recipient가 올바르지 않음")
	}
	if m.ReplyTo != nil && m.Kind == "command" {
		return errors.New("명령에는 reply_to를 붙일 수 없음")
	}
	if m.ReplyTo != nil && m.Recipient != nil && *m.Recipient != m.ReplyTo.Publisher {
		return errors.New("답의 recipient는 요청의 publisher와 같아야 함")
	}
	if m.Publisher == "" {
		m.Publisher = c.instance
	}
	if m.Publisher != c.instance {
		return errors.New("publisher는 등록한 인스턴스와 같아야 함")
	}
	if m.ID == "" || m.Topic == "" || m.OccurredAt.IsZero() {
		return errors.New("발행 메시지에 id, topic, occurred_at이 필요함")
	}
	if !utf8.ValidString(m.ID) || !utf8.ValidString(m.Topic) || !utf8.ValidString(m.Subject) {
		return errors.New("발행 메시지의 문자열이 UTF-8이 아님")
	}
	if !json.Valid(m.Payload) || !utf8.Valid(m.Payload) || bytes.TrimSpace(m.Payload)[0] != '{' {
		return errors.New("payload가 올바른 UTF-8 JSON 객체가 아님")
	}
	data, err := encodeFrame(publishFrame{
		Type: "publish", Version: protocolVersion, ID: m.ID, Publisher: m.Publisher, Topic: m.Topic,
		OccurredAt: m.OccurredAt, Subject: m.Subject, Payload: m.Payload,
		ReplyTo: m.ReplyTo, Kind: m.Kind, Recipient: m.Recipient,
	})
	if err != nil {
		return err
	}
	// 서버는 구독자에게 보낼 delivery의 크기로 잰다. 목록 응답 외곽에 64바이트를 남긴다.
	if len(data)+len("delivery")-len("publish") > maxMessageBytes-64 {
		return errTooBig
	}
	return c.request(ctx, data, pendingRequest{
		reply: "accepted", instance: c.instance, key: messageKey{m.Publisher, m.ID},
	})
}

// Receive는 다음 배달을 기다린다. Ack는 보내지 않는다. ctx가 끝나도 연결은 유지한다.
func (c *Client) Receive(ctx context.Context) (Message, error) {
	if err := ctx.Err(); err != nil {
		return Message{}, err
	}
	// 끊긴 연결의 배달은 ack할 수 없고 재등록하면 다시 오므로 넘기지 않는다.
	select {
	case <-c.done:
		return Message{}, c.err
	default:
	}
	select {
	case m := <-c.deliveries:
		c.mu.Lock()
		if c.held != nil {
			c.held.received = true
		}
		c.mu.Unlock()
		return m, nil
	case <-c.done:
		return Message{}, c.err
	case <-ctx.Done():
		return Message{}, ctx.Err()
	}
}

// Ack는 Receive로 받은 배달을 확인한다. 호출자가 처리하거나 저장한 뒤에 부른다.
func (c *Client) Ack(ctx context.Context, m Message) error {
	data, err := encodeFrame(ackFrame{Type: "ack", Version: protocolVersion, Publisher: m.Publisher, ID: m.ID})
	if err != nil {
		return err
	}
	return c.request(ctx, data, pendingRequest{reply: "acked", key: messageKey{m.Publisher, m.ID}})
}

// Disconnect는 등록 해제를 시도하고 결과와 관계없이 연결을 닫는다.
// 오류를 돌려주면 통문 서버 쪽의 해제 여부는 미확인이다.
func (c *Client) Disconnect(ctx context.Context) error {
	defer c.Close()
	ctx, cancel := context.WithTimeout(ctx, disconnectLimit)
	defer cancel()
	data, err := encodeFrame(unregisterFrame{Type: "unregister", Version: protocolVersion, Instance: c.instance})
	if err != nil {
		return err
	}
	if err := c.request(ctx, data, pendingRequest{reply: "unregistered", instance: c.instance}); err != nil {
		return fmt.Errorf("등록 해제를 확인하지 못함: %w", err)
	}
	return nil
}

// Close는 등록을 해제하지 않고 접속을 바로 끊는다. 여러 번 불러도 된다.
func (c *Client) Close() error {
	c.fail(errClosed)
	<-c.readerDone
	return nil
}

// request는 요청 하나를 보내고 그 응답을 기다린다.
func (c *Client) request(ctx context.Context, data []byte, p pendingRequest) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case c.slot <- struct{}{}:
	case <-c.done:
		return c.err
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-c.slot }()
	// select는 준비된 갈래를 무작위로 고르므로 다시 확인한다.
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-c.done:
		return c.err
	default:
	}

	p.result = make(chan error, 1)
	c.mu.Lock()
	if p.reply == "acked" && (c.held == nil || !c.held.received || c.held.key != p.key) {
		c.mu.Unlock()
		return errors.New("확인을 기다리는 배달이 아님")
	}
	c.pending = &p
	c.mu.Unlock()

	// 응답에는 요청 번호가 없다. 기다리기를 그만둔 연결을 계속 쓰면
	// 늦게 온 응답을 다음 요청의 결과로 오인하므로 연결을 닫는다.
	stop := context.AfterFunc(ctx, func() {
		c.fail(fmt.Errorf("%w: 진행 중인 요청이 취소됨", errClosed))
	})
	defer stop()

	if err := c.ws.Write(context.Background(), websocket.MessageText, data); err != nil {
		c.fail(fmt.Errorf("%w: 전송 실패", errClosed))
	}
	select {
	case err := <-p.result:
		return err
	case <-c.done:
	}
	// 응답 직후 연결이 끊겼다면 응답을 우선한다.
	select {
	case err := <-p.result:
		return err
	default:
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("요청 결과를 확인하지 못함: %w", err)
	}
	return c.err
}

// fail은 연결을 더 쓸 수 없게 만든다. 처음 기록한 이유만 남는다.
func (c *Client) fail(err error) {
	c.failOnce.Do(func() {
		c.err = err
		close(c.done)
		// 소켓을 먼저 닫아 TLS 종료 알림이나 막힌 쓰기를 기다리지 않는다.
		c.raw.Close()
		c.ws.CloseNow()
	})
}

func (c *Client) readLoop() {
	defer close(c.readerDone)
	for {
		kind, data, err := c.ws.Read(context.Background())
		if err != nil {
			c.fail(readError(err))
			return
		}
		if kind != websocket.MessageText {
			c.fail(fmt.Errorf("%w: 텍스트가 아닌 메시지", errProtocol))
			return
		}
		if err := c.handle(data); err != nil {
			c.fail(err)
			return
		}
	}
}

func (c *Client) handle(data []byte) error {
	var f inboundFrame
	if !utf8.Valid(data) || json.Unmarshal(data, &f) != nil {
		return fmt.Errorf("%w: 해석할 수 없는 JSON", errProtocol)
	}
	if f.Version != protocolVersion {
		return fmt.Errorf("%w: 지원하지 않는 version", errProtocol)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if f.Type == "delivery" {
		return c.hold(f)
	}
	return c.settle(f)
}

// 용골 asyncapi.yaml의 messageRef와 같은 식별자 두 개만 허용한다.
func validReference(r MessageRef) bool {
	return validName(r.Publisher) && validName(r.ID)
}

// validName은 용골 asyncapi.yaml의 name과 같은 꼴만 허용한다.
func validName(s string) bool {
	return s != "" && len(s) <= 256 && utf8.ValidString(s) && strings.TrimSpace(s) == s && !strings.ContainsAny(s, "\x00\n\r")
}

func validKind(s string) bool { return s == kindReport || s == "command" }

// readKind는 kind가 없는 배달을 report로 읽는다.
func readKind(raw json.RawMessage) (string, error) {
	if raw == nil {
		return kindReport, nil
	}
	var s *string
	if json.Unmarshal(raw, &s) != nil || s == nil || !validKind(*s) {
		return "", fmt.Errorf("%w: 잘못된 kind", errProtocol)
	}
	return *s, nil
}

// 수신자를 지정한 배달은 현재 인스턴스만 받는다.
func readRecipient(raw json.RawMessage, instance string) (*string, error) {
	if raw == nil {
		return nil, nil
	}
	var name string
	if json.Unmarshal(raw, &name) != nil || !validName(name) || name != instance {
		return nil, fmt.Errorf("%w: 잘못된 recipient", errProtocol)
	}
	return &name, nil
}

// reply_to가 없는 일반 배달과 잘못된 회신을 구분한다.
func readReference(raw json.RawMessage, instance string) (*MessageRef, error) {
	if raw == nil {
		return nil, nil
	}
	invalid := fmt.Errorf("%w: 잘못된 reply_to", errProtocol)
	d := json.NewDecoder(bytes.NewReader(raw))
	if v, err := d.Token(); err != nil || v != json.Delim('{') {
		return nil, invalid
	}
	var r MessageRef
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return nil, invalid
		}
		var s string
		if d.Decode(&s) != nil || s == "" {
			return nil, invalid
		}
		switch k {
		case "publisher":
			if r.Publisher != "" {
				return nil, invalid
			}
			r.Publisher = s
		case "id":
			if r.ID != "" {
				return nil, invalid
			}
			r.ID = s
		default:
			return nil, invalid
		}
	}
	if !validReference(r) || r.Publisher != instance {
		return nil, invalid
	}
	return &r, nil
}

// hold는 배달을 receive가 가져갈 때까지 둔다. c.mu를 잡고 부른다.
func (c *Client) hold(f inboundFrame) error {
	if !c.registered {
		return fmt.Errorf("%w: 등록 전에 온 배달", errProtocol)
	}
	if c.held != nil {
		return fmt.Errorf("%w: ack하지 않은 배달이 있는데 온 배달", errProtocol)
	}
	if empty(f.Publisher) || empty(f.ID) || empty(f.Topic) || f.Subject == nil || f.OccurredAt == nil || f.Payload == nil {
		return fmt.Errorf("%w: 필드가 빠진 배달", errProtocol)
	}
	if f.Payload[0] != '{' {
		return fmt.Errorf("%w: 배달의 payload가 JSON 객체가 아님", errProtocol)
	}
	replyTo, err := readReference(f.ReplyTo, c.instance)
	if err != nil {
		return err
	}
	kind, err := readKind(f.Kind)
	if err != nil {
		return err
	}
	if replyTo != nil && kind == "command" {
		return errProtocol
	}
	recipient, err := readRecipient(f.Recipient, c.instance)
	if err != nil {
		return err
	}
	at, err := time.Parse(time.RFC3339, *f.OccurredAt)
	if err != nil {
		return fmt.Errorf("%w: 배달의 occurred_at이 올바르지 않음", errProtocol)
	}
	c.held = &heldDelivery{key: messageKey{*f.Publisher, *f.ID}}
	// held가 비어 있었으므로 앞선 배달은 receive가 이미 가져갔다. 막히지 않는다.
	c.deliveries <- Message{
		Publisher: *f.Publisher, ID: *f.ID, Topic: *f.Topic, Subject: *f.Subject, OccurredAt: at, Payload: f.Payload,
		ReplyTo: replyTo, Kind: kind, Recipient: recipient,
	}
	return nil
}

// settle은 응답을 기다리던 요청에 결과를 넘긴다. c.mu를 잡고 부른다.
func (c *Client) settle(f inboundFrame) error {
	p := c.pending
	if p == nil {
		return fmt.Errorf("%w: 기다리지 않은 응답", errProtocol)
	}
	if f.Type == "error" {
		if f.Code == nil {
			return fmt.Errorf("%w: code가 없는 error", errProtocol)
		}
		c.pending = nil
		p.result <- &rejectedError{Code: c.safeCode(*f.Code)}
		return nil
	}
	if f.Type != p.reply ||
		(p.instance != "" && !equal(f.Instance, p.instance)) ||
		(p.key != messageKey{} && !(equal(f.Publisher, p.key.publisher) && equal(f.ID, p.key.id))) {
		return fmt.Errorf("%w: 요청과 맞지 않는 응답", errProtocol)
	}
	switch p.reply {
	case "registered":
		c.registered = true
	case "acked":
		c.held = nil
	}
	c.pending = nil
	p.result <- nil
	return nil
}

// safeCode는 서버가 돌려준 토큰, 인스턴스, 접속 정보나 문장을 오류에서 가린다.
func (c *Client) safeCode(code string) string {
	if knownCodes[code] {
		return code
	}
	if !codePattern.MatchString(code) {
		return "(숨김)"
	}
	for _, private := range []string{c.token, c.instance, c.host, c.port} {
		if private != "" && strings.Contains(code, private) {
			return "(숨김)"
		}
	}
	return code
}

func empty(s *string) bool              { return s == nil || *s == "" }
func equal(s *string, want string) bool { return s != nil && *s == want }

func encodeFrame(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, errors.New("메시지를 JSON으로 바꾸지 못함")
	}
	data := bytes.TrimSuffix(b.Bytes(), []byte("\n"))
	if len(data) > maxMessageBytes {
		return nil, errTooBig
	}
	return data, nil
}

// checkConfig의 오류에는 설정값을 넣지 않는다. 주소에 비밀이 섞여 있을 수 있다.
func checkConfig(cfg Config) error {
	if err := checkURL(cfg.URL); err != nil {
		return err
	}
	if err := checkCertificate(cfg); err != nil {
		return err
	}
	if !isSecure(cfg.URL) && !tokenPattern.MatchString(cfg.Token) {
		return errors.New("인증 토큰이 없거나 Bearer 토큰 형식이 아님")
	}
	if cfg.Instance == "" || !utf8.ValidString(cfg.Instance) {
		return errors.New("인스턴스 식별자가 없거나 UTF-8이 아님")
	}
	for _, topics := range [][]string{cfg.Publish, cfg.Subscribe} {
		for _, topic := range topics {
			if topic == "" || !utf8.ValidString(topic) {
				return errors.New("빈 주제나 UTF-8이 아닌 주제가 있음")
			}
		}
	}
	if len(cfg.SubscriptionRules) > 32 {
		return errors.New("구독 조건은 최대 32개")
	}
	seen := make(map[string]bool)
	total := 0
	for _, rule := range cfg.SubscriptionRules {
		if seen[rule.Topic] || !slices.Contains(cfg.Subscribe, rule.Topic) {
			return errors.New("구독 조건 주제가 중복되거나 구독 목록에 없음")
		}
		seen[rule.Topic] = true
		total += len(rule.Tangdown)
		if len(rule.Tangdown) > 8192 || total > 65536 || !utf8.ValidString(rule.Tangdown) || strings.TrimSpace(rule.Tangdown) == "" {
			return errors.New("구독 조건 문서가 비었거나 UTF-8 또는 크기 제한 위반")
		}
	}
	return nil
}

// isSecure는 checkURL을 통과한 주소에만 쓴다.
func isSecure(raw string) bool { return strings.HasPrefix(strings.ToLower(raw), "wss:") }

// checkCertificate는 checkURL을 통과한 주소에만 쓴다.
func checkCertificate(cfg Config) error {
	cert := cfg.ClientCertificate
	if !isSecure(cfg.URL) {
		if cert != nil {
			return errors.New("클라이언트 인증서를 설정했으면 wss로 접속해야 함")
		}
		return nil
	}
	if cert == nil || len(cert.Certificate) == 0 || cert.PrivateKey == nil {
		return errors.New("wss에는 개인 키를 포함한 클라이언트 인증서가 필요함")
	}
	return nil
}

func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("통문 서버 주소를 해석할 수 없음")
	}
	if u.Scheme != "ws" && u.Scheme != "wss" {
		return errors.New("통문 서버 주소는 ws나 wss여야 함")
	}
	if u.User != nil || strings.ContainsAny(raw, "?#") {
		return errors.New("통문 서버 주소에 인증 정보, query, fragment를 넣을 수 없음")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 || u.Hostname() == "" || u.Path != "/ws" || u.RawPath != "" {
		return errors.New("통문 서버 주소는 ws[s]://host:port/ws 꼴이어야 함")
	}
	if u.Scheme == "ws" {
		ip, err := netip.ParseAddr(u.Hostname())
		if err != nil || ip.Zone() != "" || !ip.IsLoopback() {
			return errors.New("평문 ws는 루프백 IP에만 접속할 수 있음")
		}
	}
	return nil
}

// newTLSConfig는 서버가 클라이언트 인증서를 요구하면 sent를 참으로 바꾸고 인증서를 보낸다.
// 세션 캐시를 두지 않으므로 접속할 때마다 인증서를 새로 주고받는다.
func newTLSConfig(cfg Config, host string, sent *bool) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		RootCAs:    cfg.RootCAs,
		ServerName: host,
		// 서버가 요구하지 않으면 crypto/tls는 이 함수를 부르지 않고 핸드셰이크를 마친다.
		// 빈 인증서는 checkConfig가 거르므로 여기까지 오면 반드시 전송한다.
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			*sent = true
			return cfg.ClientCertificate, nil
		},
	}
}

func dial(ctx context.Context, cfg Config) (*websocket.Conn, net.Conn, error) {
	dialCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var mu sync.Mutex
	var raw net.Conn
	dialRaw := func(network, addr string) (net.Conn, error) {
		// http.Transport는 요청이 끝난 뒤에도 접속을 이어 갈 수 있어 dialCtx로 묶는다.
		conn, err := new(net.Dialer).DialContext(dialCtx, network, addr)
		if err == nil {
			mu.Lock()
			raw = conn
			mu.Unlock()
		}
		return conn, err
	}
	transport := &http.Transport{
		Proxy:             nil, // 환경변수의 프록시도 쓰지 않는다
		DisableKeepAlives: true,
		DialContext: func(_ context.Context, network, addr string) (net.Conn, error) {
			return dialRaw(network, addr)
		},
		// wss의 인증은 클라이언트 인증서뿐이다. 인증서를 요구하지 않는 서버는
		// 토문을 확인하지 않으므로 HTTP 요청을 보내기 전에 끊는다.
		DialTLSContext: func(_ context.Context, network, addr string) (net.Conn, error) {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			conn, err := dialRaw(network, addr)
			if err != nil {
				return nil, err
			}
			var sent bool
			secure := tls.Client(conn, newTLSConfig(cfg, host, &sent))
			if err := secure.HandshakeContext(dialCtx); err != nil {
				conn.Close()
				return nil, err
			}
			if !sent {
				conn.Close()
				return nil, errNoClientAuth
			}
			return secure, nil
		},
	}
	// 라이브러리는 잘못된 101 응답의 본문을 ctx와 무관하게 3초까지 기다린다.
	stop := context.AfterFunc(ctx, func() {
		mu.Lock()
		defer mu.Unlock()
		if raw != nil {
			raw.Close()
		}
	})
	defer stop()
	header := http.Header{}
	if !isSecure(cfg.URL) {
		header.Set("Authorization", "Bearer "+cfg.Token)
	}
	ws, resp, err := websocket.Dial(ctx, cfg.URL, &websocket.DialOptions{
		HTTPClient: &http.Client{
			Transport: transport,
			// 3xx를 따라가지 않고 접속 실패로 끝낸다.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		HTTPHeader:      header,
		CompressionMode: websocket.CompressionDisabled,
	})
	mu.Lock()
	defer mu.Unlock()
	if err != nil {
		if raw != nil {
			raw.Close()
		}
		return nil, nil, dialError(ctx, resp, err)
	}
	ws.SetReadLimit(maxMessageBytes)
	return ws, raw, nil
}

// dialError는 원인의 종류만 알린다. 서버가 보낸 문구에는 토큰이, 표준 라이브러리의
// 오류에는 주소와 인증서의 이름이 들어 있을 수 있어 옮기거나 감싸지 않는다.
func dialError(ctx context.Context, resp *http.Response, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("통문 서버 접속 중단: %w", ctx.Err())
	}
	if resp != nil {
		if resp.StatusCode != http.StatusSwitchingProtocols {
			return fmt.Errorf("통문 서버가 접속을 거절함: HTTP %d", resp.StatusCode)
		}
		return fmt.Errorf("%w: 올바르지 않은 WebSocket 접속 응답", errProtocol)
	}
	if errors.Is(err, errNoClientAuth) {
		return errNoClientAuth
	}
	var (
		host    x509.HostnameError
		unknown x509.UnknownAuthorityError
		invalid x509.CertificateInvalidError
		cert    *tls.CertificateVerificationError
		dns     *net.DNSError
		op      *net.OpError
		errno   syscall.Errno
	)
	reason := "통신 오류"
	switch {
	case errors.As(err, &host):
		reason = "서버 인증서의 이름이 주소와 다름"
	case errors.As(err, &unknown):
		reason = "서버 인증서의 발급 기관을 신뢰하지 않음"
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		reason = "서버 인증서의 유효 기간이 맞지 않음"
	case errors.As(err, &cert):
		reason = "서버 인증서를 검증하지 못함"
	case errors.As(err, &dns):
		reason = "주소의 이름을 찾지 못함"
	case errors.As(err, &op) && op.Op == "remote error":
		// crypto/tls가 정한 경고 이름이며 서버가 쓴 문장이 아니다.
		reason = fmt.Sprintf("서버가 TLS 연결을 거절함(%v)", op.Err)
	case errors.As(err, &errno):
		reason = errno.Error()
	}
	return fmt.Errorf("통문 서버 접속 실패: %s", reason)
}

// readError도 같은 이유로 서버가 보낸 닫기 사유를 옮기지 않는다.
func readError(err error) error {
	if errors.Is(err, websocket.ErrMessageTooBig) {
		return fmt.Errorf("%w: 받은 %w", errProtocol, errTooBig)
	}
	if status := websocket.CloseStatus(err); status != -1 {
		return fmt.Errorf("%w: 통문 서버가 닫음(코드 %d)", errClosed, int(status))
	}
	return fmt.Errorf("%w: 수신 중 끊김", errClosed)
}
