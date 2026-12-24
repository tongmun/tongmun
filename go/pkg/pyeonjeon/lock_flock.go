//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package pyeonjeon

import (
	"os"
	"syscall"
)

// tryLock은 기다리지 않고 파일 전체의 배타 잠금을 잡는다. 잠금은 열린 파일에 묶여
// 있어 파일을 닫거나 프로세스가 끝나면 풀린다.
func tryLock(f *os.File) bool {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}
