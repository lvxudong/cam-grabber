// discoverprobe 用来确认两台摄像头会不会应答局域网搜索/广播。
//
// 这是 D0 阶段的抓包工具：不需要 sudo，TUTK 的应答是回给我们自己 socket
// 的单播，涂鸦用的端口都大于 1024。
//
//	discoverprobe tutk --uid <UID> --secs 5
//	discoverprobe tuya --dev-id <devId> --passive 30s --probe 15s
package main

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	lan "github.com/lvxudong/cam-grabber/third_party/tuyalan"
	"github.com/lvxudong/cam-grabber/tutk"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "用法: discoverprobe tutk|tuya [选项]")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "tutk":
		runTUTK(os.Args[2:])
	case "tuya":
		runTuya(os.Args[2:])
	default:
		fmt.Fprintf(os.Stderr, "未知子命令 %q\n", os.Args[1])
		os.Exit(2)
	}
}

// broadcastTargets 返回本机每个可用 IPv4 网卡的子网广播地址。
func broadcastTargets() []net.IP {
	ifcs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []net.IP
	for _, ifc := range ifcs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagBroadcast == 0 ||
			ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagPointToPoint != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipn.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			ones, bits := ipn.Mask.Size()
			if bits != 32 || ones > 30 {
				continue
			}
			b := make(net.IP, 4)
			for i := 0; i < 4; i++ {
				b[i] = ip4[i] | ^ipn.Mask[i]
			}
			out = append(out, b)
		}
	}
	return out
}

func runTUTK(args []string) {
	fs := flag.NewFlagSet("tutk", flag.ExitOnError)
	uid := fs.String("uid", "", "设备的 TUTK UID")
	secs := fs.Duration("secs", 5*time.Second, "搜多久")
	fs.Parse(args)
	if *uid == "" {
		fmt.Fprintln(os.Stderr, "需要 --uid")
		os.Exit(2)
	}

	targets := broadcastTargets()
	fmt.Printf("本机广播地址: %v\n", targets)
	if len(targets) == 0 {
		fmt.Println("没有可用的广播地址")
		return
	}

	conn, err := net.ListenUDP("udp4", nil)
	if err != nil {
		fmt.Println("监听失败:", err)
		return
	}
	defer conn.Close()

	pkt := tutk.LanSearchPacket(*uid)
	fmt.Printf("搜索包 %d 字节: %s\n", len(pkt), hex.EncodeToString(pkt[:32]))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *secs)
	defer cancel()

	go func() {
		t := time.NewTicker(500 * time.Millisecond)
		defer t.Stop()
		for {
			for _, b := range targets {
				conn.WriteToUDP(pkt, &net.UDPAddr{IP: b, Port: 32761})
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()

	buf := make([]byte, 2048)
	n := 0
	for {
		conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		m, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-ctx.Done():
				fmt.Printf("\n结束，收到 %d 个包\n", n)
				return
			default:
				continue
			}
		}
		n++
		raw := buf[:m]
		plain := tutk.ReverseTransCodePartial(nil, raw)
		head := plain
		if len(head) > 64 {
			head = head[:64]
		}
		fmt.Printf("\n#%d 来自 %s  长度 %d\n", n, from, m)
		fmt.Printf("  还原后前 64 字节: %s\n", hex.EncodeToString(head))
		fmt.Printf("  是搜索应答: %v\n", tutk.IsLanSearchReply(raw))
		fmt.Printf("  含 UID 的 ASCII: %v\n", strings.Contains(string(plain), *uid))
		dumpUIDFields(plain, *uid)
	}
}

// dumpUIDFields 把还原后报文里所有能打印的 ASCII 片段列出来，
// 方便判断 UID 到底在哪个偏移。
func dumpUIDFields(plain []byte, uid string) {
	var cur []byte
	flush := func() {
		if len(cur) >= 8 {
			fmt.Printf("    ASCII 片段 @%d: %q\n", 0, string(cur))
		}
		cur = nil
	}
	for _, b := range plain {
		if b >= 0x20 && b < 0x7f {
			cur = append(cur, b)
		} else {
			flush()
		}
	}
	flush()
	if i := strings.Index(string(plain), uid); i >= 0 {
		fmt.Printf("    UID 出现在偏移 %d\n", i)
	}
}

