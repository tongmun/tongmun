package broker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

const mebibyte = 1 << 20

// synthetic은 자리마다 값이 다른 합성 본문이다. 주기(65,537)가 버퍼와 어긋나 조각이 빠지거나 겹치면 드러난다.
type synthetic struct{ at, end int64 }

var syntheticBlock = func() []byte {
	b := make([]byte, 65537)
	x := uint32(1)
	for i := range b {
		x = x*1664525 + 1013904223
		b[i] = byte(x >> 24)
	}
	return b
}()

func (s *synthetic) Read(p []byte) (int, error) {
	if s.at == s.end {
		return 0, io.EOF
	}
	p = p[:min(int64(len(p)), s.end-s.at)]
	n := copy(p, syntheticBlock[s.at%int64(len(syntheticBlock)):])
	s.at += int64(n)
	return n, nil
}

// untouched는 읽으면 시험을 떨어뜨리는 본문이다.
type untouched struct{ t *testing.T }

func (u untouched) Read([]byte) (int, error) {
	u.t.Error("거절할 요청의 본문을 읽었다")
	return 0, io.EOF
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

// idle은 몫이 모두 돌아왔고 폴더에 names만 남았는지 본다.
func (u *uploads) idle(t *testing.T, names ...string) {
	t.Helper()
	u.mu.Lock()
	active, pending := u.active, u.pending
	u.mu.Unlock()
	if active != 0 || pending != 0 {
		t.Errorf("돌려주지 않은 몫: 자리 %d, 바이트 %d", active, pending)
	}
	found, err := os.ReadDir(u.dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range found {
		got = append(got, e.Name())
	}
	if len(got) != len(names) || strings.Join(got, " ") != strings.Join(names, " ") {
		t.Errorf("남은 파일 %v, 원한 것 %v", got, names)
	}
}

func sameAsSynthetic(t *testing.T, path string, length int64) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || info.Size() != length || info.Mode().Perm() != 0o600 {
		t.Fatalf("파일의 크기나 권한이 다르다: %v, %v", info, err)
	}
	want := &synthetic{end: length}
	a, b := make([]byte, mebibyte), make([]byte, mebibyte)
	for at := int64(0); at < length; {
		n := min(int64(mebibyte), length-at)
		if _, err := io.ReadFull(f, a[:n]); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(want, b[:n]); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a[:n], b[:n]) {
			t.Fatalf("%d바이트 뒤의 내용이 다르다", at)
		}
		at += n
	}
}

func TestUploadBoundaries(t *testing.T) {
	for _, limit := range []int64{10 * mebibyte, 40 * mebibyte, 1024 * mebibyte} {
		t.Run(fmt.Sprintf("%dMiB", limit/mebibyte), func(t *testing.T) {
			u := newUploads(t.TempDir(), 1, 0)
			ctx := t.Context()

			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			id, err := u.save(ctx, &synthetic{end: limit}, limit, limit)
			runtime.ReadMemStats(&after)
			if err != nil {
				t.Fatal(err)
			}
			// 버린 것까지 모두 더한 할당량이다. 파일이 커져도 늘지 않아야 한다.
			if used := after.TotalAlloc - before.TotalAlloc; used > mebibyte {
				t.Errorf("%d바이트를 받으며 메모리 %d바이트를 할당했다", limit, used)
			}
			sameAsSynthetic(t, filepath.Join(u.dir, id), limit)

			for _, c := range []struct {
				name     string
				declared int64
				body     io.Reader
				want     error
			}{
				{"상한보다 1 큼", limit + 1, untouched{t}, errUploadLimit},
				{"1 모자람", limit, &synthetic{end: limit - 1}, errUploadShort},
				{"1 넘침", limit, &synthetic{end: limit + 1}, errUploadOver},
			} {
				if got, err := u.save(ctx, c.body, c.declared, limit); got != "" || !errors.Is(err, c.want) {
					t.Errorf("%s: %q, %v", c.name, got, err)
				}
				u.idle(t, id)
			}
		})
	}
}

