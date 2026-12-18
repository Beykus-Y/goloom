//go:build linux

package main

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestSocketOwnershipAndCrashRecovery(t *testing.T) {
	d, e := os.MkdirTemp("", "goloom-ipc-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(d)
	path := filepath.Join(d, "s")
	f, e := reserveSocket(path)
	if e != nil {
		t.Fatal(e)
	}
	if q, err := reserveSocket(path); err == nil {
		q.Close()
		t.Fatal("duplicate broker")
	}
	f.Close()
	if e = os.WriteFile(path, []byte("keep"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = reserveSocket(path); e == nil {
		t.Fatal("unexpected file accepted")
	}
	v, _ := os.ReadFile(path)
	if string(v) != "keep" {
		t.Fatal("unrelated file modified")
	}
	if e = os.Remove(path); e != nil {
		t.Fatal(e)
	}
	ln, e := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if errors.Is(e, syscall.EPERM) {
		t.Skip("Unix sockets forbidden in this test environment; lock and non-socket guards verified")
	}
	if e != nil {
		t.Fatal(e)
	}
	ln.SetUnlinkOnClose(false)
	if f, e = reserveSocket(path); e == nil {
		f.Close()
		t.Fatal("active legacy socket removed")
	}
	ln.Close()
	f, e = reserveSocket(path)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	if _, e = os.Lstat(path); !os.IsNotExist(e) {
		t.Fatal("crashed socket not cleaned")
	}
}
