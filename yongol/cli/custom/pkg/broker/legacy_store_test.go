package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tangine/tangine/go/pkg/tangine"
)

// schema는 승인과 원장을 한 저장소에 둔다. 조각의 순서는 0.1.1에서 올리는 순서다.
const schema = approvalSchema + ledgerSchema + userSchema + ledgerUpgrade + loginSchema + filesSchema

// deliveries.pending은 현재 연결에서 아직 보내지 않은 배달이다. 새 연결의
// 첫 등록이 미확인 배달을 다시 pending으로 돌린다. delivered_at은 한 번이라도
// 보냈다는 기록이므로 되돌리지 않는다.
const ledgerSchema = `CREATE TABLE IF NOT EXISTS tongmun.registrations (
	instance      text PRIMARY KEY REFERENCES tongmun.approvals (instance),
	publish       text[] NOT NULL,
	subscribe     text[] NOT NULL,
	registered_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS tongmun.messages (
	publisher   text NOT NULL REFERENCES tongmun.approvals (instance),
	id          text NOT NULL,
	seq         bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
	topic       text NOT NULL,
	occurred_at text NOT NULL,
	subject     text NOT NULL,
	payload     text NOT NULL,
	accepted_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (publisher, id)
);
CREATE TABLE IF NOT EXISTS tongmun.deliveries (
	instance     text NOT NULL REFERENCES tongmun.approvals (instance),
	publisher    text NOT NULL,
	id           text NOT NULL,
	pending      boolean NOT NULL DEFAULT true,
	delivered_at timestamptz,
	acked_at     timestamptz,
	PRIMARY KEY (instance, publisher, id),
	FOREIGN KEY (publisher, id) REFERENCES tongmun.messages (publisher, id)
);
CREATE INDEX IF NOT EXISTS deliveries_pending ON tongmun.deliveries (instance) WHERE pending;
`

const ledgerUpgrade = `ALTER TABLE tongmun.messages ADD COLUMN IF NOT EXISTS reply_publisher text;
ALTER TABLE tongmun.messages ADD COLUMN IF NOT EXISTS reply_id text CHECK ((reply_publisher IS NULL) = (reply_id IS NULL));
CREATE INDEX IF NOT EXISTS deliveries_unacked ON tongmun.deliveries (instance) WHERE acked_at IS NULL;
`

const complete = `
SELECT ` + approvalReady + ` AND to_regclass('tongmun.registrations') IS NOT NULL
   AND to_regclass('tongmun.messages') IS NOT NULL AND to_regclass('tongmun.deliveries') IS NOT NULL
   AND ` + loginReady + ` AND to_regclass('tongmun.deliveries_unacked') IS NOT NULL
   AND (SELECT count(*) = 4 FROM pg_attribute WHERE NOT attisdropped AND (
        ` + approvalColumns + ` OR
        attrelid = to_regclass('tongmun.messages') AND attname IN ('reply_publisher', 'reply_id')))`

func setup(ctx context.Context, db *pgxpool.Pool) error {
	return transact(ctx, db, func(tx pgx.Tx) error {
		if err := prepare(ctx, tx, complete, schema); err != nil {
			return err
		}
		return setupRetention(ctx, tx)
	})
}

func reject(c tangine.Context, reasons ...reason) (frame, error) {
	for _, r := range reasons {
		if holds(c, r.holds) {
			return frame{Type: "error", Version: 1, Code: r.code}, nil
		}
	}
	return frame{}, errors.New("policy refused the request without a reason")
}

func containsAll(allowed, requested []string) bool {
	for _, topic := range requested {
		if !slices.Contains(allowed, topic) {
			return false
		}
	}
	return true
}

// sameJSON은 공백과 키 순서만 다른 본문을 같게 본다. 숫자는 표기대로 비교한다.
func sameJSON(a, b []byte) (bool, error) {
	var x, y any
	for _, v := range []struct {
		data []byte
		to   *any
	}{{a, &x}, {b, &y}} {
		d := json.NewDecoder(bytes.NewReader(v.data))
		d.UseNumber()
		if err := d.Decode(v.to); err != nil {
			return false, err
		}
	}
	return reflect.DeepEqual(x, y), nil
}

// 이전 배달 기록을 재현하는 합성 DB에만 옛 키 등록을 적용한다.
const legacyViews = `


CREATE OR REPLACE VIEW tongmun.file_publications WITH (security_barrier=true) AS
SELECT m.publisher,m.id,m.accepted_at,
 EXISTS(SELECT 1 FROM tongmun.deliveries d WHERE d.publisher=m.publisher AND d.id=m.id
   AND d.acked_at IS NULL AND d.expired_at IS NULL) AS unacked
FROM tongmun.messages m
WHERE EXISTS(SELECT 1 FROM tongmun.files f WHERE f.owner=m.publisher AND f.message_id=m.id);
CREATE OR REPLACE VIEW tongmun.file_readers WITH (security_barrier=true) AS
SELECT m.publisher,m.id,m.accepted_at,d.instance,m.topic,
 COALESCE(m.topic=ANY(CASE WHEN a.owner IS NOT NULL AND a.token_hash IS NOT NULL THEN a.subscribe ELSE r.subscribe END),false) AS subscribed,
 d.delivered_at IS NOT NULL AS delivered,d.acked_at IS NULL AS unacked,
 m.reply_publisher IS NOT NULL AS reply,m.reply_publisher IS NOT DISTINCT FROM d.instance AS requester
FROM tongmun.messages m
JOIN tongmun.deliveries d USING (publisher,id)
JOIN tongmun.approvals a ON a.instance=d.instance
LEFT JOIN tongmun.registrations r ON r.instance=d.instance
WHERE m.cleared_at IS NULL AND d.expired_at IS NULL
 AND a.revoked_at IS NULL AND a.expires_at > statement_timestamp() AND m.topic = ANY(a.subscribe)
 AND (m.recipient='' OR m.recipient=d.instance)
 AND (m.reply_publisher IS NULL OR m.reply_publisher=d.instance)
 AND EXISTS(SELECT 1 FROM tongmun.files f WHERE f.owner=m.publisher AND f.message_id=m.id
 AND f.status='ready' AND CASE WHEN pg_input_is_valid(m.payload,'jsonb') THEN
    f.file IN (m.payload::jsonb->>'file',m.payload::jsonb->>'file_id') ELSE false END);

CREATE FUNCTION tongmun.legacy_register() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.owner IS NOT NULL AND NEW.token_hash IS NOT NULL THEN
 INSERT INTO tongmun.registrations(instance,publish,subscribe) VALUES(NEW.instance,NEW.publish,NEW.subscribe)
 ON CONFLICT(instance) DO UPDATE SET publish=EXCLUDED.publish,subscribe=EXCLUDED.subscribe;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER legacy_register AFTER INSERT OR UPDATE OF token_hash ON tongmun.approvals FOR EACH ROW EXECUTE FUNCTION tongmun.legacy_register();
`
