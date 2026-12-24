-- name: UserSignIn :one
-- 처음 보는 계정이면 새로 적고, 아는 계정이면 이메일만 새 값으로 바꾼다.
INSERT INTO tongmun.users (id, issuer, subject, email) VALUES (@id, @issuer, @subject, @email)
ON CONFLICT (issuer, subject) DO UPDATE SET email = EXCLUDED.email
RETURNING id, email;

-- name: UserFindByID :one
SELECT id, email FROM tongmun.users WHERE id = @id;
