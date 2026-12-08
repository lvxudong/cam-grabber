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

func emit(h *hub, f *os.File, frames *int64, nal []byte, first byte, isKey bool) {
	pkt := make([]byte, 0, 4+len(nal))
	pkt = append(pkt, 0, 0, 0, 1)
	pkt = append(pkt, nal...)

	h.send(pkt)
	if f != nil {
		f.Write(pkt)
	}
	atomic.AddInt64(frames, 1)

	if isKey {
		h.resetHist(pkt)
	} else {
		h.appendHist(pkt)
	}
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
	log.Printf("TCP 输出: 0.0.0.0:%d", *port)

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
		f, _ = os.Create(*outFile)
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

func run(ctx context.Context, host, uid, user, pass string, h *hub, f *os.File, frames *int64) error {
	c, err := tutk.Dial(host, uid, user, pass)
	if err != nil {
		return err
	}
	defer c.Close()
	log.Printf("已连接 %s %s", c.Protocol(), c.Version())

	if err := c.WriteCommand(255, make([]byte, 2)); err != nil {
		return fmt.Errorf("START 255: %w", err)
	}
	if err := c.WriteCommand(511, make([]byte, 8)); err != nil {
		return fmt.Errorf("START 511: %w", err)
	}
	if err := c.WriteCommand(768, make([]byte, 8)); err != nil {
		return fmt.Errorf("START 768: %w", err)
	}
	log.Printf("已发送 START")

	// 看门狗：ReadPacket 可能永久阻塞（摄像头断流），
	// 用独立 goroutine 检测空闲并强制关闭连接来解除阻塞。
	var lastRead int64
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
		// FRAMEINFO 第 8 字节是 codec_id：0x50 是 HEVC 视频，0x8x 是音频。
		// 用这个判断比看起始码可靠——音频帧不带起始码，靠起始码过滤会误伤。
		if len(hdr) < 9 || hdr[8] != 0x50 {
			continue
		}
		if payload[0] != 0 || payload[1] != 0 || payload[2] != 0 || payload[3] != 1 {
			continue
		}
		atomic.StoreInt64(&lastRead, time.Now().UnixNano())

		if f != nil {
			f.Write(payload)
		}
		h.send(payload)
		atomic.AddInt64(frames, 1)

		// 按 LESSONS.md 的做法：
		// 关键帧 → 重置缓冲，从它开始；普通帧 → 连续追加。
		// 新客户端拿到的是「从关键帧到当前」的完整连续序列，POC 才不会断。
		nalType := (payload[4] >> 1) & 0x3F
		// 从 VPS 开始重置：这样历史缓冲总是「参数集 + IDR + 后续帧」，
		// 新客户端拿到的就是完整可解的一段（缺参数集会导致 PPS out of range）。
		if nalType == 32 {
			h.resetHist(payload)
		} else {
			h.appendHist(payload)
		}
	}
}
