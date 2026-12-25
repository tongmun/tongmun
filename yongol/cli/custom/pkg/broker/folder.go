package broker

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	filesDirEnv = "TONGMUN_FILES_DIR"
	partSuffix  = ".part"
	// strayAge는 기록 없이 남은 파일을 지우는 나이다. 기록이 있는 파일은 길어도 7일과 1시간이면 끝난다.
	strayAge = 8 * 24 * time.Hour
)

var storedName = regexp.MustCompile(`^[0-9a-f]{64}(\.part)?$`)

// folder는 통문이 도는 곳의 로컬 폴더다. 서버 하나만 쓴다.
// 이름은 통문이 만든 난수(file.object)뿐이다. 받는 동안은 .part를 붙이고, 크기와 SHA-256을 확인한 뒤에 뗀다.
// 폴더의 경로는 응답, 기록, 업무 오류에 내지 않는다.
type folder struct {
	uploads *uploads
	path    string
	root    *os.Root
	locks   [64]sync.Mutex
}

var errOffset = errors.New("이어 쓸 자리가 아닙니다")

// openFolder는 폴더를 없으면 만들고 실제로 쓸 수 있는지 본다. 시작할 때만 부르므로 오류에 경로를 적는다.
func openFolder(path string) (*folder, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("절대 경로여야 합니다")
	}
	path = filepath.Clean(path)
	if path == "/" {
		return nil, errors.New("파일 전용 폴더가 필요합니다")
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	probe := "probe-" + rand.Text()
	f, err := root.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		root.Close()
		return nil, err
	}
	f.Close()
	return &folder{uploads: newUploads(path, 4, 64<<20), path: path, root: root}, root.Remove(probe)
}

func (d *folder) kind() string { return storeLocal }

func (d *folder) lock(object string) func() {
	m := &d.locks[sha256.Sum256([]byte(object))[0]%64]
	m.Lock()
	return m.Unlock
}

// size는 파일의 크기다. 없으면 -1이다.
func (d *folder) size(name string) (int64, error) {
	info, err := d.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return -1, nil
	}
	if err != nil {
		return -1, err
	}
	if !info.Mode().IsRegular() {
		return -1, errors.New("파일이 아닙니다")
	}
	return info.Size(), nil
}

// begin은 지금까지 받은 바이트 수를 알린다. 끊긴 올리기는 거기서 잇는다.
func (d *folder) begin(_ context.Context, f file) (map[string]any, error) {
	defer d.lock(f.object)()
	got, err := d.size(f.object)
	if err == nil && got < 0 {
		got, err = d.size(f.object + partSuffix)
	}
	return map[string]any{"offset": max(got, 0)}, err
}

// write는 받은 데까지의 바로 뒤에 덧붙이고 새 크기를 준다. 다른 자리면 errOffset이다.
func (d *folder) write(ctx context.Context, f file, offset int64, body io.Reader, length int64) (int64, error) {
	defer d.lock(f.object)()
	done, err := d.size(f.object)
	if err != nil {
		return 0, err
	}
	part := f.object + partSuffix
	previous, err := d.size(part)
	if err != nil {
		return 0, err
	}
	if done >= 0 || offset != max(previous, 0) || length > f.size-offset {
		return 0, errOffset
	}
	if err := d.uploads.appendPart(ctx, d.root, part, offset, body, length, maxSize); err != nil {
		return 0, err
	}
	return offset + length, nil
}

// matches는 받은 내용을 다시 읽어 크기와 SHA-256이 청한 것과 같으면 제 이름을 준다.
// 다 받았는데 내용이 다르면 지워서 처음부터 다시 올리게 한다.
func (d *folder) matches(ctx context.Context, f file) (bool, error) {
	defer d.lock(f.object)()
	if done, err := d.size(f.object); err != nil || done >= 0 {
		return done == f.size, err
	}
	part := f.object + partSuffix
	if got, err := d.size(part); err != nil || got != f.size {
		return false, err
	}
	in, err := d.root.OpenFile(part, os.O_RDWR, 0)
	if err != nil {
		return false, err
	}
	defer in.Close()
	h := sha256.New()
	if _, err := io.Copy(h, whileOpen{ctx, in}); err != nil {
		return false, err
	}
	if hex.EncodeToString(h.Sum(nil)) != f.sha256 {
		return false, d.root.Remove(part)
	}
	// 끝났다고 적은 파일은 전원이 나가도 남아야 한다.
	if err := in.Sync(); err != nil {
		return false, err
	}
	if err := d.root.Rename(part, f.object); err != nil {
		return false, err
	}
	return true, d.sync()
}

func (d *folder) sync() error {
	dir, err := d.root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// whileOpen은 요청이 끝나면 읽기를 멈춘다.
type whileOpen struct {
	ctx context.Context
	io.Reader
}

func (r whileOpen) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

// remove는 없는 파일에도 성공한다.
func (d *folder) remove(_ context.Context, object string) error {
	defer d.lock(object)()
	for _, name := range []string{object + partSuffix, object} {
		if err := d.root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// locate는 끝맺은 파일의 경로다. 응답을 쓰는 쪽에만 넘긴다.
func (d *folder) locate(f file) (string, error) {
	got, err := d.size(f.object)
	if err == nil && got != f.size {
		err = errors.New("파일이 없거나 크기가 다릅니다")
	}
	return filepath.Join(d.path, f.object), err
}

// expire는 DB를 되돌리는 등으로 기록을 잃은 파일을 지운다. 통문이 만든 꼴의 이름만 건드린다.
func (d *folder) expire(ctx context.Context, now time.Time) error {
	dir, err := d.root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	list, err := dir.ReadDir(-1)
	for _, entry := range list {
		if !storedName.MatchString(entry.Name()) || !entry.Type().IsRegular() {
			continue
		}
		info, e := entry.Info()
		if e == nil && now.Sub(info.ModTime()) > strayAge {
			err = errors.Join(err, d.remove(ctx, strings.TrimSuffix(entry.Name(), partSuffix)))
		}
	}
	return err
}
