//go:build darwin || freebsd || netbsd || linux

package gobuild

import (
	"os"
	"syscall"
)

// fileStat is what tells whether a file may have changed: a write changes
// its size or modification time, and always its change time, which no
// ordinary tool sets back; a replacement changes its inode.
type fileStat struct {
	Size, Mod, Change int64
	Dev, Ino          uint64
	Mode              uint32
}

// statFile returns path's stat, and false where it cannot be had.
func statFile(path string) (fileStat, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return fileStat{}, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileStat{}, false
	}
	return fileStat{
		Size:   info.Size(),
		Mod:    info.ModTime().UnixNano(),
		Change: changeTime(st),
		Dev:    uint64(st.Dev),
		Ino:    uint64(st.Ino),
		Mode:   uint32(st.Mode),
	}, true
}
