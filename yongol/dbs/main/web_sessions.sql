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
