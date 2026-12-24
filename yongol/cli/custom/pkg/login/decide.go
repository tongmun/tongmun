package login

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	tm "github.com/tangine/tangine/go/pkg/tangine"
	tmerrors "github.com/tangine/tangstd/go/pkg/errors"

	"tongmun/internal/tangdown/cli/services/policy"
	"tongmun/pkg/broker"
)

// 용골 모델의 트랜잭션은 사용자 코드에서 꺼낼 수 없다. 청의 상태와 키를 함께
// 쓰려고 연결을 따로 둔다. 연결은 처음 쓸 때 맺는다.
var pool = sync.OnceValues(func() (*pgxpool.Pool, error) {
	return pgxpool.New(context.Background(), "")
})

type facts = map[string]any

var errNotAllowed = tmerrors.New(http.StatusForbidden, "not_allowed", "이 계정으로는 청을 정할 수 없습니다")

// invited는 이메일이 지금 허용 목록에 있는지다.
func invited(email string) bool { return slices.Contains(allowed(), lower(email)) }

// 키를 허락하거나 갱신한 때부터 쓸 수 있는 기간. 0이면 시한이 없다.
const keyLifetime time.Duration = 0

// 중개는 개인 키를 볼 때마다 소유자가 지금도 로그인할 수 있는 사람인지 여기에 묻는다.
// 로그인이 꺼졌거나 허용 목록이 비면 아무도 아니다.
func init() { broker.AdmitOwners(owner) }

func owner(email string) bool { return isOpen() && invited(email) }

// Admit은 로그인한 뒤에 허용 목록에서 빠진 사람을 막는다. 토큰은 끝날 때까지 살아 있으므로 작업마다 부른다.
func Admit(c tm.Context, b tm.Backing) error {
	email, err := tm.Arg[string](c, b, "email")
	if err != nil {
		return err
	}
	return judged(func() error {
		c := tm.NewContext()
		c.Set("approver", facts{"allowed": invited(email)})
		if holds(c, policy.CheckingHeoyongAnDoenSaram) {
			return errNotAllowed
		}
		return nil
	})
}

// Approve는 청을 허락하고 같은 트랜잭션에서 키를 만들거나 갱신한다.
func Approve(c tm.Context, b tm.Backing) error { return decide(c, b, "approved") }

// Deny는 청을 거절한다.
func Deny(c tm.Context, b tm.Backing) error { return decide(c, b, "denied") }

func decide(c tm.Context, b tm.Backing, status string) error {
	var in [3]string
	for i, field := range []string{"user-code", "user-id", "email"} {
		v, err := tm.Arg[string](c, b, field)
		if err != nil {
			return err
		}
		in[i] = v
	}
	db, err := pool()
	if err != nil {
		return errors.New("login: 데이터베이스에 연결하지 못했습니다")
	}
	var name string
	var refusal error
	ctx := tm.GoContext(c)
	err = judged(func() error {
		return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			name, refusal, err = settle(ctx, tx, in[0], in[1], in[2], status)
			return err
		})
	})
	if err != nil {
		return err
	}
	if refusal != nil {
		return refusal
	}
	if err := b.Set(c, "status", status); err != nil {
		return err
	}
	return b.Set(c, "name", name)
}

// settle은 청을 정한다. refusal은 키를 만들지 못해 청을 거절로 끝냈다는 답이다.
// 이때도 거절한 기록은 저장해야 하므로 err와 가른다.
func settle(ctx context.Context, tx pgx.Tx, code, user, email, status string) (name string, refusal error, err error) {
	var id int64
	var stored, keyHash string
	var publish, subscribe []string
	var alive, second bool
	// 잠근 뒤에 상태를 읽으므로 동시에 눌러도 하나만 성립한다.
	err = tx.QueryRow(ctx, `
		SELECT id, name, publish, subscribe, key_hash, status, expires_at > clock_timestamp()
		FROM tongmun.key_requests WHERE user_code = $1 FOR UPDATE`, code).
		Scan(&id, &name, &publish, &subscribe, &keyHash, &stored, &alive)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, tmerrors.New(http.StatusNotFound, "not_found", "그런 확인 코드의 청이 없습니다")
	}
	if err != nil {
		return "", nil, err
	}
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM tongmun.user_mfa WHERE user_id = $1 AND confirmed_at IS NOT NULL)`, user).
		Scan(&second); err != nil {
		return "", nil, err
	}
	c := tm.NewContext()
	c.Set("login", facts{"status": stored, "alive": alive})
	c.Set("approver", facts{"second-factor": second, "allowed": invited(email)})
	if !holds(c, policy.CheckingCheongGyeoljeongHeoyong) {
		switch {
		case holds(c, policy.CheckingInjeungAepEopneunSaram), holds(c, policy.CheckingHeoyongAnDoenSaram):
			return "", nil, errNotAllowed
		case holds(c, policy.CheckingImiJeonghanCheong):
			return "", nil, tmerrors.New(http.StatusConflict, "already_decided", "이미 정한 청입니다")
		case holds(c, policy.CheckingKkeutnanCheong):
			return "", nil, tmerrors.New(http.StatusConflict, "expired", "청이 끝났습니다. 명령을 다시 실행하세요")
		}
		return "", nil, errors.New("login: 정책이 사유 없이 거절했습니다")
	}
	if status == "approved" {
		// 저장점을 두어 키를 만들지 못해도 청을 거절로 끝내는 쓰기가 남게 한다.
		err := pgx.BeginFunc(ctx, tx, func(point pgx.Tx) error {
			return broker.GrantKey(ctx, point, user, name, keyHash, publish, subscribe, keyLifetime)
		})
		var dup *pgconn.PgError
		switch {
		case errors.Is(err, broker.ErrNameTaken):
			status, refusal = "denied", tmerrors.New(http.StatusConflict, "name_taken", "이미 쓰는 이름이라 거절했습니다. 다른 이름으로 다시 청하세요")
		case errors.Is(err, broker.ErrKeyUsed), errors.As(err, &dup) && dup.Code == "23505":
			status, refusal = "denied", tmerrors.New(http.StatusConflict, "key_used", "이미 등록된 이름이나 키라서 거절했습니다. 명령을 다시 실행하세요")
		case err != nil:
			return "", nil, err
		}
	}
	_, err = tx.Exec(ctx, `
		UPDATE tongmun.key_requests SET status = $2, decided_at = clock_timestamp(), decided_by = $3
		WHERE id = $1`, id, status, user)
	return name, refusal, err
}

// 생성된 정책 함수는 평가 오류를 panic(error)로 알린다.
func judged(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(error)
			if _, bug := r.(runtime.Error); !ok || bug {
				panic(r)
			}
			err = fmt.Errorf("evaluate policy: %w", e)
		}
	}()
	return fn()
}

func holds(c tm.Context, f func(tm.Context, tm.Backing) (float64, any)) bool {
	v, _ := f(c, nil)
	return v > 0
}