func TestUploadNeedsLength(t *testing.T) {
	u := newUploads(t.TempDir(), 1, 0)
	for _, length := range []int64{-1, 0} {
		if _, err := u.save(t.Context(), untouched{t}, length, 100); !errors.Is(err, errUploadLength) {
			t.Errorf("길이 %d: %v", length, err)
		}
	}
	// 허용이 없는 사용자는 상한이 0이다.
	if _, err := u.save(t.Context(), untouched{t}, 1, 0); !errors.Is(err, errUploadLimit) {
		t.Error(err)
	}
	u.idle(t)
}

func TestUploadSlots(t *testing.T) {
	u := newUploads(t.TempDir(), 2, 0)
	type result struct {
		id  string
		err error
	}
	done := make(chan result)
	var ends []*io.PipeWriter
	for range 2 {
		r, w := io.Pipe()
		ends = append(ends, w)
		go func() {
			id, err := u.save(context.Background(), r, 4, 4)
			done <- result{id, err}
		}()
		w.Write([]byte("ab")) // 돌아오면 자리를 잡고 읽는 중이다.
	}
	if _, err := u.save(t.Context(), untouched{t}, 4, 4); !errors.Is(err, errUploadBusy) {
		t.Error(err)
	}
	seen := map[string]bool{}
	for _, w := range ends {
		w.Write([]byte("cd"))
		w.Close()
		r := <-done
		if r.err != nil {
			t.Fatal(r.err)
		}
		seen[r.id] = true
		if data, err := os.ReadFile(filepath.Join(u.dir, r.id)); err != nil || string(data) != "abcd" {
			t.Errorf("%q, %v", data, err)
		}
	}
	if len(seen) != 2 {
		t.Error("식별자가 겹쳤다")
	}
	if _, err := u.save(t.Context(), strings.NewReader("abcd"), 4, 4); err != nil {
		t.Error("자리가 돌아오지 않았다:", err)
	}
}

func TestUploadReservesSpace(t *testing.T) {
	u := newUploads(t.TempDir(), 3, 100)
	free := int64(1000)
	u.free = func(string) (int64, error) { return free, nil }

	if _, err := u.save(t.Context(), untouched{t}, 901, 5000); !errors.Is(err, errUploadSpace) {
		t.Error("남겨 둘 여유까지 내주었다:", err)
	}
	r, w := io.Pipe()
	done := make(chan error)
	go func() {
		_, err := u.save(context.Background(), r, 600, 5000)
		done <- err
	}()
	w.Write(make([]byte, 200))
	// 200은 디스크에 있고 400은 아직 몫으로만 있다. 다음 읽기가 시작됐으므로 200의 몫은 이미 뺐다.
	w.Write(make([]byte, 1))
	free = 800
	if _, err := u.save(t.Context(), untouched{t}, 302, 5000); !errors.Is(err, errUploadSpace) {
		t.Error("다른 전송의 몫을 내주었다:", err)
	}
	if _, err := u.save(t.Context(), &synthetic{end: 300}, 300, 5000); err != nil {
		t.Error("이미 쓴 바이트를 두 번 뺐다:", err)
	}
	w.CloseWithError(errors.New("끊김"))
	if err := <-done; err == nil {
		t.Error("끊긴 전송을 받았다")
	}
	if u.active != 0 || u.pending != 0 {
		t.Errorf("돌려주지 않은 몫: 자리 %d, 바이트 %d", u.active, u.pending)
	}

	u.free = func(string) (int64, error) { return 0, errors.New("알 수 없음") }
	if _, err := u.save(t.Context(), untouched{t}, 1, 5000); err == nil {
		t.Error("여유를 모르는데 받았다")
	}
}

