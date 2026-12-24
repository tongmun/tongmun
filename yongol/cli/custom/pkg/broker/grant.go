package broker

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tangine/tangine/go/pkg/tangine"

	"tongmun/internal/tangdown/cli/services/policy"
)

var (
	// ErrNameTaken은 그 이름을 이 주인에게 줄 수 없다는 뜻이다. 끊긴 승인도 이름을 차지한다.
	ErrNameTaken = errors.New("이미 있는 이름입니다")
	// ErrKeyUsed는 갱신하면서 지금 쓰는 키를 그대로 보냈다는 뜻이다.
	ErrKeyUsed = errors.New("이미 등록된 키입니다")
)

// expiry는 기간($6, 마이크로초)을 만료 시각으로 바꾼다. 0이면 시한이 없다.
const expiry = `CASE WHEN $6::bigint = 0 THEN 'infinity' ELSE clock_timestamp() + $6::bigint * interval '1 microsecond' END`

// GrantKey는 https 문의 키를 승인한다. 키의 이름이 발행자이고, 발급된 때부터 받을 주제를 구독한다.
// owner는 tongmun.users의 id, keyHash는 키 전체의 SHA-256(소문자 16진수), lifetime은 지금부터의 기간(0이면 시한 없음)이다.
// 같은 주인이 자기 이름을 다시 청했으면 그 키를 새 키로 바꾼다. 줄 수 없는 이름이면 아무것도 바꾸지 않고
// ErrNameTaken을 돌려준다. 커밋은 부른 쪽이 한다.
func GrantKey(ctx context.Context, tx pgx.Tx, owner, name, keyHash string, publish, subscribe []string, lifetime time.Duration) error {
	raw, err := hex.DecodeString(keyHash)
	if err != nil || len(raw) != 32 || hex.EncodeToString(raw) != keyHash {
		return errors.New("키 해시는 소문자 16진수 64자여야 합니다")
	}
	if owner == "" || !valid(name) || !topics(publish) || !topics(subscribe) {
		return errors.New("키의 주인, 이름, 주제를 확인하세요")
	}
	if lifetime != 0 && lifetime < time.Microsecond {
		return errors.New("키의 기간을 확인하세요")
	}
	// 이 이름으로 하던 요청과 배달을 먼저 끝낸다. 커밋한 뒤에는 옛 키로 아무것도 시작하지 못한다.
	if err := lock(ctx, tx, name); err != nil {
		return err
	}
	done, err := tx.Exec(ctx, `
		INSERT INTO tongmun.approvals (instance, token_hash, publish, subscribe, owner, expires_at)
		VALUES ($1, $2, $3, $4, $5, `+expiry+`)
		ON CONFLICT (instance) DO NOTHING`, name, keyHash, publish, subscribe, owner, lifetime.Microseconds())
	if err != nil {
		return err
	}
	if done.RowsAffected() == 0 {
		if err := renew(ctx, tx, owner, name, keyHash, publish, subscribe, lifetime); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO tongmun.registrations (instance, publish, subscribe) VALUES ($1, $2, $3)
		ON CONFLICT (instance) DO UPDATE
		SET publish = EXCLUDED.publish, subscribe = EXCLUDED.subscribe, registered_at = now()`, name, publish, subscribe)
	return err
}

// renew는 이름의 키, 주제, 만료 시각을 바꾼다. 메시지와 전달 기록은 이름에 달려 있어 그대로 이어진다.
func renew(ctx context.Context, tx pgx.Tx, owner, name, keyHash string, publish, subscribe []string, lifetime time.Duration) error {
	var revision string
	var same, revoked, token, reused bool
	if err := tx.QueryRow(ctx, `
		SELECT xmin::text, owner IS NOT DISTINCT FROM $2, revoked_at IS NOT NULL, token_hash IS NOT NULL, token_hash IS NOT DISTINCT FROM $3
		FROM tongmun.approvals WHERE instance = $1`, name, owner, keyHash).
		Scan(&revision, &same, &revoked, &token, &reused); err != nil {
		return err
	}
	c := tangine.NewContext()
	c.Set("key", facts{"same-owner": same, "revoked": revoked, "token": token})
	if !holds(c, policy.CheckingKiGaengsinHeoyong) {
		return ErrNameTaken
	}
	if reused {
		return ErrKeyUsed
	}
	// 판정한 뒤에 관리자가 행을 바꿨으면(철회 등) 덮어쓰지 않는다. 다시 허락하면 바뀐 행으로 판정한다.
	done, err := tx.Exec(ctx, `
		UPDATE tongmun.approvals SET token_hash = $2, publish = $3, subscribe = $4, expires_at = `+expiry+`
		WHERE instance = $1 AND xmin::text = $5`, name, keyHash, publish, subscribe, revision, lifetime.Microseconds())
	if err != nil {
		return err
	}
	if done.RowsAffected() == 0 {
		return errors.New("승인이 방금 바뀌었습니다. 다시 허락하세요")
	}
	return nil
}
