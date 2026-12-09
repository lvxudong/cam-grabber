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

	"github.com/lvxudong/cam-grabber/internal/gate"
	"github.com/lvxudong/cam-grabber/internal/media"
	"github.com/lvxudong/cam-grabber/tutk"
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

// gapLost 是消费端按帧号算出的累计丢帧数，包级便于心跳打印。
var gapLost int64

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
			log.Printf("帧 %d  客户端 %d  丢帧 %d", atomic.LoadInt64(&frames), h.count(), atomic.LoadInt64(&gapLost))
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

// startStream 发一次 START 序列（255/511/768）。
// 摄像头对这些命令不回 ACK，所以这里无法确认是否生效，
// 重发由 run 里「3 秒没收到视频」的逻辑负责。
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

	var lastRead int64
	var lastLost int64 // 会话层的丢帧计数，仅用于日志
	// 丢帧检测放在消费端：丢帧可能发生在组装、重排缓冲，也可能发生在
	// 接收队列满了被挤掉。最后这种情况在组装层看不到，只有拿到帧号才能发现。
	g := gate.New()
	var prevLost uint64
	atomic.StoreInt64(&lastRead, time.Now().UnixNano())

	// START 重发：摄像头对 START 不回 ACK，UDP 发送也几乎不报错，
	// 所以「发失败」几乎不会发生。真正会失败的是包丢了或者摄像头还没准备好，
	// 这两种都只能从「有没有收到视频」看出来。3 秒没视频就再发一次。
	go func() {
		for i := 0; i < 3; i++ {
			time.Sleep(3 * time.Second)
			if time.Since(time.Unix(0, atomic.LoadInt64(&lastRead))) < 3*time.Second {
				return // 已经在出帧了
			}
			log.Printf("3 秒没收到视频，重发 START（第 %d 次）", i+1)
			if err := startStream(c); err != nil {
				log.Printf("重发 START 失败: %v", err)
				return
			}
		}
	}()

	// 看门狗：ReadPacket 可能永久阻塞（摄像头断流），
	// 用独立 goroutine 检测空闲并强制关闭连接来解除阻塞。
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
		fr, err := c.ReadFrame()
		if err != nil {
			return err
		}
		payload := fr.Data
		if len(payload) < 5 {
			continue
		}
		if fr.Kind != media.Video || fr.Codec != media.Codec(tutk.CodecH265) {
			continue
		}

		if !g.Video(fr.FrameNo, fr.Key) {
			if lost := g.Lost - prevLost; lost > 0 {
				prevLost = g.Lost
				log.Printf("视频帧号跳变，丢 %d 帧，等待关键帧", lost)
				atomic.AddInt64(&gapLost, int64(lost))
			}
			continue
		}
		atomic.StoreInt64(&lastRead, time.Now().UnixNano())

		// 丢帧检测在会话层做：按视频帧号判断，跳号就丢到下一个关键帧。
		// 这里只把累计次数打出来，方便观察。
		if lost := c.LostFrames(); lost != lastLost {
			log.Printf("会话丢帧累计 %d 次", lost)
			lastLost = lost
		}

		isHeader := nalTypeOf(payload) == 32

		emit(h, f, frames, payload, isHeader)
	}
}
