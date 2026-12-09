//go:build !unix

package discover

import (
	"context"
	"fmt"
	"net"
)

// listenReuse 在不支持 SO_REUSEPORT 的平台上退化成普通监听。
func listenReuse(ctx context.Context, port int) (net.PacketConn, error) {
	var lc net.ListenConfig
	return lc.ListenPacket(ctx, "udp4", fmt.Sprintf(":%d", port))
}
