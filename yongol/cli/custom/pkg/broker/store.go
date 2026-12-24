package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tangine/tangine/go/pkg/tangine"

	"pyeonjeon/internal/tangdown/cli/services/policy"
)

// deliveries.pending은 현재 연결에서 아직 보내지 않은 배달이다. 새 연결의
// 첫 등록이 미확인 배달을 다시 pending으로 돌린다. delivered_at은 한 번이라도
// 보냈다는 기록이므로 되돌리지 않는다.
const schema = `
CREATE SCHEMA IF NOT EXISTS pyeonjeon;
CREATE TABLE IF NOT EXISTS pyeonjeon.approvals (
	instance   text PRIMARY KEY,
	token_hash text UNIQUE,
 cert_uri text UNIQUE,
 CHECK ((token_hash IS NOT NULL) <> (cert_uri IS NOT NULL)),
	cert_hash  text NOT NULL DEFAULT '',
	expires_at timestamptz NOT NULL,
	revoked_at timestamptz,
	publish    text[] NOT NULL,
	subscribe  text[] NOT NULL
);
CREATE TABLE IF NOT EXISTS pyeonjeon.registrations (
	instance      text PRIMARY KEY REFERENCES pyeonjeon.approvals (instance),
	publish       text[] NOT NULL,
	subscribe     text[] NOT NULL,
	registered_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS pyeonjeon.messages (
	publisher   text NOT NULL REFERENCES pyeonjeon.approvals (instance),
	id          text NOT NULL,
	seq         bigint GENERATED ALWAYS AS IDENTITY UNIQUE,
	topic       text NOT NULL,
	occurred_at text NOT NULL,
	subject     text NOT NULL,
	payload     text NOT NULL,
	accepted_at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (publisher, id)
);
CREATE TABLE IF NOT EXISTS pyeonjeon.deliveries (
	instance     text NOT NULL REFERENCES pyeonjeon.approvals (instance),
	publisher    text NOT NULL,
	id           text NOT NULL,
	pending      boolean NOT NULL DEFAULT true,
	delivered_at timestamptz,
	acked_at     timestamptz,
	PRIMARY KEY (instance, publisher, id),
	FOREIGN KEY (publisher, id) REFERENCES pyeonjeon.messages (publisher, id)
);
CREATE INDEX IF NOT EXISTS deliveries_pending ON pyeonjeon.deliveries (instance) WHERE pending;
`

type facts = map[string]any

type check func(tangine.Context, tangine.Backing) (float64, any)

type reason struct {
	code  string
	holds check
}

type approval struct {
	valid              bool
	publish, subscribe []string
}

