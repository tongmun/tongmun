package pyeonjeon

import (
	"os"
	"syscall"
	"unsafe"
)

const (
	lockfileFailImmediately = 0x1
	lockfileExclusiveLock   = 0x2
)

var procLockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

// tryLock은 기다리지 않고 파일 첫 바이트의 배타 잠금을 잡는다. 잠금은 핸들에 묶여
// 있어 파일을 닫거나 프로세스가 끝나면 풀린다.
func tryLock(f *os.File) bool {
	var at syscall.Overlapped
	ok, _, _ := procLockFileEx.Call(f.Fd(), lockfileFailImmediately|lockfileExclusiveLock, 0, 1, 0, uintptr(unsafe.Pointer(&at)))
	return ok != 0
}
