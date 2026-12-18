package sandbox

import (
	"context"
	"errors"
)

// SmokeBash tests the actual pinned worker with the same container policy as a
// job. No workspace I/O, daemon credentials or client-supplied source.
func SmokeBash(ctx context.Context, r Runner) error {
	const source = "set -eu -o pipefail\npwd\ngrep -Fx goloom-sandbox /workspace/probe.txt | sed -n '1p'"
	result, err := r.Run(ctx, Input{Tool: "bash_exec", Source: source, Files: []File{{Name: "probe.txt", Data: []byte("goloom-sandbox\n")}}})
	if err != nil || result.ExitCode != 0 || result.Truncated || result.Stdout != "/workspace\ngoloom-sandbox\n" || result.Stderr != "" {
		return errors.New("offline Bash startup check failed: check the worker SHA, rootless daemon and cgroup limits")
	}
	return nil
}
