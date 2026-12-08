package main

import (
	"flag"
	"log"
	"net"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/xudonlyu/haima-grabber/tutk"
)

// ── TCP 分发 ──
type hub struct {
	mu      sync.Mutex
	clients []net.Conn
	ready   map[net.Conn]bool
	hist    []byte // 最近的历史码流（从 VPS 起）
}

func (h *hub) add(c net.Conn) {
	h.mu.Lock()
	h.clients = append(h.clients, c)
	if h.ready == nil {
		h.ready = make(map[net.Conn]bool)
	}
	h.ready[c] = false
	n := len(h.clients)
	pre := h.hist
	h.mu.Unlock()
	log.Printf("客户端接入 %s（共 %d）", c.RemoteAddr(), n)
	if len(pre) > 0 {
		c.Write(pre)
		log.Printf("  补发历史 %d 字节", len(pre))
	}
	h.mu.Lock()
	h.ready[c] = true
	h.mu.Unlock()
}

func (h *hub) send(b []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	alive := h.clients[:0]
	for _, c := range h.clients {
		if !h.ready[c] {
			alive = append(alive, c)
			continue
		}
		c.SetWriteDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Write(b); err != nil {
			c.Close()
			delete(h.ready, c)
			continue
		}
		alive = append(alive, c)
	}
	h.clients = alive
}

func (h *hub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

func (h *hub) resetHist(b []byte) {
	h.mu.Lock()
	h.hist = append([]byte{}, b...)
	// 所有等待中的客户端现在开始收：先补关键帧，然后跟实时流
	h.mu.Unlock()
}

func (h *hub) appendHist(b []byte) {
	h.mu.Lock()
	if h.hist != nil {
		h.hist = append(h.hist, b...)
		if len(h.hist) > 8*1024*1024 {
			h.hist = nil // 超过 8MB 作废，等下一个关键帧
		}
	}
	h.mu.Unlock()
}

func discoverCamera(mac string) string {
	for i := 0; i < 3; i++ {
		if ip := FindIPByMAC(mac); ip != "" {
			return ip
		}
		if i < 2 {
			time.Sleep(time.Second)
		}
	}
	log.Printf("自动发现失败（3 次），回退到 --host")
	return ""
}

func main() {
	host := flag.String("host", "", "摄像头 IP（--mac 找不到时的兜底）")
	mac := flag.String("mac", "", "摄像头 MAC（自动发现 IP）")
	uid := flag.String("uid", "", "TUTK UID（必填）")
	user := flag.String("user", "admin", "账号（通常是 admin）")
	pass := flag.String("pass", "", "TUTK 密码（必填）")
	port := flag.Int("port", 5090, "TCP 输出端口")
	outFile := flag.String("out", "", "可选：同时写文件")
	flag.Parse()
	if *uid == "" || *pass == "" {
		log.Fatalf("必须提供 --uid / --pass")
	}
	if *host == "" && *mac == "" {
		log.Fatalf("必须提供 --mac 或 --host")
	}

	l, err := net.Listen("tcp", "0.0.0.0:"+itoa(*port))
	if err != nil {
		log.Fatalf("监听失败: %v", err)
	}
	log.Printf("TCP 输出: 0.0.0.0:%d", *port)

	h := &hub{ready: make(map[net.Conn]bool)}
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

	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		<-sig
		os.Exit(0)
	}()

	// 启动时自动发现，之后每轮重连都重新发现（IP 会变）
	for {
		target := *host
		if ip := discoverCamera(*mac); ip != "" {
			if ip != target {
				log.Printf("自动发现摄像头: %s（原配置 %s）", ip, target)
			}
			target = ip
		}
		if err := run(target, *uid, *user, *pass, h, f, &frames); err != nil {
			log.Printf("会话结束: %v，3 秒后重连", err)
			time.Sleep(3 * time.Second)
		}
	}
}

func run(host, uid, user, pass string, h *hub, f *os.File, frames *int64) error {
	c, err := tutk.Dial(host, uid, user, pass)
	if err != nil {
		return err
	}
	defer c.Close()
	log.Printf("已连接 %s %s", c.Protocol(), c.Version())

	c.WriteCommand(255, make([]byte, 2))
	c.WriteCommand(511, make([]byte, 8))
	c.WriteCommand(768, make([]byte, 8))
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
		_, payload, err := c.ReadPacket()
		if err != nil {
			return err
		}
		if len(payload) < 5 {
			continue
		}
		// 只保留视频：完整帧一定以 Annex-B 起始码开头。
		// 音频帧（784B 那种）不带起始码，混进来会让硬解失败。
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

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
