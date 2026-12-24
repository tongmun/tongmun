-- name: KeyRequestPurge :exec
-- 정하지 않은 채 끝난 청을 치운다. 끝나는 때에 묻고 있던 명령이 404가 아니라 expired를 받도록 1분은 둔다.
-- 정한 청은 누가 정했는지의 기록이라 남긴다.
DELETE FROM tongmun.key_requests WHERE status = 'pending' AND expires_at < NOW() - INTERVAL '1 minute';

-- name: KeyRequestCreate :one
INSERT INTO tongmun.key_requests (request_hash, user_code, name, publish, subscribe, key_hash, expires_at)
VALUES (@request_hash, @user_code, @name, @publish, @subscribe, @key_hash, NOW() + INTERVAL '10 minutes')
RETURNING user_code, expires_at;

-- name: KeyRequestPoll :one
SELECT name, (CASE WHEN status = 'pending' AND expires_at <= NOW() THEN 'expired' ELSE status END)::TEXT AS state
FROM tongmun.key_requests WHERE request_hash = @request_hash;

-- name: KeyRequestShow :one
SELECT user_code, name, publish, subscribe, expires_at,
    (CASE WHEN status = 'pending' AND expires_at <= NOW() THEN 'expired' ELSE status END)::TEXT AS state
FROM tongmun.key_requests WHERE user_code = @user_code;
