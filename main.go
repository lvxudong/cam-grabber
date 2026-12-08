package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/lvxudong/haima-grabber/tutk"
)

// stripStartCode 去掉 Annex-B 起始码（3 或 4 字节）。
// ReadPacket 返回的载荷已经带起始码，emit 再补一个就会出现双起始码。
func stripStartCode(b []byte) []byte {
	if len(b) >= 4 && b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] == 1 {
		return b[4:]
	}
	if len(b) >= 3 && b[0] == 0 && b[1] == 0 && b[2] == 1 {
		return b[3:]
	}
	return b
}

func emit(h *hub, f *os.File, frames *int64, nal []byte, isHeader bool) {
	nal = stripStartCode(nal)
	pkt := make([]byte, 0, 4+len(nal))
	pkt = append(pkt, 0, 0, 0, 1)
	pkt = append(pkt, nal...)

	if f != nil {
		if _, err := f.Write(pkt); err != nil {
			log.Printf("写文件失败: %v", err)
		}
	}
	atomic.AddInt64(frames, 1)
	h.publish(pkt, isHeader)
}

// nalTypeOf 从 Annex-B 载荷里取 NAL 类型，兼容 3 字节和 4 字节起始码。
func nalTypeOf(b []byte) byte {
	i := 0
	for i+2 < len(b) && b[i] == 0 {
		i++
	}
	if i < 2 || i >= len(b) || b[i] != 1 {
		return 0
	}
	if i+1 >= len(b) {
		return 0
	}
	return (b[i+1] >> 1) & 0x3F
}

func main() {
	host := flag.String("host", "", "摄像头 IP（--mac 找不到时的兜底）")
	mac := flag.String("mac", "", "摄像头 MAC（自动发现 IP）")
	uid := flag.String("uid", "", "TUTK UID（必填）")
	user := flag.String("user", "admin", "账号（通常是 admin）")
	pass := flag.String("pass", "", "TUTK 密码（必填）")
	listen := flag.String("listen", "127.0.0.1", "TCP 监听地址")
	port := flag.Int("port", 5090, "TCP 输出端口")
	outFile := flag.String("out", "", "可选：同时写文件")
	flag.Parse()
	envStr(uid, "HAIMA_UID")
	envStr(pass, "HAIMA_PASS")

	if *uid == "" || *pass == "" {
		log.Fatalf("必须提供 --uid / --pass")
	}
	if *host == "" && *mac == "" {
		log.Fatalf("必须提供 --mac 或 --host")
	}

	l, err := net.Listen("tcp", net.JoinHostPort(*listen, strconv.Itoa(*port)))
	if err != nil {
		log.Fatalf("监听失败: %v", err)
	}
	log.Printf("TCP 输出: %s", l.Addr())

	h := newHub()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			if tc, ok := c.(*net.TCPConn); ok {
				tc.SetNoDelay(true)
			}
			h.add(c)
		}
	}()

	var f *os.File
	if *outFile != "" {
		f, err = os.Create(*outFile)
		if err != nil {
			log.Fatalf("打开输出文件失败: %v", err)
		}
	}

	var frames int64
	go func() {
		for range time.Tick(5 * time.Second) {
			log.Printf("帧 %d  客户端 %d", atomic.LoadInt64(&frames), h.count())
		}
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		<-sig
		log.Printf("收到退出信号")
		cancel()
	}()

	// 每轮重连前重新发现 IP（DHCP 会换地址），失败按退避重试
	backoff := 3 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}

		target := *host
		if *mac != "" {
			if ip := discoverCamera(*mac); ip != "" {
				if ip != target {
					log.Printf("自动发现摄像头: %s（原配置 %s）", ip, target)
				}
				target = ip
			} else if target == "" {
				log.Printf("发现失败且没有 --host 兜底，跳过这一轮")
				if !sleepCtx(ctx, backoff) {
					return
				}
				backoff = nextBackoff(backoff)
				continue
			}
		}

		start := time.Now()
		err := run(ctx, target, *uid, *user, *pass, h, f, &frames)

		if time.Since(start) > 60*time.Second {
			backoff = 3 * time.Second
		}
		if err != nil {
			log.Printf("会话结束: %v，等待 %v 后重连", err, backoff)
		}
		if !sleepCtx(ctx, backoff) {
			return
		}
		backoff = nextBackoff(backoff)
	}
}

