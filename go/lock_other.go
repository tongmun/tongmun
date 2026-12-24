//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd || windows)

package pyeonjeon

import "os"

// tryLock은 파일 잠금을 확인하지 못한 운영체제에서 잠금을 잡지 않는다. 세션은 접속하지 않는다.
func tryLock(*os.File) bool { return false }
