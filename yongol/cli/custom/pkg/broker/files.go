package broker

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tangine/tangine/go/pkg/tangine"
	service "github.com/tangine/tangstd/go/pkg/errors"

	"tongmun/internal/tangdown/cli/services/policy"
)

// 파일은 (올린 이름, 메시지 id)에 묶인다. 그 메시지를 받을 이가 곧 파일을 받을 이다.
// 이름의 잠금(authenticate) 안에서 고치므로 올리기, 끝맺기, 발행, 정리가 한 줄로 선다. 저장소를 부르는 동안에는 잠그지 않는다.

const (
	filePrefix    = "tmf1_"
	maxFile       = 1 << 30
	maxOwnerFiles = 100      // 이름 하나가 함께 둘 수 있는 파일의 수
	maxOwnerBytes = 1 << 30  // 와 그 합
	uploadAge     = "1 hour" // 청한 뒤 발행까지. 넘으면 지운다
	fileRecord    = "7 days" // 지운 파일의 기록. 같은 id의 재발행을 견주는 기간과 같다
	filesEvery    = time.Minute
	urlHold       = 3 * time.Minute // 요청을 처리하는 동안 정리하지 않는다
)

const storeLocal = "local"
const filesStoreEnv = "TONGMUN_FILES_STORE"

func openFiles(_ context.Context) (*folder, error) {
	if v := os.Getenv(filesStoreEnv); v != "" && v != storeLocal {
		return nil, errors.New("로컬 파일 저장소만 지원합니다")
	}
	dir := os.Getenv(filesDirEnv)
	if dir == "" {
		return nil, nil
	}
	d, err := openFolder(dir)
	if err != nil {
		return nil, fmt.Errorf("파일을 둘 폴더를 쓸 수 없습니다. %s를 확인하세요: %w", filesDirEnv, err)
	}
	return d, nil
}

// fileAge는 메시지가 접수된 뒤 파일을 두는 가장 긴 기간이다. 미확인 메시지의 원문과 함께 끝난다.
func fileAge() time.Duration { return unackedFor }

// 내용, 파일 이름, 실제 경로는 두지 않는다. 설명은 dbs/main/files.sql에 있다.
const filesSchema = `
CREATE TABLE IF NOT EXISTS tongmun.files (
	file       TEXT PRIMARY KEY,
	owner      TEXT NOT NULL REFERENCES tongmun.approvals (instance),
	message_id TEXT NOT NULL,
	size       BIGINT NOT NULL,
	sha256     TEXT NOT NULL,
	store      TEXT NOT NULL CHECK (store IN ('local', 's3')),
	object     TEXT NOT NULL UNIQUE,
	status     TEXT NOT NULL DEFAULT 'uploading' CHECK (status IN ('uploading', 'ready', 'removing', 'removed')),
	started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
	url_until  TIMESTAMPTZ NOT NULL,
	UNIQUE (owner, message_id, sha256)
);
CREATE INDEX IF NOT EXISTS files_kept ON tongmun.files (started_at) WHERE status <> 'removed';
`

type file struct {
	ref, sha256, store, object, status string
	size                               int64
	own, sent, fresh                   bool
}

const fileColumns = `f.file, f.sha256, f.store, f.object, f.status, f.size, f.owner = $1,
	EXISTS (SELECT 1 FROM tongmun.file_publications m WHERE m.publisher = f.owner AND m.id = f.message_id),
	f.started_at > clock_timestamp() - interval '` + uploadAge + `'`

func findFile(ctx context.Context, tx pgx.Tx, where string, args ...any) (f file, err error) {
	err = tx.QueryRow(ctx, `SELECT `+fileColumns+` FROM tongmun.files f WHERE `+where, args...).
		Scan(&f.ref, &f.sha256, &f.store, &f.object, &f.status, &f.size, &f.own, &f.sent, &f.fresh)
	if errors.Is(err, pgx.ErrNoRows) {
		return file{}, nil
	}
	return f, err
}

