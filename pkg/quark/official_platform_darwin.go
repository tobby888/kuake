//go:build darwin

package quark

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

const officialMacExecutable = "/Applications/QuarkCloudDrive.app/Contents/MacOS/QuarkCloudDrive"

func officialClientExecutable() (string, error) {
	info, err := os.Stat(officialMacExecutable)
	if err != nil || !info.Mode().IsRegular() {
		return "", ErrOfficialLoginUnavailable
	}
	return officialMacExecutable, nil
}

func configureOfficialCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// stopOfficialProcess terminates the isolated official Electron process group
// and waits for the root process so its temporary profile can be removed.
func stopOfficialProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		<-done
	}
}
