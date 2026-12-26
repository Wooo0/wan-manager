//go:build windows

package openvpn

import "os"

// terminateProcess Windows 下直接终止进程（仅用于开发环境）。
func terminateProcess(p *os.Process) error {
	if p == nil {
		return nil
	}
	return p.Kill()
}