func reserve(ctx context.Context, tx pgx.Tx, store, owner, messageID string, size int64, sha256 string) (file, error) {
	ref, object := make([]byte, 32), make([]byte, 32)
	rand.Read(ref)
	rand.Read(object)
	f := file{ref: filePrefix + base64.RawURLEncoding.EncodeToString(ref), store: store, object: hex.EncodeToString(object), sha256: sha256, size: size, status: "uploading", own: true, fresh: true}
	_, err := tx.Exec(ctx, `
		INSERT INTO tongmun.files (file, owner, message_id, size, sha256, store, object, url_until)
		VALUES ($1, $2, $3, $4, $5, $6, $7, clock_timestamp())`, f.ref, owner, messageID, size, sha256, store, f.object)
	return f, err
}

type fileRefusal struct {
	code  string
	holds check
}

func why(c tangine.Context, reasons ...fileRefusal) error {
	for _, r := range reasons {
		if holds(c, r.holds) {
			return refuse(r.code)
		}
	}
	return refuse("file_not_ready")
}

// admitFile은 키를 확인하고 파일 저장소가 열려 있는지 본다.
func admitFile(c tangine.Context) (caller, context.Context, context.CancelFunc, error) {
	a, err := admit(c)
	if err != nil {
		return a, nil, nil, err
	}
	if a.files == nil {
		return a, nil, nil, refuse("files_unavailable")
	}
	ctx, cancel := context.WithTimeout(a.request.Context(), 2*time.Minute)
	return a, ctx, cancel, nil
}

