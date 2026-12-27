//go:build linux

package gobuild

import "syscall"

func changeTime(st *syscall.Stat_t) int64 { return st.Ctim.Nano() }