// envStr 在 flag 没给值时用环境变量补上。
func envStr(v *string, key string) {
	if *v == "" {
		if e := os.Getenv(key); e != "" {
			*v = e
		}
	}
}

func nextBackoff(d time.Duration) time.Duration {
	d *= 2
	if d > 5*time.Minute {
		return 5 * time.Minute
	}
	return d
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// startStream 发 START 序列。会话建立后需要一点时间才能接受命令，
// 所以这里带重试。
func startStream(c *tutk.Conn) error {
	cmds := []struct {
		id  uint32
		buf []byte
	}{
		{255, make([]byte, 2)},
		{511, make([]byte, 8)},
		{768, make([]byte, 8)},
	}

	// 会话刚建立时命令可能发不出去，重试几次
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		lastErr = nil
		ok := true
		for _, cmd := range cmds {
			if err := c.SendCommand(cmd.id, cmd.buf); err != nil {
				lastErr = err
				ok = false
				break
			}
		}
		if ok {
			return nil
		}
		log.Printf("START 重试 %d: %v", attempt+1, lastErr)
		time.Sleep(300 * time.Millisecond)
	}
	return fmt.Errorf("START 序列失败: %w", lastErr)
}

func run(ctx context.Context, host, uid, user, pass string, h *hub, f *os.File, frames *int64) error {
	c, err := tutk.Dial(host, uid, user, pass)
	if err != nil {
		return err
	}
	defer c.Close()

	// ctx 取消时关闭连接，让阻塞中的 ReadPacket 立刻返回。
	// 否则 Ctrl-C 和 launchd stop 都要等到看门狗超时才会退出。
	stopOnCancel := context.AfterFunc(ctx, func() { c.Close() })
	defer stopOnCancel()
	log.Printf("已连接 %s %s", c.Protocol(), c.Version())

	// Dial 返回时会话可能还没登录完，第一次发 START 会失败，
	// 所以重试几次而不是直接放弃。
	if err := startStream(c); err != nil {
		return err
	}
	log.Printf("已发送 START")

	// 看门狗：ReadPacket 可能永久阻塞（摄像头断流），
	// 用独立 goroutine 检测空闲并强制关闭连接来解除阻塞。
	var lastRead int64
	var lastLost int64
	resync := false
	atomic.StoreInt64(&lastRead, time.Now().UnixNano())
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if time.Since(time.Unix(0, atomic.LoadInt64(&lastRead))) > 10*time.Second {
					log.Printf("看门狗：10 秒无数据，关闭连接重连")
					c.Close()
					return
				}
			}
		}
	}()
	defer close(stop)

	for {
		hdr, payload, err := c.ReadPacket()
		if err != nil {
			return err
		}
		if len(payload) < 5 {
			continue
		}
		// FRAMEINFO 第 8 字节是 codec_id 主类型（0x50 是 HEVC），
		// 第 9 字节是子类型。两个都确认，避免把音频（0x8x）当成视频。
		if len(hdr) < 1 || hdr[0] != tutk.CodecH265 {
			continue
		}
		// 不再看起始码：合法的 3 字节起始码 00 00 01 会被误判。
		// 只要求载荷非空，Annex-B 起始码在解析侧补齐。
		if len(payload) == 0 {
			continue
		}
		atomic.StoreInt64(&lastRead, time.Now().UnixNano())

		// 会话层丢过帧：后面的 P 帧会参考丢失的帧，继续发只会花屏。
		// 丢弃直到下一个参数集，从新的 GOP 干净开始。
		if lost := c.LostFrames(); lost != lastLost {
			if !resync {
				log.Printf("会话丢帧 %d 次，等待下一个参数集", lost-lastLost)
				resync = true
			}
			lastLost = lost
		}

		isHeader := nalTypeOf(payload) == 32
		if resync && !isHeader {
			continue
		}
		if isHeader {
			resync = false
		}

		emit(h, f, frames, payload, isHeader)
	}
}
