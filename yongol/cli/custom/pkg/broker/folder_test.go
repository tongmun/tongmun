package broker

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	tm "github.com/tangine/tangine/go/pkg/tangine"

	"tongmun/internal/middleware"
)

// noAWS는 S3 설정이 하나도 없는 환경이다. 자격을 찾아 나서면 표가 나게 실패할 주소로 막아 둔다.
func noAWS(t *testing.T) {
	t.Helper()
	for _, e := range os.Environ() {
		if name, _, _ := strings.Cut(e, "="); strings.HasPrefix(name, "AWS_") || strings.HasPrefix(name, "TONGMUN_FILES_") {
			t.Setenv(name, "")
		}
	}
}

// shelf는 임시 저장소와 로컬 폴더를 갖춘 https 문이다.
func shelf(t *testing.T) (*pgxpool.Pool, *folder) {
	t.Helper()
	db := store(t)
	noAWS(t)
	t.Setenv(filesDirEnv, filepath.Join(t.TempDir(), "a", "files"))
	files, err := openFiles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	opened.Store(&door{db: db, closing: make(chan struct{}), files: files})
	return db, files
}

func piece(t *testing.T, key string, ref any, offset int64, data []byte) (map[string]any, int, string) {
	t.Helper()
	claim, _, valid, err := middleware.APIKey(&http.Request{Header: http.Header{"Authorization": bearer(key)}}, "Authorization")
	if err != nil || !valid {
		return nil, 401, "unauthorized"
	}
	gc, _ := gin.CreateTestContext(httptest.NewRecorder())
	gc.Request, _ = http.NewRequestWithContext(t.Context(), "PUT", "/", bytes.NewReader(data))
	gc.Request.Header.Set("Content-Type", "application/octet-stream")
	c := flow{gc, tm.NewContext()}
	c.Set("current-claim", claim)
	if err := WriteFile(c, tm.Backing{tm.OutSpec{Name: "body", Path: []string{"body"}}, tm.InSpec{Name: "file", Value: ref}, tm.InSpec{Name: "offset", Value: offset}}); err != nil {
		status, code := refusedAs(t, err)
		return nil, status, code
	}
	text, _ := c.Get("body")
	var out map[string]any
	if err := json.Unmarshal([]byte(text.(string)), &out); err != nil {
		t.Fatal(err)
	}
	return out, 200, ""
}

// content는 ReadFile이 고른 파일을 읽는다.
func content(t *testing.T, key, publisher, id string, ref any) ([]byte, int, string) {
	t.Helper()
	claim, _, valid, err := middleware.APIKey(&http.Request{Header: http.Header{"Authorization": bearer(key)}}, "Authorization")
	if err != nil || !valid {
		return nil, 401, "unauthorized"
	}
	gc, _ := gin.CreateTestContext(httptest.NewRecorder())
	gc.Request, _ = http.NewRequestWithContext(t.Context(), "POST", "/", nil)
	c := flow{gc, tm.NewContext()}
	c.Set("current-claim", claim)
	if err := ReadFile(c, tm.Backing{tm.OutSpec{Name: "path", Path: []string{"path"}}, tm.InSpec{Name: "publisher", Value: publisher}, tm.InSpec{Name: "id", Value: id}, tm.InSpec{Name: "file", Value: ref}}); err != nil {
		status, code := refusedAs(t, err)
		return nil, status, code
	}
	path, _ := c.Get("path")
	data, err := os.ReadFile(path.(string))
	if err != nil {
		t.Fatal(err)
	}
	return data, 200, ""
}

func place(t *testing.T, key, id string, data []byte) string {
	t.Helper()
	out, status, code := start(t, key, id, data)
	if status != 200 || out["status"] != "uploading" || out["offset"] != 0.0 || out["url"] != nil {
		t.Fatal(out, status, code)
	}
	if _, status, code := piece(t, key, out["file"], 0, data); status != 200 {
		t.Fatal(status, code)
	}
	if status, code := finish(t, key, out["file"]); status != 200 {
		t.Fatal(status, code)
	}
	return out["file"].(string)
}

