-- 사람의 2단계 인증. 비밀은 암호문만, 복구 코드는 해시만 둔다.
CREATE TABLE IF NOT EXISTS tongmun.user_mfa (
    user_id         TEXT PRIMARY KEY REFERENCES tongmun.users (id),
    secret_enc      TEXT NOT NULL, -- @sensitive
    confirmed_at    TIMESTAMPTZ, -- @nullable
    last_used_step  BIGINT NOT NULL DEFAULT 0,
    failed_attempts INTEGER NOT NULL DEFAULT 0,
    locked_until    TIMESTAMPTZ, -- @nullable
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS tongmun.mfa_backup_codes (
    user_id   TEXT NOT NULL REFERENCES tongmun.users (id),
    code_hash TEXT NOT NULL, -- @sensitive
    used_at   TIMESTAMPTZ, -- @nullable
    PRIMARY KEY (user_id, code_hash)
);

-- 키 발급 청. request_id와 키는 원문을 두지 않고 해시만 둔다.
-- 만료는 expires_at으로 판정하므로 status에 적지 않는다.
CREATE TABLE IF NOT EXISTS tongmun.key_requests (
    id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    request_hash TEXT NOT NULL UNIQUE, -- @sensitive
    user_code    TEXT NOT NULL UNIQUE,
    name         TEXT NOT NULL,
    publish      TEXT[] NOT NULL,
    subscribe    TEXT[] NOT NULL,
    key_hash     TEXT NOT NULL, -- @sensitive
    status       TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'denied')),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at   TIMESTAMPTZ NOT NULL,
    decided_at   TIMESTAMPTZ, -- @nullable
    decided_by   TEXT REFERENCES tongmun.users (id) -- @nullable
);
