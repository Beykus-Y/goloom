//go:build linux

package main

import (
	"errors"
	"net"
	"os"
	"syscall"
	"time"
)

// Reserve before bind. A crash may leave an abandoned socket in the shared IPC
// volume. Never unlink an active, unowned, symlinked or unrecognized file.
func reserveSocket(path string) (*os.File, error) {
	fd, e := syscall.Open(path+".lock", syscall.O_NOFOLLOW|syscall.O_CREAT|syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0600)
	if e != nil {
		return nil, errors.New("cannot open the broker instance lock")
	}
	f := os.NewFile(uintptr(fd), path+".lock")
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
		}
	}()
	own := func(i os.FileInfo) bool {
		st, yes := i.Sys().(*syscall.Stat_t)
		return yes && st.Uid == uint32(os.Geteuid())
	}
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() || !own(st) || st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("unsafe broker instance lock")
	}
	if e = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		return nil, errors.New("another broker owns the socket lock")
	}
	st, e = os.Lstat(path)
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	if e == nil {
		if st.Mode()&os.ModeSocket == 0 || !own(st) {
			return nil, errors.New("refusing to remove a non-socket or foreign broker path")
		}
		conn, err := net.DialTimeout("unix", path, 500*time.Millisecond)
		if err == nil {
			conn.Close()
			return nil, errors.New("a broker is already listening on this socket")
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, errors.New("cannot verify that the existing broker socket is stale")
		}
		now, err := os.Lstat(path)
		if err != nil || !os.SameFile(st, now) {
			return nil, errors.New("broker socket changed during startup")
		}
		if err = os.Remove(path); err != nil {
			return nil, err
		}
	}
	ok = true
	return f, nil
}