func names(t *testing.T, d *folder) (names []string) {
	t.Helper()
	list, err := os.ReadDir(d.path)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

// 파일 저장소에는 쓸 수 있는 로컬 절대 경로가 필요하다.
func TestFilesStoreIsChosen(t *testing.T) {
	dir := t.TempDir()
	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		env  map[string]string
		kind string // 비면 거절
	}{
		"폴더만":    {map[string]string{filesDirEnv: dir}, "local"},
		"로컬을 적음": {map[string]string{filesStoreEnv: "local", filesDirEnv: dir}, "local"},
		"상대 경로":  {map[string]string{filesDirEnv: "files"}, ""},
		"폴더가 아님": {map[string]string{filesDirEnv: blocked}, ""},
		"못 만듦":   {map[string]string{filesDirEnv: filepath.Join(blocked, "x")}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			noAWS(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			files, err := openFiles(t.Context())
			if (err != nil) != (tt.kind == "") || err == nil && files.kind() != tt.kind {
				t.Fatal(files, err)
			}
		})
	}
	if list, _ := os.ReadDir(dir); len(list) != 1 {
		t.Fatal("확인하려고 만든 파일이 남았습니다")
	}
}

// 받은 데까지의 바로 뒤에만 덧붙인다. 끊긴 올리기는 다시 청해 잇고, 다른 내용은 끝맺지 못한다.
func TestLocalUpload(t *testing.T) {
	db, files := shelf(t)
	pub, eve := grant(t, db, "pub", []string{"a"}, []string{}), grant(t, db, "eve", []string{"a"}, []string{"a"})
	data := []byte("0123456789")
	out, _, _ := start(t, pub, "m", data)
	ref := out["file"]
	step := func(what, key string, offset int64, part string, status int, code string) {
		t.Helper()
		got, s, c := piece(t, key, ref, offset, []byte(part))
		outcome(t, what, s, c, status, code)
		if status == 200 && got["offset"] != float64(offset)+float64(len(part)) {
			t.Fatal(what, got)
		}
	}
	step("남의 파일", eve, 0, "x", 404, "file_not_found")
	step("건너뜀", pub, 1, "x", 409, "file_not_ready")
	step("음수", pub, -1, "x", 400, "bad_request")
	step("빈 조각", pub, 0, "", 400, "bad_request")
	step("너무 긺", pub, 0, "0123456789a", 409, "file_not_ready")
	step("첫 조각", pub, 0, "0123", 200, "")
	step("되풀이", pub, 0, "0123", 409, "file_not_ready")
	status, code := finish(t, pub, ref)
	outcome(t, "덜 올림", status, code, 409, "file_not_ready")
	want(t, opPublish, pub, message("m", "a", `{}`, ""), 409, "file_not_ready")

	// 통문을 다시 띄워도 받은 데부터 잇는다.
	again, err := openFolder(files.path)
	if err != nil {
		t.Fatal(err)
	}
	opened.Load().files = again
	if out, _, _ := start(t, pub, "m", data); out["offset"] != 4.0 || out["file"] != ref {
		t.Fatal(out)
	}
	step("다른 내용", pub, 4, "xxxxxx", 200, "")
	status, code = finish(t, pub, ref)
	outcome(t, "해시 다름", status, code, 409, "file_not_ready")
	if out, _, _ := start(t, pub, "m", data); out["offset"] != 0.0 || len(names(t, files)) != 0 {
		t.Fatal("틀린 내용을 남겼습니다", out)
	}
	step("처음부터", pub, 0, string(data), 200, "")
	for range 2 {
		status, code = finish(t, pub, ref)
		outcome(t, "끝맺기", status, code, 200, "")
	}
	step("끝맺은 뒤", pub, 10, "x", 409, "file_not_ready")
	if got := names(t, files); len(got) != 1 || strings.Contains(got[0], "m") || !storedName.MatchString(got[0]) {
		t.Fatal(got)
	}
	for path, mode := range map[string]os.FileMode{files.path: 0o700, filepath.Join(files.path, names(t, files)[0]): 0o600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			t.Fatal("권한", info.Mode(), err)
		}
	}
	// 이름을 옮긴 뒤 DB에 적기 전에 죽었어도 끝맺기를 다시 하면 된다.
	do(t, db, `UPDATE tongmun.files SET status = 'uploading'`)
	if out, _, _ := start(t, pub, "m", data); out["offset"] != 10.0 {
		t.Fatal(out)
	}
	status, code = finish(t, pub, ref)
	outcome(t, "다시 끝맺기", status, code, 200, "")
	want(t, opPublish, pub, message("m", "a", fmt.Sprintf(`{"file_id":%q}`, ref), ""), 200, "")

	// 폴더에 쓰지 못하면 실패할 뿐이다.
	out, _, _ = start(t, pub, "n", data)
	ref = out["file"]
	os.Chmod(files.path, 0o500)
	defer os.Chmod(files.path, 0o700)
	step("쓰지 못함", pub, 0, "0123", 503, "unavailable")
}

