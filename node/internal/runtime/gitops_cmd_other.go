//go:build !unix

package runtime

import (
	"os/exec"
	"time"
)

func configureGitCmd(cmd *exec.Cmd) {
	cmd.WaitDelay = 3 * time.Second
}
