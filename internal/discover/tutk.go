package discover

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/lvxudong/cam-grabber/tutk"
)

// TUTKPort 是 TUTK 局域网搜索的目标端口。
const TUTKPort = 32761

// TUTKInterval 是重发搜索包的间隔。
const TUTKInterval = 500 * time.Millisecond

// TUTK 用局域网搜索找摄像头当前的 IP。
//
// 它就是把 tutk.Dial 握手的第一步（stageBroadcast）发到子网广播地址，
// 谁应答就是谁。应答里带 UID，按 UID 过滤，所以局域网里有别的 TUTK
// 设备也不会认错。
//
// 发现只负责找 IP，不负责认证——拿到的地址后面还要走完整的
// UID + 账号密码认证。
func TUTK(ctx context.Context, uid string, targets []*net.UDPAddr) (net.IP, error) {
	if uid == "" {
		return nil, errors.New("discover: 需要 UID")
	}
	if len(targets) == 0 {
		return nil, errors.New("discover: 没有可用的广播地址")
	}

	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	// ctx 取消时让阻塞中的读操作立刻返回
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	pkt := tutk.LanSearchPacket(uid)

	go func() {
		t := time.NewTicker(TUTKInterval)
		defer t.Stop()
		for {
			for _, tgt := range targets {
				conn.WriteToUDP(pkt, tgt)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()

	buf := make([]byte, 2048)
	for {
		conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		if tutk.IsLanSearchReplyFor(buf[:n], uid) {
			return from.IP, nil
		}
	}
}
