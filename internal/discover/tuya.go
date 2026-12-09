package discover

import (
	"context"
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"time"

	lan "github.com/lvxudong/cam-grabber/third_party/tuyalan"
)

// TuyaUDPKey 是涂鸦局域网广播的固定密钥。
func TuyaUDPKey() []byte {
	h := md5.Sum([]byte("yGAdlopoPVldABfn"))
	return h[:]
}

// TuyaPorts 是涂鸦设备广播/应答用的端口。
var TuyaPorts = []int{6666, 6667, 7000}

// TuyaProbeInterval 是重发 REQ_DEVINFO 的间隔。
const TuyaProbeInterval = 2 * time.Second

// TuyaInfo 是从广播/应答 JSON 里解出来的设备信息。
type TuyaInfo struct {
	IP      string `json:"ip"`
	GwID    string `json:"gwId"`
	Version string `json:"version"`
	// From 是 "app" 表示这是别的 App（或者我们自己）发的探测请求，
	// 不是设备发的广播，要过滤掉。
	From string `json:"from"`
}

// DecodeTuyaBroadcast 解一个涂鸦广播/应答包。
//
// 支持两种格式：3.5 的 6699 帧（AES-GCM）和 3.1 的明文 JSON。
// 3.3 的 55AA + AES-ECB 这台设备用不到，返回错误。
func DecodeTuyaBroadcast(b []byte) (TuyaInfo, error) {
	var info TuyaInfo
	var payload []byte

	switch {
	case len(b) >= 4 && b[0] == 0x00 && b[1] == 0x00 && b[2] == 0x66 && b[3] == 0x99:
		_, p, err := lan.Unpack6699(TuyaUDPKey(), b)
		if err != nil {
			return info, err
		}
		payload = []byte(strings.TrimRight(string(lan.StripRetcode(p)), "\x00"))
	case len(b) > 0 && b[0] == '{':
		payload = []byte(strings.TrimRight(string(b), "\x00"))
	default:
		return info, fmt.Errorf("discover: 不支持的帧前缀 %x", b[:min(4, len(b))])
	}

	if err := json.Unmarshal(payload, &info); err != nil {
		return info, err
	}
	return info, nil
}

// TuyaProbe 生成发往 7000 端口的 REQ_DEVINFO 请求（cmd 0x25）。
func TuyaProbe(myIP net.IP) ([]byte, error) {
	body, err := json.Marshal(map[string]string{
		"from": "app",
		"ip":   myIP.String(),
	})
	if err != nil {
		return nil, err
	}
	// IV 用 ASCII 数字字符，沿用 6668 上的经验，不用随机字节
	iv := []byte("0123456789ab")
	return lan.Pack6699(TuyaUDPKey(), iv, 0, 0x25, body)
}

// Tuya 用局域网广播找摄像头当前的 IP，返回它报出来的完整信息。
//
// 实测（D0）：这台摄像头不主动广播，只在收到 REQ_DEVINFO 之后才回。
// 所以 probe 默认要开。
func Tuya(ctx context.Context, devID string, ports []int, probe bool,
	targets []*net.UDPAddr, myIP net.IP) (TuyaInfo, net.IP, error) {

	var empty TuyaInfo
	if devID == "" {
		return empty, nil, errors.New("discover: 需要 devId")
	}
	if len(ports) == 0 {
		ports = TuyaPorts
	}

	found := make(chan struct {
		info TuyaInfo
		ip   net.IP
	}, 1)

	var opened atomic.Int32
	for _, port := range ports {
		pc, err := listenReuse(ctx, port)
		if err != nil {
			continue
		}
		defer pc.Close()
		opened.Add(1)
		go func(pc net.PacketConn) {
			buf := make([]byte, 4096)
			for {
				pc.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
				n, from, err := pc.ReadFrom(buf)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					continue
				}
				info, err := DecodeTuyaBroadcast(buf[:n])
				if err != nil {
					continue
				}
				// 自己（或别的 App）发的探测请求会绕回来，不是设备
				if info.From == "app" || info.GwID != devID {
					continue
				}
				ip := fromIP(from)
				// JSON 里的 ip 比报文来源地址可靠：来源地址可能经过 NAT 或网桥
				if p := net.ParseIP(info.IP); p != nil && p.To4() != nil {
					ip = p.To4()
				}
				select {
				case found <- struct {
					info TuyaInfo
					ip   net.IP
				}{info, ip}:
				default:
				}
				return
			}
		}(pc)
	}

	if opened.Load() == 0 {
		return empty, nil, errors.New("discover: 6666/6667/7000 都监听不了")
	}

	if probe && len(targets) > 0 {
		go func() {
			t := time.NewTicker(TuyaProbeInterval)
			defer t.Stop()
			for {
				if pkt, err := TuyaProbe(myIP); err == nil {
					for _, tgt := range targets {
						pc, err := net.ListenUDP("udp4", nil)
						if err != nil {
							continue
						}
						pc.WriteToUDP(pkt, tgt)
						pc.Close()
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

	select {
	case r := <-found:
		return r.info, r.ip, nil
	case <-ctx.Done():
		return empty, nil, ctx.Err()
	}
}

func fromIP(a net.Addr) net.IP {
	if u, ok := a.(*net.UDPAddr); ok {
		return u.IP
	}
	if h, _, err := net.SplitHostPort(a.String()); err == nil {
		return net.ParseIP(h)
	}
	return nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
