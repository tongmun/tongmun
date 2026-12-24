-- name: KeyRequestTurn :one
-- 청을 하나씩 받는다. 세고 넣는 사이에 다른 청이 끼면 상한을 넘기 때문이다. 트랜잭션이 끝나면 풀린다.
SELECT pg_advisory_xact_lock(hashtext('tongmun.key_requests'))::TEXT AS turn;

-- name: KeyRequestPurge :exec
-- 정하지 않은 채 끝난 청을 치운다. 끝나는 때에 묻고 있던 명령이 404가 아니라 expired를 받도록 1분은 둔다.
-- 정한 청은 누가 정했는지의 기록이라 남긴다.
DELETE FROM tongmun.key_requests WHERE status = 'pending' AND expires_at < NOW() - INTERVAL '1 minute';

-- name: KeyRequestCreate :one
-- 기다리는 청이 1000개면 넣지 않고 행을 돌려주지 않는다. KeyRequestTurn 다음에 불러야 상한이 지켜진다.
-- 한 주소는 1분에 열 번, 청은 10분 살므로 주소 하나로는 다 채우지 못한다. 가장 큰 청으로 채워도 수십 MiB다.
INSERT INTO tongmun.key_requests (request_hash, user_code, name, publish, subscribe, key_hash, expires_at)
SELECT @request_hash::TEXT, @user_code::TEXT, @name::TEXT, @publish::TEXT[], @subscribe::TEXT[], @key_hash::TEXT, NOW() + INTERVAL '10 minutes'
WHERE (SELECT count(*) FROM tongmun.key_requests WHERE status = 'pending') < 1000
RETURNING user_code, expires_at;

-- name: KeyRequestPoll :one
SELECT name, (CASE WHEN status = 'pending' AND expires_at <= NOW() THEN 'expired' ELSE status END)::TEXT AS state
FROM tongmun.key_requests WHERE request_hash = @request_hash;

-- name: KeyRequestShow :one
SELECT user_code, name, publish, subscribe, expires_at,
    (CASE WHEN status = 'pending' AND expires_at <= NOW() THEN 'expired' ELSE status END)::TEXT AS state
FROM tongmun.key_requests WHERE user_code = @user_code;
