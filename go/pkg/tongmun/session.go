package tongmun

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// 공용 세션이 읽는 환경변수는 이것뿐이다. 서버가 쓰는 TONGMUN_URL은 읽지 않는다.
const (
	envClientURL       = "TONGMUN_CLIENT_URL"
	envClientInstance  = "TONGMUN_CLIENT_INSTANCE"
	envClientTokenFile = "TONGMUN_CLIENT_TOKEN_FILE" // ws
	envClientCAFile    = "TONGMUN_CLIENT_CA_FILE"    // wss
	envClientCertFile  = "TONGMUN_CLIENT_CERT_FILE"  // wss
	envClientKeyFile   = "TONGMUN_CLIENT_KEY_FILE"   // wss
)

const (
	outcomeUnknown = "unknown"
	outcomeSuccess = "success"
	outcomeFailure = "failure"

	// closeGrace는 Close가 마지막 보고의 전송을 기다리는 시간이다.
	closeGrace = 3 * time.Second
	// teardownLimit은 연결을 끊은 뒤 정리가 끝나기를 기다리는 한도다.
	teardownLimit = time.Second
	// credentialLimit은 토큰·인증서 파일에서 읽는 최대 크기다.
	credentialLimit = 1 << 20
)

// 세션의 오류에는 경로, 주소, 인스턴스, 파일 내용을 넣지 않는다.
var (
	errSessionName     = errors.New("통문 세션을 시작하지 않음: app과 operation은 영문자·숫자·._- 64자 이하의 고정 이름이어야 함")
	errSessionInstance = errors.New("통문 세션을 시작하지 않음: 인스턴스 설정이 없거나 올바르지 않음")
	errSessionCache    = errors.New("통문 세션을 시작하지 않음: 사용자 캐시에 잠금 파일을 준비하지 못함")
	errSessionToken    = errors.New("통문 세션을 시작하지 않음: 토큰 파일을 읽지 못함")
	errSessionCA       = errors.New("통문 세션을 시작하지 않음: 서버 CA 파일을 읽지 못함")
	errSessionCert     = errors.New("통문 세션을 시작하지 않음: 클라이언트 인증서와 키 파일을 읽지 못함")
	errReportOutcome   = errors.New("보고를 버림: outcome은 success나 failure여야 함")
	errReportCounts    = errors.New("보고를 버림: counts의 이름은 영문자·숫자·._- 64자 이하의 고정 이름이어야 함")
	errReportEncode    = errors.New("보고를 버림: 보낼 수 있는 크기를 넘음")
	errCloseGrace      = errors.New("마지막 보고를 종료 유예 시간 안에 보내지 못함")
)

// statePayload는 결과와 상태 메시지의 payload다. 고정 이름과 숫자 집계만 담는다.
type statePayload struct {
	App       string           `json:"app"`
	Operation string           `json:"operation"`
	Outcome   string           `json:"outcome"`
	Counts    map[string]int64 `json:"counts"`
	RequestID string           `json:"request_id,omitempty"`
}

// Session은 업무 한 번의 결과를 통문 서버에 알리는 공용 세션이다. TONGMUN_CLIENT_URL을
// 설정하지 않으면 아무 일도 하지 않는다. 접속과 보고는 모두 뒤에서 하며 실패해도 호출자의
// 업무를 막지 않는다. 여러 고루틴에서 함께 쓸 수 있다.
type Session struct {
	app, operation string
	warn           func(error)

	closing chan struct{} // nil이면 비연결 세션이다
	done    chan struct{} // run이 끝나면 닫힌다
	notify  chan struct{} // 용량 1. 새 보고가 있음을 알린다
	cancel  context.CancelFunc

	closeOnce sync.Once

	mu      sync.Mutex
	outcome string
	counts  map[string]int64
	dirty   bool // 아직 보내지 않은 보고가 있다
	sending bool // 보고를 보내는 중이다
	closed  bool // Close를 불렀다
	muted   bool // Close가 끝났다. warn을 더 부르지 않는다
}

// Start는 세션을 시작하고 바로 돌아온다. TONGMUN_CLIENT_URL이 없으면 파일도 연결도 만들지
// 않는 비연결 세션을 돌려준다. 설정했으면 같은 계정에서 같은 인스턴스의 잠금을 먼저 잡은
// 프로세스만 접속한다. warn은 nil이어도 되고, 뒤에서 일어난 실패를 다른 고루틴에서 알린다.
// ctx가 끝나면 세션도 끝난다.
func Start(ctx context.Context, app, operation string, warn func(error)) *Session {
	rawURL := os.Getenv(envClientURL)
	if rawURL == "" {
		return &Session{}
	}
	s := &Session{app: app, operation: operation, warn: warn}
	if !codePattern.MatchString(app) || !codePattern.MatchString(operation) {
		s.alert(errSessionName)
		return &Session{}
	}
	s.outcome = outcomeUnknown
	s.counts = map[string]int64{}
	s.closing = make(chan struct{})
	s.done = make(chan struct{})
	s.notify = make(chan struct{}, 1)
	ctx, s.cancel = context.WithCancel(ctx)
	go s.run(ctx, rawURL)
	return s
}

