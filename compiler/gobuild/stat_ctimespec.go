//go:build darwin || freebsd || netbsd

package gobuild

import "syscall"

func changeTime(st *syscall.Stat_t) int64 { return st.Ctimespec.Nano() }
