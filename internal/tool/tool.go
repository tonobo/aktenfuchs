// Package tool starts the programs that read files of strangers.
package tool

import (
	"context"
	"os"
	"os/exec"
)

// Command is exec.CommandContext without the environment of this process: that
// has the login of the database and all keys, and a hole in a PDF program would
// hand them to whoever sent the file.
func Command(ctx context.Context, dir, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = []string{"LC_ALL=C.UTF-8", "OMP_THREAD_LIMIT=1"} // jobs run side by side already
	for _, k := range []string{"PATH", "HOME", "TMPDIR", "TESSDATA_PREFIX"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	return cmd
}
