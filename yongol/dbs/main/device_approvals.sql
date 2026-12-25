-- 운영자가 확인한 현재 키 승인에만 묶인 기기 등록.
-- @func-managed
CREATE TABLE IF NOT EXISTS tongmun.device_approvals (
    instance TEXT PRIMARY KEY,
    owner TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE, -- @sensitive
    approval_revision TEXT NOT NULL,
    revoked_at TIMESTAMPTZ, -- @nullable
    expires_at TIMESTAMPTZ NOT NULL CHECK (isfinite(expires_at))
);