// Report는 최신 결과를 기록하고 바로 돌아온다. outcome은 "success"나 "failure"다.
// 전송은 뒤에서 하며, 보내기 전에 다시 부르면 마지막 것만 보낸다.
func (s *Session) Report(outcome string, counts map[string]int64) {
	if s == nil || s.closing == nil {
		return
	}
	if outcome != outcomeSuccess && outcome != outcomeFailure {
		s.alert(errReportOutcome)
		return
	}
	copied := make(map[string]int64, len(counts))
	for name, n := range counts {
		if !codePattern.MatchString(name) {
			s.alert(errReportCounts)
			return
		}
		copied[name] = n
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.outcome, s.counts, s.dirty = outcome, copied, true
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// Close는 세션을 끝낸다. 보내지 못한 마지막 보고가 있으면 3초까지 기다린다. 등록은
// 해제하지 않으며 잠금 파일은 지우지 않고 잠금만 푼다. 여러 번 불러도 된다.
func (s *Session) Close() {
	if s == nil || s.closing == nil {
		return
	}
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		waiting := s.dirty || s.sending
		s.mu.Unlock()
		close(s.closing)
		if waiting {
			grace := time.NewTimer(closeGrace)
			select {
			case <-s.done:
			case <-grace.C:
				s.alert(errCloseGrace)
			}
			grace.Stop()
		}
		s.cancel()
		limit := time.NewTimer(teardownLimit)
		select {
		case <-s.done:
		case <-limit.C:
		}
		limit.Stop()
		s.mu.Lock()
		s.muted = true
		s.mu.Unlock()
	})
}

// alert는 warn을 부른다. warn이 패닉해도 호출자의 업무에 번지지 않게 한다.
func (s *Session) alert(err error) {
	s.mu.Lock()
	muted := s.muted
	s.mu.Unlock()
	if s.warn == nil || muted {
		return
	}
	defer func() { _ = recover() }()
	s.warn(err)
}

// run은 잠금, 접속, 보고를 맡는 고루틴이다.
func (s *Session) run(ctx context.Context, rawURL string) {
	defer close(s.done)
	defer s.cancel()

	if err := checkURL(rawURL); err != nil {
		s.alert(fmt.Errorf("통문 세션을 시작하지 않음: %w", err))
		return
	}
	instance := os.Getenv(envClientInstance)
	if instance == "" || !utf8.ValidString(instance) {
		s.alert(errSessionInstance)
		return
	}
	lock, err := acquireLock(instance)
	if err != nil {
		s.alert(err)
		return
	}
	if lock == nil {
		return // 같은 인스턴스의 다른 프로세스가 먼저 잡았다
	}
	// 파일은 지우지 않는다. 닫거나 프로세스가 끝나면 운영체제가 잠금을 푼다.
	defer lock.Close()

	cfg, err := sessionConfig(rawURL, instance)
	if err != nil {
		s.alert(err)
		return
	}
	c, err := Connect(ctx, cfg)
	if err != nil {
		if ctx.Err() == nil {
			s.alert(fmt.Errorf("통문 세션 연결 실패: %w", err))
		}
		return
	}
	defer c.Close()

	// 수신 대기만 따로 취소한다. 요청을 취소하면 연결이 닫혀 마지막 보고를 잃는다.
	receiveCtx, stopReceive := context.WithCancel(ctx)
	defer stopReceive()
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		s.answerStatus(ctx, receiveCtx, c, instance)
	}()
	s.reportResults(ctx, c, instance)
	stopReceive()
	<-answered

	select {
	case <-c.done:
		if ctx.Err() == nil {
			s.alert(fmt.Errorf("통문 세션 중단: %w", c.err))
		}
	default:
	}
}

// reportResults는 새 보고가 생길 때마다 최신 결과를 발행한다. Close를 부르면 남은
// 보고를 보내고 끝난다.
func (s *Session) reportResults(ctx context.Context, c *Client, instance string) {
	for {
		select {
		case <-s.notify:
		case <-s.closing:
			s.flush(ctx, c, instance)
			return
		case <-c.done:
			return
		case <-ctx.Done():
			return
		}
		if !s.flush(ctx, c, instance) {
			return
		}
	}
}

// flush는 보내지 않은 최신 결과를 발행한다. 연결을 더 쓸 수 없으면 거짓을 돌려준다.
func (s *Session) flush(ctx context.Context, c *Client, instance string) bool {
	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return true
	}
	payload, err := s.encode("")
	s.dirty = false
	s.sending = err == nil
	s.mu.Unlock()
	if err != nil {
		s.alert(errReportEncode)
		return true
	}
	err = s.publish(ctx, c, instance+".result", payload, nil)
	s.mu.Lock()
	s.sending = false
	s.mu.Unlock()
	return s.usable(ctx, c, err)
}

