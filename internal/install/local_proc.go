package install

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The processes of a local instance.
//
// Each is started in a session of its own, so it outlives this command and the
// terminal it ran in, and is found again through a pid file. Nothing restarts
// one that dies: `up` starts whatever is not running.

// startDetached starts cmd with its output appended to logPath, records its
// pid, and lets go of it.
func startDetached(cmd *exec.Cmd, pidPath, logPath string) error {
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid
	_ = cmd.Process.Release()
	return os.WriteFile(pidPath, []byte(strconv.Itoa(pid)+"\n"), 0o600)
}

// pidIn reads the pid on the first line of a pid file, or 0. PostgreSQL's
// postmaster.pid has more lines after it.
func pidIn(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	first, _, _ := strings.Cut(string(data), "\n")
	pid, _ := strconv.Atoi(strings.TrimSpace(first))
	return pid
}

// runningPid is the pid in a pid file when a process of that pid is running
// and its command line contains want, and 0 otherwise.
//
// The command line is checked because a pid file outlives a reboot, after
// which its pid may belong to anything; sending that a signal, or waiting for
// it to answer on the server's port, would be wrong either way.
func runningPid(path, want string) int {
	pid := pidIn(path)
	if pid <= 0 || syscall.Kill(pid, 0) != nil {
		return 0
	}
	out, err := exec.Command("/bin/ps", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil || !bytes.Contains(out, []byte(want)) {
		return 0
	}
	return pid
}

// stopPid sends sig and waits for the process to go, killing it after grace.
func stopPid(pid int, sig syscall.Signal, grace time.Duration) {
	if syscall.Kill(pid, sig) != nil {
		return
	}
	deadline := time.Now().Add(grace)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// waitHTTP polls url until it answers 200, alive reports the process gone, or
// the timeout passes.
func waitHTTP(ctx context.Context, url string, timeout time.Duration, alive func() bool) error {
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(timeout)
	var last error
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			last = fmt.Errorf("%s answered %s", url, resp.Status)
		} else {
			last = err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if alive != nil && !alive() {
			return fmt.Errorf("the process exited")
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("no answer after %s: %w", timeout, last)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// logTail is the last lines of a log file, indented, for an error message.
func logTail(path string, lines int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	all := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return "      " + strings.Join(all, "\n      ")
}
