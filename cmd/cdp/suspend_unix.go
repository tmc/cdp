//go:build unix

package main

import (
	"os"
	"os/signal"
	"syscall"
)

// suspendProcess sends SIGTSTP to the current process and waits until SIGCONT
// resumes it, preventing the caller from re-entering raw terminal mode before
// the parent shell regains control of the TTY.
func suspendProcess() error {
	contCh := make(chan os.Signal, 1)
	signal.Notify(contCh, syscall.SIGCONT)
	defer signal.Stop(contCh)

	if err := syscall.Kill(os.Getpid(), syscall.SIGTSTP); err != nil {
		return err
	}
	<-contCh
	return nil
}