func TestUploadCleansUp(t *testing.T) {
	broken := errors.New("끊김")
	u := newUploads(t.TempDir(), 1, 0)

	t.Run("읽기 오류", func(t *testing.T) {
		body := io.MultiReader(&synthetic{end: mebibyte}, readFunc(func([]byte) (int, error) { return 0, broken }))
		if id, err := u.save(t.Context(), body, 2*mebibyte, 2*mebibyte); id != "" || !errors.Is(err, broken) {
			t.Errorf("%q, %v", id, err)
		}
		u.idle(t)
	})
	t.Run("취소", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		source := &synthetic{end: mebibyte}
		body := readFunc(func(p []byte) (int, error) {
			if source.at > mebibyte/2 {
				cancel()
			}
			return source.Read(p)
		})
		if id, err := u.save(ctx, body, mebibyte, mebibyte); id != "" || !errors.Is(err, context.Canceled) {
			t.Errorf("%q, %v", id, err)
		}
		u.idle(t)
	})
	t.Run("panic", func(t *testing.T) {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("panic을 삼켰다")
				}
			}()
			u.save(t.Context(), readFunc(func([]byte) (int, error) { panic(broken) }), 1, 1)
		}()
		u.idle(t)
	})
	t.Run("폴더 없음", func(t *testing.T) {
		u := newUploads(filepath.Join(t.TempDir(), "none"), 1, 0)
		u.free = func(string) (int64, error) { return mebibyte, nil }
		if _, err := u.save(t.Context(), untouched{t}, 1, 1); !errors.Is(err, os.ErrNotExist) {
			t.Error(err)
		}
		if u.active != 0 || u.pending != 0 {
			t.Error("몫을 돌려주지 않았다")
		}
	})
	t.Run("디스크 참", func(t *testing.T) {
		if err := writeFailure(&os.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}); err != errUploadSpace {
			t.Error(err)
		}
	})
}

// 실제 net/http 서버의 본문으로 길이 없음, 도중에 끊김, 정상을 본다.
func TestUploadOverHTTP(t *testing.T) {
	u := newUploads(t.TempDir(), 1, 0)
	type result struct {
		id  string
		err error
	}
	results := make(chan result, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := u.save(r.Context(), r.Body, r.ContentLength, 40*mebibyte)
		results <- result{id, err}
	}))
	defer srv.Close()
	outcome := func() result {
		t.Helper()
		select {
		case r := <-results:
			return r
		case <-time.After(30 * time.Second):
			t.Fatal("처리가 끝나지 않는다")
			return result{}
		}
	}
	post := func(body io.Reader, length int64) result {
		t.Helper()
		req, err := http.NewRequest("POST", srv.URL, body)
		if err != nil {
			t.Fatal(err)
		}
		req.ContentLength = length
		if res, err := srv.Client().Do(req); err == nil {
			res.Body.Close()
		}
		return outcome()
	}

	if r := post(&synthetic{end: 10}, -1); !errors.Is(r.err, errUploadLength) {
		t.Error("길이 없음:", r.err)
	}
	u.idle(t)

	// Expect: 100-continue를 보낸 쪽은 거절을 들을 때까지 본문을 보내지 않는다.
	dial := func(head string) net.Conn {
		t.Helper()
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		conn.SetDeadline(time.Now().Add(30 * time.Second))
		fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: x\r\n%s\r\n", head)
		return conn
	}
	conn := dial(fmt.Sprintf("Expect: 100-continue\r\nContent-Length: %d\r\n", 40*mebibyte+1))
	if line, err := bufio.NewReader(conn).ReadString('\n'); err != nil || strings.Contains(line, "100") {
		t.Errorf("거절할 본문을 보내라고 했다: %q, %v", line, err)
	}
	conn.Close()
	if r := outcome(); !errors.Is(r.err, errUploadLimit) {
		t.Error("상한 넘음:", r.err)
	}

	conn = dial(fmt.Sprintf("Content-Length: %d\r\n", 10*mebibyte))
	io.Copy(conn, &synthetic{end: mebibyte})
	conn.Close()
	if r := outcome(); r.id != "" || r.err == nil {
		t.Errorf("끊긴 전송: %q, %v", r.id, r.err)
	}
	u.idle(t)

	r := post(&synthetic{end: 40 * mebibyte}, 40*mebibyte)
	if r.err != nil {
		t.Fatal(r.err)
	}
	sameAsSynthetic(t, filepath.Join(u.dir, r.id), 40*mebibyte)
	u.idle(t, r.id)
}

func TestFreeSpace(t *testing.T) {
	if n, err := freeSpace(t.TempDir()); err != nil || n <= 0 {
		t.Errorf("%d, %v", n, err)
	}
	if _, err := freeSpace(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("없는 폴더의 여유를 알려 주었다")
	}
}

func (u *uploads) save(ctx context.Context, body io.Reader, length, limit int64) (string, error) {
	root, err := os.OpenRoot(u.dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	id := rand.Text()
	if err := u.appendPart(ctx, root, id, 0, body, length, limit); err != nil {
		return "", err
	}
	return id, nil
}
