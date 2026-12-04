package snapshots

import (
	"bufio"
	"net"
	"path/filepath"
	"time"
)

// qmp sends one QMP command to a VM.
func qmp(sock, command string) error {
	c, err := net.DialTimeout("unix", sock, 3*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	rd := bufio.NewReader(c)
	if _, err := rd.ReadString('\n'); err != nil {
		return err
	}
	for _, cmd := range []string{`{"execute":"qmp_capabilities"}`, `{"execute":"` + command + `"}`} {
		if _, err := c.Write([]byte(cmd + "\n")); err != nil {
			return err
		}
		if _, err := rd.ReadString('\n'); err != nil {
			return err
		}
	}
	return nil
}

// PauseVM freezes a running VM pod (its disk stops changing) and returns the
// function that resumes it. It is a no-op for VMs that are not running.
func PauseVM(podDir, pod string) func() {
	sock := filepath.Join(podDir, pod, "vm", "qmp.sock")
	if qmp(sock, "stop") != nil {
		return func() {}
	}
	return func() { _ = qmp(sock, "cont") }
}