var tuyaUDPKey = func() []byte {
	h := md5.Sum([]byte("yGAdlopoPVldABfn"))
	return h[:]
}()

type tuyaInfo struct {
	IP      string `json:"ip"`
	GwID    string `json:"gwId"`
	Version string `json:"version"`
	From    string `json:"from"`
}

func decodeTuya(b []byte) (tuyaInfo, string, error) {
	var info tuyaInfo
	var payload []byte
	var kind string
	switch {
	case len(b) >= 4 && b[0] == 0x00 && b[1] == 0x00 && b[2] == 0x66 && b[3] == 0x99:
		kind = "6699(GCM)"
		_, p, err := lan.Unpack6699(tuyaUDPKey, b)
		if err != nil {
			return info, kind, err
		}
		payload = []byte(strings.TrimRight(string(lan.StripRetcode(p)), "\x00"))
	case len(b) > 0 && b[0] == '{':
		kind = "json"
		payload = []byte(strings.TrimRight(string(b), "\x00"))
	default:
		kind = fmt.Sprintf("未知前缀 %x", b[:min(4, len(b))])
		return info, kind, fmt.Errorf("不支持的前缀")
	}
	if err := json.Unmarshal(payload, &info); err != nil {
		return info, kind, err
	}
	return info, kind, nil
}

func runTuya(args []string) {
	fs := flag.NewFlagSet("tuya", flag.ExitOnError)
	devID := fs.String("dev-id", "", "设备的 devId/gwId")
	passive := fs.Duration("passive", 30*time.Second, "被动监听多久")
	probe := fs.Duration("probe", 15*time.Second, "主动探测多久（0 表示不探测）")
	fs.Parse(args)

	ports := []int{6666, 6667, 7000}
	conns := map[int]*net.UDPConn{}
	for _, p := range ports {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: p})
		if err != nil {
			fmt.Printf("端口 %d 监听失败: %v\n", p, err)
			continue
		}
		conns[p] = c
		defer c.Close()
	}
	fmt.Printf("监听端口: %v\n", keys(conns))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, passive_dur(ctx, *passive, *probe))
	defer cancel()

	total := *passive
	if *probe > 0 && *probe > total {
		total = *probe
	}

	// 被动监听
	for p, c := range conns {
		go func(p int, c *net.UDPConn) {
			buf := make([]byte, 4096)
			for {
				c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
				n, from, err := c.ReadFromUDP(buf)
				if err != nil {
					select {
					case <-ctx.Done():
						return
					default:
						continue
					}
				}
				info, kind, derr := decodeTuya(buf[:n])
				fmt.Printf("\n[端口 %d] 来自 %s  长度 %d  格式 %s\n", p, from, n, kind)
				fmt.Printf("  前 4 字节: %s\n", hex.EncodeToString(buf[:min(4, n)]))
				if derr != nil {
					fmt.Printf("  解码失败: %v\n", derr)
					continue
				}
				fmt.Printf("  ip=%q gwId=%q version=%q from=%q\n", info.IP, info.GwID, info.Version, info.From)
				if *devID != "" {
					fmt.Printf("  gwId 匹配: %v\n", info.GwID == *devID)
				}
			}
		}(p, c)
	}

	// 主动探测：往 7000 广播 REQ_DEVINFO
	if *probe > 0 {
		go func() {
			t := time.NewTicker(2 * time.Second)
			defer t.Stop()
			for {
				for _, b := range broadcastTargets() {
					pkt, err := tuyaProbe()
					if err != nil {
						return
					}
					if c, ok := conns[7000]; ok {
						c.WriteToUDP(pkt, &net.UDPAddr{IP: b, Port: 7000})
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		}()
	}

	<-ctx.Done()
	fmt.Println("\n结束")
	_ = total
}

func passive_dur(_ context.Context, a, b time.Duration) time.Duration {
	if b > a {
		return b + time.Second
	}
	return a + time.Second
}

func tuyaProbe() ([]byte, error) {
	body := []byte(`{"from":"app","ip":"0.0.0.0"}`)
	iv := []byte("0123456789ab")
	return lan.Pack6699(tuyaUDPKey, iv, 0, 0x25, body)
}

func keys(m map[int]*net.UDPConn) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