// answerStatus는 상태 요청에 최신 결과만 답한다. 업무를 다시 실행하지 않는다. 답은 요청자에게만
// 간다. reply_to를 모르는 0.1.1까지의 서버는 답을 거절하는데, 필드를 빼고 다시 보내면 구독자
// 모두에게 퍼지므로 답하지 않고 알리기만 한다.
func (s *Session) answerStatus(ctx, receiveCtx context.Context, c *Client, instance string) {
	for {
		m, err := c.Receive(receiveCtx)
		if err != nil {
			return
		}
		if m.Topic == instance+".status.requested" {
			s.mu.Lock()
			payload, err := s.encode(m.ID)
			s.mu.Unlock()
			if err != nil {
				s.alert(errReportEncode)
			} else {
				err := s.publish(ctx, c, instance+".status", payload, &MessageRef{Publisher: m.Publisher, ID: m.ID})
				if err != nil {
					err = fmt.Errorf("요청자에게 상태를 답하지 못함: %w", err)
				}
				if !s.usable(ctx, c, err) {
					return
				}
			}
		}
		// 답을 거절당해도 확인한다. 확인하지 않으면 다음 요청이 오지 않는다.
		if !s.usable(ctx, c, c.Ack(ctx, m)) {
			return
		}
	}
}

// usable은 요청 뒤에도 연결을 쓸 수 있는지 알려 준다. 서버의 거절처럼 연결이 살아 있는
// 실패는 알리고 계속 쓴다. 끊긴 연결은 run이 한 번만 알린다.
func (s *Session) usable(ctx context.Context, c *Client, err error) bool {
	if err == nil {
		return true
	}
	if ctx.Err() != nil {
		return false
	}
	select {
	case <-c.done:
		return false
	default:
	}
	s.alert(fmt.Errorf("통문 세션: %w", err))
	return true
}

// encode는 현재 결과를 payload로 만든다. s.mu를 잡고 부른다.
func (s *Session) encode(requestID string) ([]byte, error) {
	return json.Marshal(statePayload{
		App: s.app, Operation: s.operation, Outcome: s.outcome, Counts: s.counts, RequestID: requestID,
	})
}

func (s *Session) publish(ctx context.Context, c *Client, topic string, payload []byte, replyTo *MessageRef) error {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return errors.New("메시지 식별자를 만들지 못함")
	}
	return c.Publish(ctx, Message{
		ID: hex.EncodeToString(id[:]), Topic: topic, Subject: s.operation,
		OccurredAt: time.Now().UTC(), Payload: payload, ReplyTo: replyTo,
	})
}

// sessionConfig는 주소의 방식에 맞는 인증 파일만 읽는다.
func sessionConfig(rawURL, instance string) (Config, error) {
	cfg := Config{
		URL: rawURL, Instance: instance,
		Publish:   []string{instance + ".result", instance + ".status"},
		Subscribe: []string{instance + ".status.requested"},
	}
	if !isSecure(rawURL) {
		token, err := readCredential(os.Getenv(envClientTokenFile))
		if err != nil {
			return Config{}, errSessionToken
		}
		cfg.Token = strings.TrimSpace(string(token))
		return cfg, nil
	}
	ca, err := readCredential(os.Getenv(envClientCAFile))
	if err != nil {
		return Config{}, errSessionCA
	}
	cfg.RootCAs = x509.NewCertPool()
	if !cfg.RootCAs.AppendCertsFromPEM(ca) {
		return Config{}, errSessionCA
	}
	certPEM, err := readCredential(os.Getenv(envClientCertFile))
	if err != nil {
		return Config{}, errSessionCert
	}
	keyPEM, err := readCredential(os.Getenv(envClientKeyFile))
	if err != nil {
		return Config{}, errSessionCert
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return Config{}, errSessionCert
	}
	cfg.ClientCertificate = &cert
	return cfg, nil
}

// readCredential은 일반 파일만 읽는다. 파이프나 장치를 열어 멈추지 않게 한다.
func readCredential(path string) ([]byte, error) {
	if path == "" {
		return nil, os.ErrNotExist
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, credentialLimit))
}

// acquireLock은 사용자 캐시에서 인스턴스의 잠금을 기다리지 않고 잡는다. 다른 프로세스가
// 잡고 있으면 nil, nil을 돌려준다. 파일 이름에는 인스턴스의 해시만 쓰고 내용은 쓰지 않는다.
func acquireLock(instance string) (*os.File, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return nil, errSessionCache
	}
	dir = filepath.Join(dir, "tongmun")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, errSessionCache
	}
	sum := sha256.Sum256([]byte(instance))
	f, err := os.OpenFile(filepath.Join(dir, hex.EncodeToString(sum[:16])+".lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, errSessionCache
	}
	if !tryLock(f) {
		f.Close()
		return nil, nil
	}
	return f, nil
}