func setup(ctx context.Context, db *pgxpool.Pool) error {
	return transact(ctx, db, func(tx pgx.Tx) error {
		// IF NOT EXISTS만으로는 동시에 기동한 서버끼리 충돌할 수 있다.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('pyeonjeon.setup'))`); err != nil {
			return err
		}
		var ready bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('pyeonjeon.approvals') IS NOT NULL AND to_regclass('pyeonjeon.registrations') IS NOT NULL AND to_regclass('pyeonjeon.messages') IS NOT NULL AND to_regclass('pyeonjeon.deliveries') IS NOT NULL`).Scan(&ready); err != nil || ready {
			return err
		}
		_, err := tx.Exec(ctx, schema)
		return err
	})
}

func handle(ctx context.Context, db *pgxpool.Pool, instance string, acred credential, registered bool, req frame) (frame, error) {
	var res frame
	err := transact(ctx, db, func(tx pgx.Tx) error {
		acl, err := authenticate(ctx, tx, instance, acred)
		if err != nil {
			return err
		}
		message := facts{
			"text": true, "json": true, "fields": true, "size": 0,
			"type": req.Type, "version": req.Version,
		}
		switch req.Type {
		case "register", "unregister":
			message["own"] = req.Instance == instance
		case "publish":
			message["own"] = req.Publisher == instance
		}
		c := tangine.NewContext()
		c.Set("connection", facts{"authenticated": acl.valid, "idle": true, "registered": registered})
		c.Set("message", message)

		common := []reason{
			{"인증 안 됨", policy.CheckingInjeungAnDoem},
			{"버전 다름", policy.CheckingBeojeonDareum},
			{"모르는 종류", policy.CheckingMoreuneunJongryu},
		}
		if holds(c, policy.CheckingYocheongBateum) {
			switch {
			case holds(c, policy.CheckingDeungrokYocheong):
				res, err = register(ctx, tx, c, acl, instance, registered, req)
				return err
			case holds(c, policy.CheckingHaejeYocheong):
				res, err = unregister(ctx, tx, c, instance)
				return err
			case holds(c, policy.CheckingBalhaengYocheong):
				res, err = publish(ctx, tx, c, acl, instance, req)
				return err
			case holds(c, policy.CheckingHwakinYocheong):
				res, err = acknowledge(ctx, tx, c, instance, req)
				return err
			}
		}
		res, err = reject(c, common...)
		return err
	})
	if err != nil {
		return frame{}, err
	}
	return res, nil
}

func next(ctx context.Context, db *pgxpool.Pool, instance string, acred credential) (frame, error) {
	var res frame
	err := transact(ctx, db, func(tx pgx.Tx) error {
		acl, err := authenticate(ctx, tx, instance, acred)
		if err != nil {
			return err
		}
		c := tangine.NewContext()
		// 후보 조회가 registrations를 조인하므로 행이 나오면 등록이 있다.
		c.Set("connection", facts{"authenticated": acl.valid, "registered": true})
		if holds(c, policy.CheckingInjeungAnDoem) {
			return nil
		}

		found := frame{Type: "delivery", Version: 1}
		var payload string
		var subscribed, unacked bool
		err = tx.QueryRow(ctx, `
			SELECT m.publisher, m.id, m.topic, m.occurred_at, m.subject, m.payload,
			       m.topic = ANY (r.subscribe), d.acked_at IS NULL
			FROM pyeonjeon.deliveries d
			JOIN pyeonjeon.messages m USING (publisher, id)
			JOIN pyeonjeon.registrations r ON r.instance = d.instance
			WHERE d.instance = $1 AND d.pending AND d.acked_at IS NULL
			  AND m.topic = ANY (r.subscribe) AND m.topic = ANY ($2::text[])
			ORDER BY m.seq
			LIMIT 1`, instance, acl.subscribe).
			Scan(&found.Publisher, &found.ID, &found.Topic, &found.OccurredAt, &found.Subject, &payload,
				&subscribed, &unacked)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		c.Set("delivery", facts{
			"registered":    true,
			"subscribed":    subscribed,
			"topic-allowed": slices.Contains(acl.subscribe, found.Topic),
			"unacked":       unacked,
		})
		if !holds(c, policy.CheckingBaedalHeoyong) {
			return nil
		}
		if _, err = tx.Exec(ctx, `
			UPDATE pyeonjeon.deliveries
			SET pending = false, delivered_at = COALESCE(delivered_at, clock_timestamp())
			WHERE instance = $1 AND publisher = $2 AND id = $3`,
			instance, found.Publisher, found.ID); err != nil {
			return err
		}
		found.Payload = json.RawMessage(payload)
		res = found
		return nil
	})
	if err != nil {
		return frame{}, err
	}
	return res, nil
}

func register(ctx context.Context, tx pgx.Tx, c tangine.Context, acl approval, instance string, registered bool, req frame) (frame, error) {
	c.Set("registration", facts{
		"publish-allowed":   containsAll(acl.publish, req.Publish),
		"subscribe-allowed": containsAll(acl.subscribe, req.Subscribe),
	})
	if !holds(c, policy.CheckingDeungrokHeoyong) {
		return reject(c,
			reason{"본인 아님", policy.CheckingBoninAnim},
			reason{"발행 주제 권한 없음", policy.CheckingBalhaengJujeGwonhanEopeum},
			reason{"구독 주제 권한 없음", policy.CheckingGudokJujeGwonhanEopeum})
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO pyeonjeon.registrations (instance, publish, subscribe) VALUES ($1, $2, $3)
		ON CONFLICT (instance) DO UPDATE
		SET publish = EXCLUDED.publish, subscribe = EXCLUDED.subscribe, registered_at = now()`,
		instance, req.Publish, req.Subscribe); err != nil {
		return frame{}, err
	}
	// 같은 연결의 재등록은 이미 보낸 배달을 다시 보내지 않는다.
	if !registered {
		if _, err := tx.Exec(ctx, `
			UPDATE pyeonjeon.deliveries SET pending = true
			WHERE instance = $1 AND acked_at IS NULL AND NOT pending`, instance); err != nil {
			return frame{}, err
		}
	}
	if registered {
		if _, err := tx.Exec(ctx, `UPDATE pyeonjeon.deliveries d SET pending=true FROM pyeonjeon.messages m WHERE d.publisher=m.publisher AND d.id=m.id AND d.instance=$1 AND d.acked_at IS NULL AND NOT d.pending AND NOT(m.topic=ANY($2::text[]))`, instance, req.Subscribe); err != nil {
			return frame{}, err
		}
	}
	return frame{Type: "registered", Version: 1, Instance: instance}, nil
}

