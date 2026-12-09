//go:build unix

package discover

import (
	"context"
	"fmt"
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// listenReuse 在指定 UDP 端口上监听，允许和同机的其他进程共用。
//
// 同一台机器上可能有 Home Assistant 或 tinytuya 也在监听 6667。没设
// SO_REUSEADDR 和 SO_REUSEPORT 的话会报「端口已被占用」。
func listenReuse(ctx context.Context, port int) (net.PacketConn, error) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		err := c.Control(func(fd uintptr) {
			if serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); serr != nil {
				return
			}
			serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1)
		})
		if err != nil {
			return err
		}
		return serr
	}}
	return lc.ListenPacket(ctx, "udp4", fmt.Sprintf(":%d", port))
}
