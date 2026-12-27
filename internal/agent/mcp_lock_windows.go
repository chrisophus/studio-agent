//go:build windows

package agent

import (
	"os"
	"sync"
)

// Windows has no flock in the standard library: the lock holds between the
// sessions of one process only.
var winLocks sync.Map

func tryLockFile(f *os.File) (bool, error) {
	_, held := winLocks.LoadOrStore(f.Name(), true)
	return !held, nil
}

func unlockFile(f *os.File) { winLocks.Delete(f.Name()) }
