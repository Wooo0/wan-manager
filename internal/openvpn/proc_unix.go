//go:build !windows

package openvpn

import (
	"os"
	"syscall"
)

// terminateProcess 优先发送 SIGTERM 让 OpenVPN 优雅退出（清理 tun 设备）。
func terminateProcess(p *os.Process) error {
	if p == nil {
		return nil
	}
	if err := p.Signal(syscall.SIGTERM); err != nil {
		return p.Kill()
	}
	return nil
}
