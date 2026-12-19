package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var imageID = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

type Docker struct{ executable, socket, image string }

type bounded struct {
	buf       bytes.Buffer
	remaining int
	hit       bool
}

func (b *bounded) Write(p []byte) (int, error) {
	n := len(p)
	if n > b.remaining {
		p = p[:b.remaining]
		b.hit = true
	}
	_, _ = b.buf.Write(p)
	b.remaining -= len(p)
	return n, nil
}

// Docker runs separately on the VPS. This accepts only a local rootless daemon
// and an immutable locally installed image ID, never a request-supplied image.
func NewDocker(ctx context.Context, socket, image string) (*Docker, error) {
	if !filepath.IsAbs(socket) || !imageID.MatchString(image) {
		return nil, errors.New("set a local absolute rootless socket and a sha256 image ID")
	}
	st, err := os.Lstat(socket)
	if err != nil || st.Mode()&os.ModeSocket == 0 {
		return nil, errors.New("rootless Docker socket unavailable")
	}
	prog, err := exec.LookPath("docker")
	if err != nil {
		return nil, errors.New("Docker CLI unavailable")
	}
	if !filepath.IsAbs(prog) {
		return nil, errors.New("Docker CLI must resolve to an absolute path")
	}
	x := &Docker{prog, socket, image}
	logs := &bounded{remaining: 4096}
	cmd := x.command(ctx, "info", "--format", `{"security":{{json .SecurityOptions}},"cgroup":{{json .CgroupVersion}},"driver":{{json .CgroupDriver}},"memory":{{json .MemoryLimit}},"swap":{{json .SwapLimit}},"cpu":{{json .CPUCfsQuota}},"pids":{{json .PidsLimit}}}`)
	cmd.Stdout = logs
	cmd.Stderr = io.Discard
	var host struct {
		Security []string `json:"security"`
		CGroup   string   `json:"cgroup"`
		Driver   string   `json:"driver"`
		Memory   bool     `json:"memory"`
		Swap     bool     `json:"swap"`
		CPU      bool     `json:"cpu"`
		PIDs     bool     `json:"pids"`
	}
	if cmd.Run() != nil || logs.hit || json.Unmarshal(logs.buf.Bytes(), &host) != nil {
		return nil, errors.New("could not verify the Docker isolation backend")
	}
	ok := false
	for _, option := range host.Security {
		ok = ok || strings.Split(option, ",")[0] == "name=rootless"
	}
	if !ok || host.CGroup != "2" || host.Driver != "systemd" || !host.Memory || !host.Swap || !host.CPU || !host.PIDs {
		return nil, errors.New("broker requires rootless Docker with delegated cgroup v2 CPU, memory, swap and PID limits")
	}
	return x, nil
}
func (d *Docker) command(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, d.executable, append([]string{"--host", "unix://" + d.socket}, args...)...)
	c.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "DOCKER_CONFIG=" + filepath.Join(filepath.Dir(d.socket), ".goloom-unused-docker-config")}
	c.WaitDelay = 2 * time.Second
	return c
}
func runArgs(name, image string) []string {
	return []string{
		"run", "--rm", "--pull=never", "--name=" + name, "--interactive", "--network=none", "--read-only",
		"--cap-drop=ALL", "--security-opt=no-new-privileges:true", "--pids-limit=64", "--memory=256m", "--memory-swap=256m", "--cpus=0.50",
		"--log-driver=none", "--ulimit=nofile=256:512", "--user=10001:10001",
		"--tmpfs=/tmp:rw,noexec,nosuid,nodev,size=16m,mode=1777,nr_inodes=320",
		"--tmpfs=/workspace:rw,noexec,nosuid,nodev,size=32m,uid=10001,gid=10001,mode=0700,nr_inodes=8192",
		"--workdir=/workspace", "--entrypoint=/usr/local/bin/python", image, "-I", "/usr/local/lib/goloom_worker.py",
	}
}
func (d *Docker) Run(ctx context.Context, input Input) (Result, error) {
	var output Result
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return output, err
	}
	name := "goloom-" + hex.EncodeToString(random[:])
	raw, err := json.Marshal(input)
	if err != nil {
		return output, err
	}
	cmd := d.command(ctx, runArgs(name, d.image)...)
	logs := &bounded{remaining: 34 << 20}
	cmd.Stdout = logs
	cmd.Stderr = io.Discard
	cmd.Stdin = bytes.NewReader(raw)
	if err = cmd.Run(); err != nil || logs.hit {
		// The CLI can time out before the daemon removes the known temporary container.
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = d.command(cleanup, "rm", "-f", name).Run()
		cancel()
		return output, errors.New("offline sandbox did not finish normally")
	}
	dec := json.NewDecoder(&logs.buf)
	dec.DisallowUnknownFields()
	if dec.Decode(&output) != nil || dec.Decode(&struct{}{}) != io.EOF || output.ExitCode < -64 || output.ExitCode > 255 {
		return Result{}, errors.New("malformed sandbox output")
	}
	return output, nil
}
