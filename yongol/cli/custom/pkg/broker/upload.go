package broker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sync"
	"syscall"
)

// 올린 파일을 받지 않은 까닭. 앞의 넷은 본문을 한 바이트도 읽지 않고 돌려준다.
var (
	errUploadLength = errors.New("올릴 길이를 먼저 밝혀야 합니다")
	errUploadLimit  = errors.New("허용된 크기를 넘습니다")
	errUploadBusy   = errors.New("동시에 받는 파일이 너무 많습니다")
	errUploadSpace  = errors.New("디스크의 여유가 모자랍니다")
	errUploadShort  = errors.New("밝힌 길이보다 적게 왔습니다")
	errUploadOver   = errors.New("밝힌 길이보다 많이 왔습니다")
)

// uploadBuffer는 파일 하나를 받는 데 쓰는 메모리다. 파일의 크기와 상관없다.
const uploadBuffer = 64 << 10

// uploads는 올린 파일을 두는 폴더와, 지금 받고 있는 것의 몫이다. 이 프로세스의 것만 센다.
type uploads struct {
	dir   string
	slots int                         // 동시에 받는 수의 상한
	spare int64                       // 받은 뒤에도 남겨 둘 디스크 여유
	free  func(string) (int64, error) // 폴더가 있는 디스크의 남은 바이트

	mu      sync.Mutex
	active  int
	pending int64 // 받기로 했지만 아직 쓰지 않은 바이트
}

// newUploads가 받는 dir은 이미 있는 폴더여야 한다.
func newUploads(dir string, slots int, spare int64) *uploads {
	return &uploads{dir: dir, slots: slots, spare: spare, free: freeSpace}
}

// appendPart는 선언한 길이만큼만 쓴다. 중단된 조각은 되돌리고 이전 조각을 보존한다.
func (u *uploads) appendPart(ctx context.Context, root *os.Root, path string, offset int64, body io.Reader, length, limit int64) (err error) {
	if length <= 0 {
		return errUploadLength
	}
	if length > limit {
		return errUploadLimit
	}
	if err := u.reserve(length); err != nil {
		return err
	}
	left := length
	defer func() { u.release(left) }()

	f, err := root.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	pos, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if pos != offset {
		return errOffset
	}
	kept := false
	defer func() {
		if kept {
			return
		}
		if offset == 0 {
			err = errors.Join(err, root.Remove(path))
			return
		}
		err = errors.Join(err, f.Truncate(offset))
	}()
	buf := make([]byte, uploadBuffer)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		// 넘쳤는지 알 만큼, 한 바이트만 더 읽는다.
		n, end := body.Read(buf[:min(int64(len(buf)), left+1)])
		if int64(n) > left {
			return errUploadOver
		}
		if n > 0 {
			if _, err := f.Write(buf[:n]); err != nil {
				return writeFailure(err)
			}
			left -= int64(n)
			u.written(int64(n))
		}
		if end == io.EOF && left == 0 {
			break
		}
		// net/http는 본문이 길이보다 먼저 끊기면 ErrUnexpectedEOF를 준다.
		if end == io.EOF || errors.Is(end, io.ErrUnexpectedEOF) {
			return errUploadShort
		}
		if end != nil {
			return fmt.Errorf("read upload: %w", end)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	kept = true
	return nil
}

// reserve는 자리 하나와 디스크 length바이트를 잡는다.
func (u *uploads) reserve(length int64) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.active >= u.slots {
		return errUploadBusy
	}
	free, err := u.free(u.dir)
	if err != nil {
		return fmt.Errorf("read free space: %w", err)
	}
	// 이미 쓴 바이트는 free에서 빠져 있으므로 남은 몫만 더 뺀다.
	if free-u.spare-u.pending < length {
		return errUploadSpace
	}
	u.active++
	u.pending += length
	return nil
}

func (u *uploads) written(n int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.pending -= n
}

// release는 자리와 쓰지 않고 남은 몫을 돌려준다.
func (u *uploads) release(left int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.active--
	u.pending -= left
}

// writeFailure는 다른 프로그램이 디스크를 채운 경우를 여유 부족으로 알린다.
func writeFailure(err error) error {
	if errors.Is(err, syscall.ENOSPC) {
		return errUploadSpace
	}
	return fmt.Errorf("write upload: %w", err)
}

func freeSpace(dir string) (int64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(dir, &s); err != nil {
		return 0, err
	}
	if s.Bsize > 0 && s.Bavail > uint64(math.MaxInt64/s.Bsize) {
		return math.MaxInt64, nil
	}
	return int64(s.Bavail) * int64(s.Bsize), nil
}