// 파일을 줄 때마다 배달받은 사람의 권한을 다시 본다.
func TestLocalFileReachesOnlyRecipients(t *testing.T) {
	db, files := shelf(t)
	log := logged(t)
	pub := grant(t, db, "pub", []string{"a"}, []string{})
	bob, out := grant(t, db, "bob", []string{}, []string{"a"}), grant(t, db, "out", []string{"a"}, []string{"z"})
	marker := []byte("본문" + "-표지-5521")
	ref := place(t, pub, "m1", marker)
	try := func(what, key, publisher, id string, status int, code string) {
		t.Helper()
		_, s, c := download(t, key, publisher, id, ref)
		outcome(t, what+": 청", s, c, status, code)
		data, s, c := content(t, key, publisher, id, ref)
		outcome(t, what+": 내용", s, c, status, code)
		if status == 200 && !bytes.Equal(data, marker) {
			t.Fatal(what, "내용이 다릅니다")
		}
	}
	try("발행 전", bob, "pub", "m1", 404, "file_not_found")
	want(t, opPublish, pub, message("m1", "a", fmt.Sprintf(`{"file":%q}`, ref), ""), 200, "")
	try("배달 전", bob, "pub", "m1", 404, "file_not_found")
	if got := pull(t, bob, nil); len(got) != 1 || string(got[0].Payload) != fmt.Sprintf(`{"file":%q}`, ref) {
		t.Fatal("메시지에 참조 말고 다른 것이 있습니다")
	}
	try("받는 이", bob, "pub", "m1", 200, "")
	try("다른 이름", out, "pub", "m1", 404, "file_not_found")
	try("올린 이", pub, "pub", "m1", 404, "file_not_found")
	try("다른 메시지", bob, "pub", "m2", 404, "file_not_found")
	if got, _, _ := download(t, bob, "pub", "m1", ref); len(got) != 2 || got["sha256"] != digest(marker) || got["size"] != float64(len(marker)) {
		t.Fatal("답", got)
	}
	do(t, db, `UPDATE tongmun.approvals SET revoked_at = now() WHERE instance = 'bob'`)
	try("철회", bob, "pub", "m1", 401, "unauthorized")
	do(t, db, `UPDATE tongmun.approvals SET revoked_at = NULL WHERE instance = 'bob'`)
	older(t, db, "m1", maxUnacked)
	try("만료", bob, "pub", "m1", 404, "file_not_found")
	older(t, db, "m1", -maxUnacked)

	// 디스크에서 사라진 것은 없는 파일이 아니라 장애다. 받는 이가 확인하고 지나가지 않게 한다.
	was := filepath.Join(files.path, names(t, files)[0])
	os.Rename(was, was+"-aside")
	_, status, code := content(t, bob, "pub", "m1", ref)
	outcome(t, "디스크에서 사라짐", status, code, 503, "unavailable")
	os.Rename(was+"-aside", was)
	want(t, opAck, bob, `{"publisher":"pub","id":"m1"}`, 200, "")
	try("확인한 뒤", bob, "pub", "m1", 404, "file_not_found")

	seen := log() + one[string](t, db, `SELECT string_agg(f::text, ' ') FROM tongmun.files f`) + one[string](t, db, `SELECT string_agg(m::text, ' ') FROM tongmun.messages m`)
	for _, leak := range []string{string(marker), files.path} {
		if strings.Contains(seen, leak) {
			t.Error("기록이나 DB에 내용이나 경로가 남았습니다")
		}
	}
}

