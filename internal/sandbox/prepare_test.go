//go:build linux

package sandbox

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestComposeSandboxPreparationRefusesRootfulAndPreservesSecrets(t *testing.T) {
	tmp := t.TempDir()
	scripts := filepath.Join(tmp, "scripts")
	if e := os.Mkdir(scripts, 0700); e != nil {
		t.Fatal(e)
	}
	script, err := os.ReadFile("../../scripts/prepare-sandbox.sh")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(scripts, "prepare-sandbox.sh")
	if err = os.WriteFile(path, script, 0700); err != nil {
		t.Fatal(err)
	}
	// Short path: Linux limits Unix socket names to 107 bytes.
	listenerDir, e := os.MkdirTemp("", "goloom-sock-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.Remove(listenerDir)
	sock := filepath.Join(listenerDir, "docker.sock")
	if e = syscall.Mknod(sock, syscall.S_IFSOCK|0600, 0); e != nil {
		t.Fatalf("create fixture socket inode: %v", e)
	}
	defer os.Remove(sock)
	fake := "#!/usr/bin/env bash\nset -eu\ncase \"$*\" in\n *SecurityOptions*) if [[ \"$1\" == --host && \"$TEST_ROOTLESS\" == yes ]]; then echo name=rootless; else echo name=seccomp; fi;;\n *CgroupVersion*) echo '2 systemd true true true true';;\n *' build '*) :;;\n *' image inspect '*) echo sha256:" + strings.Repeat("a", 64) + ";;\n *) exit 91;; esac\n"
	if e = os.WriteFile(filepath.Join(scripts, "docker"), []byte(fake), 0700); e != nil {
		t.Fatal(e)
	}
	run := func(rootless string) ([]byte, error) {
		c := exec.Command(path, sock)
		c.Env = append(c.Environ(), "PATH="+scripts+":"+os.Getenv("PATH"), "TEST_ROOTLESS="+rootless)
		return c.CombinedOutput()
	}
	raw, e := run("no")
	if e == nil || !bytes.Contains(raw, []byte("Refusing rootful Docker")) {
		t.Fatalf("rootful not refused: %v %s", e, raw)
	}
	f := filepath.Join(tmp, ".env.sandbox-managed")
	if _, e = os.Stat(f); !os.IsNotExist(e) {
		t.Fatal("wrote configuration on failure")
	}
	raw, e = run("yes")
	if e != nil {
		t.Fatalf("prepare: %v %s", e, raw)
	}
	cfg, e := os.ReadFile(f)
	if e != nil {
		t.Fatal(e)
	}
	info, _ := os.Stat(f)
	if info.Mode().Perm() != 0600 {
		t.Fatal("token file is not private")
	}
	parts := strings.Split(string(cfg), "GOLOOM_MANAGED_BROKER_TOKEN=")
	if len(parts) != 2 || len(strings.TrimSpace(parts[1])) != 64 || strings.Contains(string(raw), strings.TrimSpace(parts[1])) {
		t.Fatal("incorrect token handling")
	}
	if raw, e = run("yes"); e != nil {
		t.Fatal(e, string(raw))
	}
	second, e := os.ReadFile(f)
	if e != nil || !bytes.Equal(cfg, second) {
		t.Fatal("token rotated unexpectedly")
	}
}