// within은 이름을 잠그고 승인을 다시 확인한 뒤 fn을 부른다. 거절하면 기록을 되돌리고, 저장소 오류는 가린다.
func (a caller) within(ctx context.Context, fn func(pgx.Tx, approval, tangine.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := transact(ctx, a.db, func(tx pgx.Tx) error {
		acl, err := authenticate(ctx, tx, a.name, a.credential)
		if err != nil {
			return err
		}
		c := tangine.NewContext()
		c.Set("connection", facts{"authenticated": acl.valid, "registered": true})
		if holds(c, policy.CheckingInjeungAnDoem) {
			return refuse("unauthorized")
		}
		return fn(tx, acl, c)
	})
	var refused *service.ServiceError
	if errors.As(err, &refused) {
		return refused
	}
	if err != nil {
		return failed(err)
	}
	return nil
}

// kept는 파일이 지금 쓰는 저장소에 있는지 본다. 저장소를 바꾼 뒤에 앞 저장소의 파일을 없는 것으로 다루지 않기 위해서다.
func (a caller) kept(f file) error {
	if f.store != a.files.kind() || len(f.object) != 64 || !storedName.MatchString(f.object) {
		return refuse("files_unavailable")
	}
	return nil
}

// hold는 올릴 수 있는 동안 객체를 지우지 않게 한다. 지운 뒤에 다시 올라오는 것을 막는다.
func hold(ctx context.Context, tx pgx.Tx, ref string) error {
	_, err := tx.Exec(ctx, `UPDATE tongmun.files SET url_until = clock_timestamp() + $2 * interval '1 second' WHERE file = $1`, ref, urlHold.Seconds())
	return err
}

func (f file) facts(extra facts) facts {
	all := facts{"own": f.own, "sent": f.sent, "fresh": f.fresh, "status": f.status}
	for k, v := range extra {
		all[k] = v
	}
	return all
}

func sizeAllowed(c tangine.Context, size int64, acl approval) bool {
	c.Set("file", facts{"size-allowed": size > 0 && size <= acl.fileLimit})
	return holds(c, policy.CheckingPailKeugiHeoyong)
}

// StartFile은 메시지 하나에 묶을 파일의 자리를 잡고 올릴 곳을 알린다. 같은 청을 되풀이하면 같은 참조를 준다.
func StartFile(c tangine.Context, b tangine.Backing) error {
	a, ctx, cancel, err := admitFile(c)
	if err != nil {
		return err
	}
	defer cancel()
	messageID, _ := argument(c, b, "message-id").(string)
	size, _ := argument(c, b, "size").(int64)
	sha256, _ := argument(c, b, "sha256").(string)
	if raw, err := hex.DecodeString(sha256); err != nil || len(raw) != 32 || hex.EncodeToString(raw) != sha256 || !valid(messageID) || size < 1 {
		return refuse("bad_request")
	}
	if size > maxFile {
		return refuse("file_too_large")
	}
	var f file
	upload := false
	err = a.within(ctx, func(tx pgx.Tx, acl approval, c tangine.Context) (err error) {
		if f, err = findFile(ctx, tx, `f.owner = $1 AND f.message_id = $2`, a.name, messageID); err != nil {
			return err
		}
		if !sizeAllowed(c, size, acl) {
			return refuse("file_too_large")
		}
		if f.ref != "" && f.sha256 != sha256 {
			return refuse("file_not_ready")
		}
		if f.ref != "" && f.size != size {
			return refuse("bad_request") // 같은 내용이면 크기도 같다
		}
		count, total := 0, int64(0)
		if f.ref == "" {
			if err := tx.QueryRow(ctx, `
				SELECT count(*), COALESCE(sum(size), 0)::bigint
				FROM tongmun.files WHERE owner = $1 AND status <> 'removed'`, a.name).Scan(&count, &total); err != nil {
				return err
			}
			f.status, f.fresh = "uploading", true
		}
		c.Set("file", f.facts(facts{
			"publisher": len(acl.publish) > 0,
			"room":      f.ref != "" || count < maxOwnerFiles && total+size <= maxOwnerBytes,
		}))
		if !holds(c, policy.CheckingPailCheongBateum) {
			return why(c,
				fileRefusal{"file_not_allowed", policy.CheckingPailOlrilGwonhanEopeum},
				fileRefusal{"file_quota_exceeded", policy.CheckingPailJariEopeum})
		}
		upload = holds(c, policy.CheckingOlrilJusoHeoyong)
		if !upload && f.ref != "" && (f.sent || f.status == "ready") {
			return nil
		}
		if !upload {
			return refuse("file_not_ready")
		}
		if f.ref == "" {
			if err := a.files.uploads.reserve(size); err != nil {
				if errors.Is(err, errUploadBusy) {
					return refuse("rate_limit_exceeded")
				}
				return failed(err)
			}
			a.files.uploads.release(size)
			if f, err = reserve(ctx, tx, a.files.kind(), a.name, messageID, size, sha256); err != nil {
				return err
			}
			// MsgMan의 뷰는 파일이 있는 메시지만 노출한다. 예약한 뒤 같은 트랜잭션에서 확인한다.
			if err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tongmun.file_publications WHERE publisher=$1 AND id=$2)`, a.name, messageID).Scan(&f.sent); err != nil {
				return err
			}
			if f.sent {
				return refuse("file_not_ready")
			}
		}
		if err := a.kept(f); err != nil {
			return err
		}
		return hold(ctx, tx, f.ref)
	})
	if err != nil {
		return err
	}
	out := map[string]any{"file": f.ref, "status": "uploading"}
	if !upload {
		out["status"] = "ready"
		if f.sent {
			out["status"] = "sent"
		}
		return respond(c, b, out)
	}
	more, err := a.files.begin(ctx, f)
	if err != nil {
		return failed(err)
	}
	maps.Copy(out, more)
	return respond(c, b, out)
}

// WriteFile은 로컬에 두는 파일의 다음 조각을 받는다. 조각마다 올릴 수 있는지 다시 본다.
func WriteFile(c tangine.Context, b tangine.Backing) error {
	a, ctx, cancel, err := admitFile(c)
	if err != nil {
		return err
	}
	defer cancel()
	local := a.files
	ref, _ := argument(c, b, "file").(string)
	offset, _ := argument(c, b, "offset").(int64)
	if offset < 0 || a.request.ContentLength <= 0 || a.request.Header.Get("Content-Type") != "application/octet-stream" {
		return refuse("bad_request")
	}
	var f file
	err = a.within(ctx, func(tx pgx.Tx, acl approval, c tangine.Context) (err error) {
		if f, err = findFile(ctx, tx, `f.file = $2`, a.name, ref); err != nil {
			return err
		}
		if f.own && !sizeAllowed(c, f.size, acl) {
			return refuse("file_too_large")
		}
		c.Set("file", f.facts(facts{"publisher": len(acl.publish) > 0, "room": true}))
		if holds(c, policy.CheckingNamuiPail) {
			return refuse("file_not_found")
		}
		if !holds(c, policy.CheckingOlrilJusoHeoyong) {
			return why(c, fileRefusal{"file_not_allowed", policy.CheckingPailOlrilGwonhanEopeum})
		}
		if err := a.kept(f); err != nil {
			return err
		}
		return hold(ctx, tx, f.ref)
	})
	if err != nil {
		return err
	}
	next, err := local.write(ctx, f, offset, a.request.Body, a.request.ContentLength)
	if errors.Is(err, errUploadBusy) {
		return refuse("rate_limit_exceeded")
	}
	if errors.Is(err, errUploadLimit) {
		return refuse("payload_too_large")
	}
	if errors.Is(err, errUploadShort) || errors.Is(err, errUploadOver) {
		return refuse("bad_request")
	}
	if errors.Is(err, errOffset) {
		return refuse("file_not_ready")
	}
	if err != nil {
		return failed(err)
	}
	return respond(c, b, map[string]any{"file": ref, "offset": next})
}

// CompleteFile은 올라온 내용을 확인하고 올리기를 끝맺는다. 확인하는 동안 바뀐 것이 있으면 다시 읽은 값으로 정한다.
func CompleteFile(c tangine.Context, b tangine.Backing) error {
	a, ctx, cancel, err := admitFile(c)
	if err != nil {
		return err
	}
	defer cancel()
	ref, _ := argument(c, b, "file").(string)
	done, matches := false, false
	settle := func(checked bool) (f file, err error) {
		err = a.within(ctx, func(tx pgx.Tx, acl approval, c tangine.Context) (err error) {
			if f, err = findFile(ctx, tx, `f.file = $2`, a.name, ref); err != nil {
				return err
			}

			if !f.own {
				return refuse("file_not_found")
			}
			if len(acl.publish) == 0 {
				return refuse("file_not_allowed")
			}
			if !sizeAllowed(c, f.size, acl) {
				return refuse("file_too_large")
			}
			c.Set("file", f.facts(facts{"matches": matches}))
			if done = holds(c, policy.CheckingImiKkeutnanOlrigi); done || !checked {
				return nil
			}
			if !holds(c, policy.CheckingOlrigiKkeutmaeteum) {
				return refuse("file_not_ready")
			}
			_, err = tx.Exec(ctx, `UPDATE tongmun.files SET status = 'ready' WHERE file = $1`, ref)
			return err
		})
		return f, err
	}
	f, err := settle(false)
	if err != nil {
		return err
	}
	if !done {
		if err := a.kept(f); err != nil {
			return err
		}
		if matches, err = a.files.matches(ctx, f); err != nil {
			return failed(err)
		}
		if _, err = settle(true); err != nil {
			return err
		}
	}
	return respond(c, b, map[string]any{"file": ref, "status": "ready"})
}

// DownloadFile은 배달받은 메시지에 묶인 파일의 크기와 SHA-256을 알린다.
func DownloadFile(c tangine.Context, b tangine.Backing) error {
	a, ctx, cancel, err := admitFile(c)
	if err != nil {
		return err
	}
	defer cancel()
	f, err := a.wanted(ctx, c, b)
	if err != nil {
		return err
	}
	out := map[string]any{"size": f.size, "sha256": f.sha256}
	return respond(c, b, out)
}

// ReadFile은 로컬에 둔 파일의 내용을 준다. 받을 수 있는지는 DownloadFile과 똑같이 다시 본다.
// path는 응답을 쓰는 쪽이 파일을 흘려보내는 데만 쓴다. 보내는 동안 파일을 지워도 연 것은 끝까지 읽힌다.
func ReadFile(c tangine.Context, b tangine.Backing) error {
	a, ctx, cancel, err := admitFile(c)
	if err != nil {
		return err
	}
	defer cancel()
	f, err := a.wanted(ctx, c, b)
	if err != nil {
		return err
	}
	local := a.files
	path, err := local.locate(f)
	if err != nil {
		slog.Error("files: 끝맺은 파일을 저장소에서 읽지 못했습니다")
		return failed(err)
	}
	return b.Set(c, "path", path)
}

// wanted는 배달받은 메시지의 파일을 찾아 받을 수 있는지 판정한다.
func (a caller) wanted(ctx context.Context, c tangine.Context, b tangine.Backing) (file, error) {
	ref, _ := argument(c, b, "file").(string)
	publisher, _ := argument(c, b, "publisher").(string)
	id, _ := argument(c, b, "id").(string)
	var f file
	err := a.within(ctx, func(tx pgx.Tx, acl approval, c tangine.Context) error {
		var topic string
		var subscribed, delivered, unacked, reply, requester bool
		err := tx.QueryRow(ctx, `
			SELECT f.file, f.sha256, f.store, f.object, f.status, f.size, m.accepted_at > clock_timestamp() - $5::interval,
			       m.topic, m.subscribed, m.delivered, m.unacked, m.reply, m.requester
			FROM tongmun.files f
			JOIN tongmun.file_readers m ON m.publisher = f.owner AND m.id = f.message_id
			WHERE f.file = $1 AND ($6 OR m.publisher = $2 AND m.id = $3) AND m.instance = $4`, ref, publisher, id, a.name, fileAge(), a.request.Method == "GET").
			Scan(&f.ref, &f.sha256, &f.store, &f.object, &f.status, &f.size, &f.fresh, &topic, &subscribed, &delivered, &unacked, &reply, &requester)
		if errors.Is(err, pgx.ErrNoRows) {
			return refuse("file_not_found")
		}
		if err != nil {
			return err
		}
		c.Set("delivery", facts{
			"registered": true, "subscribed": subscribed, "topic-allowed": slices.Contains(acl.subscribe, topic),
			"unacked": unacked, "reply": reply, "requester": requester,
		})
		c.Set("ack", facts{"delivered": delivered})
		c.Set("file", facts{"status": f.status, "fresh": f.fresh})
		if !holds(c, policy.CheckingPailNaeryeobatgiHeoyong) {
			return refuse("file_not_found")
		}
		return a.kept(f)
	})
	return f, err
}

func argument(c tangine.Context, b tangine.Backing, name string) any {
	v, _ := b.Get(c, name)
	return v
}

func respond(c tangine.Context, b tangine.Backing, out map[string]any) error {
	body, err := encode(out)
	if err != nil {
		return failed(err)
	}
	return b.Set(c, "body", string(body))
}

// tidyFiles는 쓰임이 끝난 객체를 지운다. 지우기는 되풀이해도 결과가 같다.
func tidyFiles(ctx context.Context, db *pgxpool.Pool, files *folder) {
	tick := time.NewTicker(filesEvery)
	defer tick.Stop()
	for {
		cleanFiles(ctx, db, files)
		if files.expire(ctx, time.Now()) != nil && ctx.Err() == nil {
			slog.Warn("files: 기록 없이 남은 파일을 치우지 못해 다음에 다시 합니다")
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// due는 지울 파일이다. 발행하지 않은 채 시한이 지났거나, 올리기를 끝내지 않은 채 메시지가 접수됐거나,
// 받을 이가 모두 확인했거나(받을 이가 없어도), 메시지의 보존 기간이 지났다.
const fileDue = `f.status IN ('uploading', 'ready') AND f.url_until < clock_timestamp() AND CASE
	WHEN m.id IS NULL THEN f.started_at < clock_timestamp() - interval '` + uploadAge + `'
	ELSE f.status = 'uploading' OR m.accepted_at <= clock_timestamp() - $1::interval
		OR NOT m.unacked
	END`

const fromFiles = ` FROM tongmun.files f LEFT JOIN tongmun.file_publications m ON m.publisher = f.owner AND m.id = f.message_id `

// cleanFiles는 한 바퀴다. 먼저 removing으로 적어 주소를 더 내주지 않게 하고, 커밋한 뒤 객체를 지운다.
// 저장소가 안 되면 removing으로 남아 다음 바퀴에 다시 한다. 지운 기록은 다시 보낸 발행을 알아보려고 보존 기간만큼 둔다.
func cleanFiles(ctx context.Context, db *pgxpool.Pool, files *folder) {
	ctx, cancel := context.WithTimeout(ctx, filesEvery)
	defer cancel()
	type one struct{ File, Owner, Object, Status string }
	rows, queryErr := db.Query(ctx, `SELECT f.file, f.owner, f.object, f.status`+fromFiles+`WHERE f.store = $2 AND (f.status = 'removing' OR (`+fileDue+`)) ORDER BY f.started_at LIMIT 1000`, fileAge(), files.kind())
	if queryErr != nil {
		if ctx.Err() == nil {
			slog.Warn("files: 파일 보존 상태를 확인하지 못했습니다")
		}
		return
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[one])
	failures := 0
	for _, f := range list {
		if f.Status != "removing" && !retire(ctx, db, f.Owner, f.File) {
			continue
		}
		call, done := context.WithTimeout(ctx, 5*time.Second)
		err = files.remove(call, f.Object)
		done()
		if err == nil {
			_, err = db.Exec(ctx, `UPDATE tongmun.files SET status = 'removed' WHERE file = $1 AND status = 'removing'`, f.File)
		}
		// 하나만 안 되면 넘어가고, 거듭 안 되면 저장소가 멈춘 것으로 보고 다음 바퀴로 미룬다.
		if err != nil {
			if failures++; failures == 3 {
				break
			}
		}
	}
	if err == nil {
		_, err = db.Exec(ctx, `DELETE FROM tongmun.files WHERE file IN (SELECT f.file`+fromFiles+`
			WHERE f.status = 'removed' AND COALESCE(m.accepted_at, f.started_at) < clock_timestamp() - interval '`+fileRecord+`')`)
	}
	if (err != nil || failures > 0) && ctx.Err() == nil {
		// 원인에는 경로, 객체 키가 섞이므로 적지 않는다.
		slog.Warn("files: 지우지 못한 파일이 있어 다음에 다시 합니다")
	}
}

// retire는 올린 이름을 잠그고 아직도 지울 것인지 다시 본다. 그사이 발행됐으면 두고 간다.
func retire(ctx context.Context, db *pgxpool.Pool, owner, ref string) bool {
	marked := false
	err := transact(ctx, db, func(tx pgx.Tx) error {
		if err := lock(ctx, tx, owner); err != nil {
			return err
		}
		done, err := tx.Exec(ctx, `UPDATE tongmun.files SET status = 'removing' WHERE file IN (SELECT f.file`+fromFiles+`WHERE f.file = $2 AND `+fileDue+`)`, fileAge(), ref)
		marked = done.RowsAffected() == 1
		return err
	})
	return err == nil && marked
}

const (
	maxUnacked   = 7 * 24 * time.Hour  // 미확인 원문을 둘 수 있는 가장 긴 기간
	duplicateFor = 7 * 24 * time.Hour  // 같은 id의 재발행을 견주는 기간
	historyFor   = 30 * 24 * time.Hour // 전달 이력을 두는 기간
)

// unackedFor는 확인하지 않은 배달의 원문을 두는 기간이다. 서버를 열기 전에만 바꾼다.
var unackedFor = maxUnacked

func checkRetention() error {
	if unackedFor <= 0 || unackedFor > maxUnacked {
		return errors.New("미확인 메시지의 보존 기간은 0보다 길고 7일을 넘지 않아야 합니다")
	}
	return nil
}
