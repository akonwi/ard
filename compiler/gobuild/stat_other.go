//go:build !(darwin || freebsd || netbsd || linux)

package gobuild

// fileStat is empty where a file's change time and identity cannot be read;
// every file is then read on every build.
type fileStat struct{ Mod int64 }

func statFile(string) (fileStat, bool) { return fileStat{}, false }
