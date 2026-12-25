package broker

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tangine/tangine/go/pkg/tangine"
)

// gatewaySchema는 schema에서 원장(registrations, messages, deliveries)만 뺀 것이다.
const gatewaySchema = approvalSchema + userSchema + loginSchema + filesSchema

const approvalSchema = `
CREATE SCHEMA IF NOT EXISTS tongmun;
CREATE TABLE IF NOT EXISTS tongmun.approvals (
	instance   text PRIMARY KEY,
	token_hash text UNIQUE,
 cert_uri text UNIQUE,
 CHECK ((token_hash IS NOT NULL) <> (cert_uri IS NOT NULL)),
	cert_hash  text NOT NULL DEFAULT '',
	expires_at timestamptz NOT NULL,
	revoked_at timestamptz,
	publish    text[] NOT NULL,
	subscribe  text[] NOT NULL
);
`

const userSchema = `
-- 0.1.1 뒤에 더한 것. 이미 있는 표에도 자료를 둔 채 더한다.
CREATE TABLE IF NOT EXISTS tongmun.users (
	id         text PRIMARY KEY,
	issuer     text NOT NULL,
	subject    text NOT NULL,
	email      text NOT NULL,
	created_at timestamptz NOT NULL DEFAULT now(),
	UNIQUE (issuer, subject)
);
ALTER TABLE tongmun.approvals ADD COLUMN IF NOT EXISTS file_limit bigint NOT NULL DEFAULT 41943040 CHECK (file_limit BETWEEN 0 AND 1073741824);
ALTER TABLE tongmun.approvals ADD COLUMN IF NOT EXISTS owner text REFERENCES tongmun.users (id);
CREATE TABLE IF NOT EXISTS tongmun.device_approvals (
    instance TEXT PRIMARY KEY,
    owner TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE, -- @sensitive
    approval_revision TEXT NOT NULL,
    revoked_at TIMESTAMPTZ, -- @nullable
    expires_at TIMESTAMPTZ NOT NULL CHECK (isfinite(expires_at))
);
`

const loginSchema = `
ALTER TABLE tongmun.users ADD COLUMN IF NOT EXISTS web_enabled_since TIMESTAMPTZ DEFAULT now();
-- 웹 로그인 전용. 철회해도 일회성 jti의 소비 기록을 만료까지 유지한다.
-- @func-managed
CREATE TABLE IF NOT EXISTS tongmun.web_sessions (
    cookie_hash TEXT PRIMARY KEY, -- @sensitive
    jti_hash TEXT NOT NULL UNIQUE, -- @sensitive
    role_id TEXT NOT NULL UNIQUE,
    user_id TEXT NOT NULL REFERENCES tongmun.users (id),
    email_hash TEXT NOT NULL, -- @sensitive
    enabled_since TIMESTAMPTZ NOT NULL,
    mfa_at TIMESTAMPTZ NOT NULL,
    issued_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL CHECK (isfinite(expires_at)),
    revoked_at TIMESTAMPTZ -- @nullable
);
-- 사람의 2단계 인증. 비밀은 암호문만, 복구 코드는 해시만 둔다.
CREATE TABLE IF NOT EXISTS tongmun.user_mfa (
	user_id         TEXT PRIMARY KEY REFERENCES tongmun.users (id),
	secret_enc      TEXT NOT NULL,
	confirmed_at    TIMESTAMPTZ,
	last_used_step  BIGINT NOT NULL DEFAULT 0,
	failed_attempts INTEGER NOT NULL DEFAULT 0,
	locked_until    TIMESTAMPTZ,
	created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS tongmun.mfa_backup_codes (
	user_id   TEXT NOT NULL REFERENCES tongmun.users (id),
	code_hash TEXT NOT NULL,
	used_at   TIMESTAMPTZ,
	PRIMARY KEY (user_id, code_hash)
);

-- 키 발급 청. request_id와 키는 원문을 두지 않고 해시만 둔다.
-- 만료는 expires_at으로 판정하므로 status에 적지 않는다.
CREATE TABLE IF NOT EXISTS tongmun.key_requests (
	id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	request_hash TEXT NOT NULL UNIQUE,
	user_code    TEXT NOT NULL UNIQUE,
	name         TEXT NOT NULL,
	publish      TEXT[] NOT NULL,
	subscribe    TEXT[] NOT NULL,
	key_hash     TEXT NOT NULL,
	status       TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'denied')),
	created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
	expires_at   TIMESTAMPTZ NOT NULL,
	decided_at   TIMESTAMPTZ,
	decided_by   TEXT REFERENCES tongmun.users (id)
);
`

// 일반 실행 역할에는 표를 바꿀 권한이 없으므로 다 갖췄으면 schema를 돌리지 않는다.
// gatewayComplete는 gatewaySchema를 다 갖췄는지 본다. 원장은 보지 않는다.
const gatewayComplete = `
SELECT ` + approvalReady + `
   AND ` + loginReady + `
   AND (SELECT count(*) = 2 FROM pg_attribute WHERE NOT attisdropped AND ` + approvalColumns + `)`

