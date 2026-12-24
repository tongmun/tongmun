package broker

import (
	"context"
	"encoding/hex"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ErrNameTaken은 그 이름의 승인이 이미 있다는 뜻이다. 끊긴 승인도 이름을 차지한다.
var ErrNameTaken = errors.New("이미 있는 이름입니다")

// GrantKey는 https 문의 키를 승인한다. 키의 이름이 발행자이고, 발급된 때부터 받을 주제를 구독한다.
// owner는 tongmun.users의 id, keyHash는 키 전체의 SHA-256(소문자 16진수)이다.
// 이름이 이미 있으면 아무것도 바꾸지 않고 ErrNameTaken을 돌려준다. 커밋은 부른 쪽이 한다.
func GrantKey(ctx context.Context, tx pgx.Tx, owner, name, keyHash string, publish, subscribe []string) error {
	raw, err := hex.DecodeString(keyHash)
	if err != nil || len(raw) != 32 || hex.EncodeToString(raw) != keyHash {
		return errors.New("키 해시는 소문자 16진수 64자여야 합니다")
	}
	if owner == "" || !valid(name) || !topics(publish) || !topics(subscribe) {
		return errors.New("키의 주인, 이름, 주제를 확인하세요")
	}
	done, err := tx.Exec(ctx, `
		INSERT INTO tongmun.approvals (instance, token_hash, expires_at, publish, subscribe, owner)
		VALUES ($1, $2, 'infinity', $3, $4, $5)
		ON CONFLICT (instance) DO NOTHING`, name, keyHash, publish, subscribe, owner)
	if err != nil {
		return err
	}
	if done.RowsAffected() == 0 {
		return ErrNameTaken
	}
	_, err = tx.Exec(ctx, `INSERT INTO tongmun.registrations (instance, publish, subscribe) VALUES ($1, $2, $3)`, name, publish, subscribe)
	return err
}