func TestTidyLocalFiles(t *testing.T) {
	db, files := shelf(t)
	log := logged(t)
	pub, bob := grant(t, db, "pub", []string{"a"}, []string{}), grant(t, db, "bob", []string{}, []string{"a"})
	refs := map[string]string{}
	for _, id := range []string{"acked", "kept", "old", "unsent"} {
		refs[id] = place(t, pub, id, []byte(id))
	}
	half, _, _ := start(t, pub, "half", []byte("half"))
	piece(t, pub, half["file"], 0, []byte("ha"))
	for _, id := range []string{"acked", "kept", "old"} {
		want(t, opPublish, pub, message(id, "a", fmt.Sprintf(`{"file":%q}`, refs[id]), ""), 200, "")
	}
	pull(t, bob, map[string]any{"limit": int64(10)})
	want(t, opAck, bob, `{"publisher":"pub","id":"acked"}`, 200, "")
	older(t, db, "old", maxUnacked)
	do(t, db, `UPDATE tongmun.files SET started_at = now() - interval '61 minutes' WHERE message_id IN ('unsent', 'half')`)
	cleanFiles(t.Context(), db, files)
	if len(names(t, files)) != 5 {
		t.Fatal("올리는 시한이 남았는데 지웠습니다")
	}
	do(t, db, `UPDATE tongmun.files SET url_until = now()`)
	os.Chmod(files.path, 0o500)
	cleanFiles(t.Context(), db, files)
	os.Chmod(files.path, 0o700)
	if len(names(t, files)) != 5 || !strings.Contains(log(), "지우지 못한") || strings.Contains(log(), files.path) {
		t.Fatal("지우지 못한 때의 상태", names(t, files))
	}
	cleanFiles(t.Context(), db, files)
	if got := names(t, files); len(got) != 1 || got[0] != one[string](t, db, `SELECT object FROM tongmun.files WHERE message_id = 'kept'`) {
		t.Fatal(got)
	}
	if n := one[int](t, db, `SELECT count(*) FROM tongmun.files WHERE status = 'removed'`); n != 3 {
		t.Fatal("지운 기록", n) // old의 기록은 보존 기간이 지나 함께 지운다
	}

	// 기록을 잃은 파일은 8일 뒤에 치운다. 통문이 만들지 않은 이름은 건드리지 않는다.
	stray, foreign := strings.Repeat("a", 64), "운영자의 메모"
	for _, name := range []string{stray, strings.Repeat("b", 64) + partSuffix, foreign, strings.Repeat("c", 64)} {
		if err := os.WriteFile(filepath.Join(files.path, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if name[0] != 'c' {
			long := time.Now().Add(-strayAge - time.Minute)
			os.Chtimes(filepath.Join(files.path, name), long, long)
		}
	}
	if err := files.expire(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(names(t, files), " "); len(names(t, files)) != 3 || strings.Contains(got, stray) || !strings.Contains(got, foreign) {
		t.Fatal(got)
	}
}

// 생성된 서버로 큰 파일을 나눠 올리고, 올리는 중과 접수한 뒤에 각각 다시 띄운 다음 받는다. AWS 환경은 하나도 없다.
func TestLocalFileSurvivesRestart(t *testing.T) {
	db := store(t)
	pub, bob := grant(t, db, "pub", []string{"a"}, []string{}), grant(t, db, "bob", []string{}, []string{"a"})
	s := secure(t)
	server := s.start(t, db)
	restart := func() {
		t.Helper()
		server.cmd.Process.Signal(syscall.SIGTERM)
		if err := server.wait(); err != nil {
			t.Fatal(err)
		}
		server = s.start(t, db)
	}
	// 줄바꿈뿐인 조각과 난수 조각. 본문의 글자가 값으로 풀리면 표가 난다.
	data := append(bytes.Repeat([]byte("\n"), 1<<20), make([]byte, 38<<20)...)
	rand.Read(data[1<<20:])
	data = append(data, `{"끝":"\u0000"}`...)
	ask := func(method, path, key, kind string, body []byte, status int) []byte {
		t.Helper()
		r, _ := http.NewRequestWithContext(t.Context(), method, s.https+path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", kind)
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: s.with()}, Timeout: 25 * time.Second}
		defer client.CloseIdleConnections()
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		got, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status || status == 200 && res.Header.Get("Cache-Control") != "no-store" && strings.HasPrefix(path, "/v1/files") {
			t.Fatal(method, path, res.StatusCode, err, string(got[:min(len(got), 200)]))
		}
		return got
	}
	const text, raw = "application/json", "application/octet-stream"
	var begun struct {
		File   string
		Offset int64
	}
	begin := func() {
		t.Helper()
		body := fmt.Sprintf(`{"message_id":"m","size":%d,"sha256":%q}`, len(data), digest(data))
		if err := json.Unmarshal(ask("POST", "/v1/files", pub, text, []byte(body), 200), &begun); err != nil {
			t.Fatal(err)
		}
	}
	begin()
	at := func(offset int64) string {
		return fmt.Sprintf("/v1/files/content?file=%s&offset=%d", begun.File, offset)
	}
	ask("PUT", at(0), testKey("no"), raw, data[:10], 401)
	ask("PUT", at(0), bob, raw, data[:10], 404)
	ask("PUT", at(0), pub, raw, data[:1<<20+1], 413)
	ask("PUT", at(0), pub, text, []byte("{}"), 400)
	for offset := 0; offset < len(data); offset += 1 << 20 {
		if offset == 3<<20 {
			restart()
			if begin(); begun.Offset != int64(offset) {
				t.Fatal("받은 데를 잃었습니다", begun.Offset)
			}
		}
		ask("PUT", at(int64(offset)), pub, raw, data[offset:min(offset+1<<20, len(data))], 200)
	}
	ask("POST", "/v1/files/complete", pub, text, []byte(fmt.Sprintf(`{"file":%q}`, begun.File)), 200)
	want(t, opPublish, pub, message("m", "a", fmt.Sprintf(`{"file":%q}`, begun.File), ""), 200, "")
	restart()
	pull(t, bob, nil)
	wanted := []byte(fmt.Sprintf(`{"publisher":"pub","id":"m","file":%q}`, begun.File))
	ask("POST", "/v1/files/content", pub, text, wanted, 404)
	info := string(ask("POST", "/v1/files/download", bob, text, wanted, 200))
	if strings.Contains(info, "url") || strings.Contains(info, s.dir) {
		t.Fatal(info)
	}
	ask("GET", "/v1/files/"+begun.File, pub, text, nil, 404)
	if digest(ask("GET", "/v1/files/"+begun.File, bob, text, nil, 200)) != digest(data) {
		t.Fatal("참조로 받은 내용이 다릅니다")
	}
	sum := sha256.Sum256(ask("POST", "/v1/files/content", bob, text, wanted, 200))
	if hex.EncodeToString(sum[:]) != digest(data) {
		t.Fatal("내용이 다릅니다")
	}
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", server.cmd.Process.Pid))
	if err != nil {
		t.Fatal(err)
	}
	t.Log(strings.Fields(string(status[bytes.Index(status, []byte("VmHWM")):]))[:3])
	if text := server.log.String(); strings.Contains(text, s.dir) {
		t.Fatal("서버 기록에 경로나 참조가 있습니다")
	}
}