const (
	approvalReady = `to_regclass('tongmun.approvals') IS NOT NULL`
	loginReady    = `to_regclass('tongmun.user_mfa') IS NOT NULL AND to_regclass('tongmun.mfa_backup_codes') IS NOT NULL
   AND to_regclass('tongmun.key_requests') IS NOT NULL AND to_regclass('tongmun.files') IS NOT NULL
   AND to_regclass('tongmun.users') IS NOT NULL AND to_regclass('tongmun.device_approvals') IS NOT NULL
   AND to_regclass('tongmun.web_sessions') IS NOT NULL
   AND EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid=to_regclass('tongmun.users') AND attname='web_enabled_since' AND NOT attisdropped)`
	approvalColumns = `attrelid = to_regclass('tongmun.approvals') AND attname IN ('owner','file_limit')`
)

type facts = map[string]any

type check func(tangine.Context, tangine.Backing) (float64, any)

type reason struct {
	code  string
	holds check
}

const deviceProjection = `COALESCE((SELECT CASE WHEN d.owner=approvals.owner AND d.token_hash=approvals.token_hash
 AND d.approval_revision=approvals.xmin::text AND d.expires_at>clock_timestamp() AND d.revoked_at IS NULL THEN d.xmin::text ELSE 'blocked' END
 FROM tongmun.device_approvals d WHERE d.instance=approvals.instance AND approvals.token_hash IS NOT NULL),'')`

type approval struct {
	deviceRevision     string
	fileLimit          int64
	valid              bool
	publish, subscribe []string
	expires            *time.Time // 시한이 없으면 nil
}

// setupGateway는 승인, 사용자, 로그인, 2단계 인증, 파일의 표만 갖춘다. 원장은 MsgMan의 것이므로 보지도 만들지도 않는다.
func setupGateway(ctx context.Context, db *pgxpool.Pool) error {
	return transact(ctx, db, func(tx pgx.Tx) error {
		return prepare(ctx, tx, gatewayComplete, gatewaySchema)
	})
}

// prepare는 ready가 거짓일 때만 ddl을 돌린다.
func prepare(ctx context.Context, tx pgx.Tx, ready, ddl string) error {
	// IF NOT EXISTS만으로는 동시에 기동한 서버끼리 충돌할 수 있다.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('tongmun.setup'))`); err != nil {
		return err
	}
	var ok bool
	if err := tx.QueryRow(ctx, ready).Scan(&ok); err != nil || ok {
		return err
	}
	_, err := tx.Exec(ctx, ddl)
	return err
}

// lock은 한 이름의 명령, 배달, 키 갱신을 줄 세운다. 트랜잭션이 끝나면 풀린다.
func lock(ctx context.Context, tx pgx.Tx, instance string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('tongmun.identity'),hashtext($1))`, instance)
	return err
}

// 같은 인스턴스의 명령과 배달을 직렬화한다. 여기서는 승인 목록을 읽기만 한다.
// 접속 후 승인 행이 바뀌면 새 요청에는 재인증이 필요하다.
func authenticate(ctx context.Context, tx pgx.Tx, instance string, acred credential) (approval, error) {
	var a approval
	var s standing
	if acred.cert != "" && !time.Now().Before(acred.until) {
		return a, nil
	}
	if err := lock(ctx, tx, instance); err != nil {
		return a, err
	}
	err := tx.QueryRow(ctx, `
		SELECT `+deviceProjection+`, publish, subscribe, file_limit, CASE WHEN isfinite(expires_at) THEN expires_at END, `+standingColumns+`
		FROM tongmun.approvals
		WHERE instance = $4 AND xmin::text=$5 AND `+matchCredential, acred.hash, acred.uri, acred.cert, instance, acred.revision).
		Scan(append([]any{&a.deviceRevision, &a.publish, &a.subscribe, &a.fileLimit, &a.expires}, s.fields()...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return approval{}, nil
	}
	if err != nil {
		return approval{}, err
	}
	a.valid = s.live() && a.deviceRevision != "blocked"
	return a, nil
}

func transact(ctx context.Context, db *pgxpool.Pool, fn func(pgx.Tx) error) (err error) {
	// 생성된 정책 함수는 평가 오류를 panic(error)로 알린다.
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(error)
			if _, bug := r.(runtime.Error); !ok || bug {
				panic(r)
			}
			err = fmt.Errorf("evaluate policy: %w", e)
		}
	}()
	return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn)
}

func holds(c tangine.Context, f check) bool {
	v, _ := f(c, nil)
	return v > 0
}

// whoami는 이름에 지금 허락된 주제를 답한다.
func whoami(ctx context.Context, db *pgxpool.Pool, instance string, acred credential) (acl approval, err error) {
	err = transact(ctx, db, func(tx pgx.Tx) error {
		acl, err = authenticate(ctx, tx, instance, acred)
		return err
	})
	return acl, err
}