func unregister(ctx context.Context, tx pgx.Tx, c tangine.Context, instance string) (frame, error) {
	if !holds(c, policy.CheckingHaejeHeoyong) {
		return reject(c, reason{"본인 아님", policy.CheckingBoninAnim})
	}
	if _, err := tx.Exec(ctx, `DELETE FROM pyeonjeon.registrations WHERE instance = $1`, instance); err != nil {
		return frame{}, err
	}
	return frame{Type: "unregistered", Version: 1, Instance: instance}, nil
}

func publish(ctx context.Context, tx pgx.Tx, c tangine.Context, acl approval, instance string, req frame) (frame, error) {
	var topicRegistered bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM pyeonjeon.registrations WHERE instance = $1 AND $2 = ANY (publish))`,
		instance, req.Topic).Scan(&topicRegistered); err != nil {
		return frame{}, err
	}
	var old frame
	var payload string
	stored, same := true, false
	err := tx.QueryRow(ctx, `
		SELECT topic, occurred_at, subject, payload FROM pyeonjeon.messages
		WHERE publisher = $1 AND id = $2`, req.Publisher, req.ID).
		Scan(&old.Topic, &old.OccurredAt, &old.Subject, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		stored = false
	} else if err != nil {
		return frame{}, err
	} else if old.Topic == req.Topic && old.OccurredAt == req.OccurredAt && old.Subject == req.Subject {
		if same, err = sameJSON([]byte(payload), req.Payload); err != nil {
			return frame{}, err
		}
	}
	c.Set("publication", facts{
		"topic-registered": topicRegistered,
		"topic-allowed":    slices.Contains(acl.publish, req.Topic),
		"stored":           stored,
		"same":             same,
	})

	accepted := frame{Type: "accepted", Version: 1, Instance: instance, Publisher: req.Publisher, ID: req.ID}
	if holds(c, policy.CheckingBalhaengJaejeonsong) {
		return accepted, nil
	}
	if !holds(c, policy.CheckingSaeBalhaeng) {
		return reject(c,
			reason{"본인 아님", policy.CheckingBoninAnim},
			reason{"등록 전 요청", policy.CheckingDeungrokJeonYocheong},
			reason{"등록 안 된 발행 주제", policy.CheckingDeungrokAnDoenBalhaengJuje},
			reason{"허용 안 된 발행 주제", policy.CheckingHeoyongAnDoenBalhaengJuje},
			reason{"발행 내용 충돌", policy.CheckingBalhaengNaeyongChungdol})
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO pyeonjeon.messages (publisher, id, topic, occurred_at, subject, payload)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		req.Publisher, req.ID, req.Topic, req.OccurredAt, req.Subject, string(req.Payload)); err != nil {
		return frame{}, err
	}
	targets, err := recipients(ctx, tx, req.Topic)
	if err != nil {
		return frame{}, err
	}
	if len(targets) > 0 {
		if _, err := tx.Exec(ctx, `
			INSERT INTO pyeonjeon.deliveries (instance, publisher, id)
			SELECT target, $2, $3 FROM unnest($1::text[]) AS target`,
			targets, req.Publisher, req.ID); err != nil {
			return frame{}, err
		}
	}
	return accepted, nil
}

func recipients(ctx context.Context, tx pgx.Tx, topic string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT r.instance,
		       a.revoked_at IS NULL AND a.expires_at > clock_timestamp(),
		       $1 = ANY (r.subscribe),
		       $1 = ANY (a.subscribe)
		FROM pyeonjeon.registrations r
		JOIN pyeonjeon.approvals a USING (instance)
		ORDER BY r.instance`, topic)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var targets []string
	for rows.Next() {
		var target string
		var valid, subscribed, allowed bool
		if err := rows.Scan(&target, &valid, &subscribed, &allowed); err != nil {
			return nil, err
		}
		c := tangine.NewContext()
		c.Set("delivery", facts{"registered": valid, "subscribed": subscribed, "topic-allowed": allowed})
		if holds(c, policy.CheckingJeondalGirokDaesang) {
			targets = append(targets, target)
		}
	}
	return targets, rows.Err()
}

func acknowledge(ctx context.Context, tx pgx.Tx, c tangine.Context, instance string, req frame) (frame, error) {
	var delivered, recorded bool
	err := tx.QueryRow(ctx, `
		SELECT delivered_at IS NOT NULL, acked_at IS NOT NULL FROM pyeonjeon.deliveries
		WHERE instance = $1 AND publisher = $2 AND id = $3`, instance, req.Publisher, req.ID).
		Scan(&delivered, &recorded)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return frame{}, err
	}
	c.Set("ack", facts{"delivered": delivered, "recorded": recorded})

	acked := frame{Type: "acked", Version: 1, Publisher: req.Publisher, ID: req.ID}
	if holds(c, policy.CheckingSusinHwakinBanbok) {
		return acked, nil
	}
	if !holds(c, policy.CheckingCheotSusinHwakin) {
		return reject(c,
			reason{"등록 전 요청", policy.CheckingDeungrokJeonYocheong},
			reason{"확인할 배달 없음", policy.CheckingHwakinhalBaedalEopeum})
	}
	if _, err := tx.Exec(ctx, `
		UPDATE pyeonjeon.deliveries SET acked_at = clock_timestamp(), pending = false
		WHERE instance = $1 AND publisher = $2 AND id = $3`,
		instance, req.Publisher, req.ID); err != nil {
		return frame{}, err
	}
	return acked, nil
}

// 같은 인스턴스의 명령과 배달을 직렬화한다. 승인 목록은 읽기 전용이다.
// 접속 후 승인 행이 바뀌면 새 요청에는 재인증이 필요하다.
func authenticate(ctx context.Context, tx pgx.Tx, instance string, acred credential) (approval, error) {
	var a approval
	if acred.cert != "" && !time.Now().Before(acred.until) {
		return a, nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('pyeonjeon.identity'),hashtext($1))`, instance); err != nil {
		return a, err
	}
	err := tx.QueryRow(ctx, `
		SELECT publish, subscribe, revoked_at IS NULL AND expires_at > clock_timestamp()
		FROM pyeonjeon.approvals
		WHERE instance = $4 AND xmin::text=$5 AND `+matchCredential, acred.hash, acred.uri, acred.cert, instance, acred.revision).
		Scan(&a.publish, &a.subscribe, &a.valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return approval{}, nil
	}
	if err != nil {
		return approval{}, err
	}
	return a, err
}

func transact(ctx context.Context, db *pgxpool.Pool, fn func(pgx.Tx) error) (err error) {
	// 생성된 정책 함수는 평가 오류를 panic(error)로 알린다.
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(error)
			if _, bug := r.(runtime.Error); !ok || bug {
				panic(r)
			}
			err = fmt.Errorf("evaluate policy: %w", e)
		}
	}()
	return pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn)
}

func holds(c tangine.Context, f check) bool {
	v, _ := f(c, nil)
	return v > 0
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
