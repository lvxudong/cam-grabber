// tutkprobe 探测 haima 摄像头是否支持标准的码流控制命令。
//
// 按 TUTK AVIOCTRLDEFs.h：
//
//	0x0322 GETSTREAMCTRL  → 0x0323，应答 channel u32 + quality u8
//	0x0320 SETSTREAMCTRL  → 0x0321，应答 result int，0 成功
//	0x0328 GETSUPPORTSTREAM → 0x0329，应答 number u32 + 若干路描述
//	0x0330 DEVINFO        → 0x0331
//
// 请求载荷统一是 channel u32 + 4 字节保留，共 8 字节。
//
// 用法：
//
//	tutkprobe --query              只查询，不改任何设置
//	tutkprobe --quality 2,3,4,5    逐档试，最后恢复原值
package main

import (
	"encoding/binary"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/lvxudong/cam-grabber/tutk"
)

const (
	cmdSetStreamCtrl    = 0x0320
	cmdSetStreamCtrlAck = 0x0321
	cmdGetStreamCtrl    = 0x0322
	cmdGetStreamCtrlAck = 0x0323
	cmdGetSupportStream = 0x0328
	cmdSupportStreamAck = 0x0329
	cmdDevInfo          = 0x0330
	cmdDevInfoAck       = 0x0331

	// 生产代码验证过的 START 序列（camera.DefaultStart）
	cmdStart = 0x00FF
	cmdMid   = 0x01FF
	cmdAudio = 0x0300
)

// iocPayload 构造 channel u32 + 4 字节保留的 8 字节载荷。
func iocPayload(channel uint32) []byte {
	b := make([]byte, 8)
	binary.LittleEndian.PutUint32(b[0:], channel)
	return b
}

type reply struct {
	typ  uint32
	data []byte
}

// reader 持续读 IOCTRL 应答，按命令号分发。
type reader struct {
	mu      sync.Mutex
	replies map[uint32][]byte
}

func newReader(c *tutk.Conn) *reader {
	r := &reader{replies: map[uint32][]byte{}}
	go func() {
		for {
			typ, data, err := c.ReadCommand()
			if err != nil {
				return
			}
			r.mu.Lock()
			r.replies[typ] = data
			r.mu.Unlock()
		}
	}()
	return r
}

func (r *reader) take(typ uint32) ([]byte, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.replies[typ]
	return d, ok
}

func (r *reader) clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replies = map[uint32][]byte{}
}

// ask 发一条查询命令并等应答。
func ask(c *tutk.Conn, r *reader, cmd, ack uint32, payload []byte, wait time.Duration) []byte {
	r.clear()
	if err := c.SendCommand(cmd, payload); err != nil {
		fmt.Printf("    发送 0x%04X 失败: %v\n", cmd, err)
		return nil
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if d, ok := r.take(ack); ok {
			return d
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil
}

// dumpFrame 拿最近一个关键帧，用 ffmpeg 解出分辨率。
func dumpFrame(frames chan []byte) string {
	var out []byte
	deadline := time.After(15 * time.Second)
	for out == nil {
		select {
		case out = <-frames:
		case <-deadline:
			return "没等到关键帧"
		}
	}
	// 补起始码
	if len(out) < 4 || out[0] != 0 || out[1] != 0 {
		out = append([]byte{0, 0, 0, 1}, out...)
	}
	path := "/tmp/tutkprobe_frame.h265"
	if err := os.WriteFile(path, out, 0o600); err != nil {
		return "写文件失败: " + err.Error()
	}
	cmd := exec.Command("/opt/homebrew/bin/ffmpeg", "-hide_banner", "-i", path)
	raw, _ := cmd.CombinedOutput()
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, "Video: hevc") {
			for _, tok := range strings.Fields(line) {
				tok = strings.Trim(tok, ",")
				if i := strings.Index(tok, "x"); i > 0 {
					l, rr := tok[:i], tok[i+1:]
					okL := l != "" && rr != ""
					for _, ch := range l + rr {
						if ch < '0' || ch > '9' {
							okL = false
							break
						}
					}
					if okL {
						return tok
					}
				}
			}
		}
	}
	return "解析失败"
}

func main() {
	host := flag.String("host", "10.175.0.96", "摄像头 IP")
	user := flag.String("user", "admin", "TUTK 账号")
	queryOnly := flag.Bool("query", false, "只查询，不改设置")
	baseline := flag.Duration("baseline", 0, "先空闲这么久再发命令，用来对比报文类型")
	qualityList := flag.String("quality", "", "要试的 quality 档位，逗号分隔")
	flag.Parse()

	c, err := tutk.Dial(*host, os.Getenv("HAIMA_UID"), *user, os.Getenv("HAIMA_PASS"))
	if err != nil {
		fmt.Println("连接失败:", err)
		os.Exit(1)
	}
	defer c.Close()

	r := newReader(c)

	// 先发 START 序列，否则摄像头不出流、也可能不理会控制命令
	c.SendCommand(cmdStart, make([]byte, 8))
	c.SendCommand(cmdMid, make([]byte, 8))
	c.SendCommand(cmdAudio, make([]byte, 8))
	time.Sleep(2 * time.Second)

	// 一个读帧协程持续消费，把关键帧丢给 dumpFrame
	frames := make(chan []byte, 8)
	stopFrames := make(chan struct{})
	go func() {
		for {
			f, err := c.ReadFrame()
			if err != nil {
				return
			}
			if f.Key && len(f.Data) > 100 {
				select {
				case frames <- f.Data:
				default:
				}
			}
			select {
			case <-stopFrames:
				return
			default:
			}
		}
	}()

	if *baseline > 0 {
		fmt.Printf("== 空闲 %v，观察基线报文 ==\n", *baseline)
		time.Sleep(*baseline)
	}

	fmt.Println("== 1. 设备信息 (0x0330) ==")
	if d := ask(c, r, cmdDevInfo, cmdDevInfoAck, iocPayload(0), 2*time.Second); d != nil {
		fmt.Printf("   应答 %d 字节: %s\n", len(d), hex.EncodeToString(d))
		if len(d) > 64 {
			fmt.Printf("   可打印部分: %q\n", strings.Map(func(ch rune) rune {
				if ch >= 0x20 && ch < 0x7f {
					return ch
				}
				return '.'
			}, string(d)))
		}
	} else {
		fmt.Println("   无应答")
	}

	fmt.Println("== 2. 支持几路码流 (0x0328) ==")
	if d := ask(c, r, cmdGetSupportStream, cmdSupportStreamAck, iocPayload(0), 2*time.Second); d != nil {
		fmt.Printf("   应答 %d 字节: %s\n", len(d), hex.EncodeToString(d))
		if len(d) >= 4 {
			fmt.Printf("   路数 = %d\n", binary.LittleEndian.Uint32(d[0:4]))
		}
	} else {
		fmt.Println("   无应答")
	}

	fmt.Println("== 3. 当前码流设置 (0x0322) ==")
	var orig uint8 = 255
	cur := ask(c, r, cmdGetStreamCtrl, cmdGetStreamCtrlAck, iocPayload(0), 2*time.Second)
	if cur != nil {
		fmt.Printf("   应答 %d 字节: %s\n", len(cur), hex.EncodeToString(cur))
		if len(cur) >= 5 {
			orig = cur[4]
			fmt.Printf("   当前 quality = %d\n", orig)
		}
	} else {
		fmt.Println("   无应答")
	}

	fmt.Printf("   当前实际分辨率: %s\n", dumpFrame(frames))
	close(stopFrames)

	if *queryOnly {
		fmt.Println("\n--query 模式，不改设置")
		return
	}
	if *qualityList == "" {
		return
	}

	// 逐档试

	for _, s := range strings.Split(*qualityList, ",") {
		var q uint8
		fmt.Sscanf(strings.TrimSpace(s), "%d", &q)
		fmt.Printf("\n== 设 quality = %d (0x0320) ==\n", q)
		p := iocPayload(0)
		p[4] = q
		if d := ask(c, r, cmdSetStreamCtrl, cmdSetStreamCtrlAck, p, 2*time.Second); d != nil {
			fmt.Printf("   应答 %d 字节: %s\n", len(d), hex.EncodeToString(d))
			if len(d) >= 4 {
				fmt.Printf("   result = %d\n", int32(binary.LittleEndian.Uint32(d[0:4])))
			}
		} else {
			fmt.Println("   无应答")
		}
		time.Sleep(2 * time.Second)
		fmt.Printf("   分辨率: %s\n", dumpFrame(frames))
	}

	// 恢复原值
	if orig != 255 {
		fmt.Printf("\n== 恢复 quality = %d ==\n", orig)
		p := iocPayload(0)
		p[4] = orig
		if d := ask(c, r, cmdSetStreamCtrl, cmdSetStreamCtrlAck, p, 2*time.Second); d != nil {
			fmt.Printf("   应答: %s\n", hex.EncodeToString(d))
		} else {
			fmt.Println("   无应答")
		}
		time.Sleep(2 * time.Second)
		fmt.Printf("   恢复后分辨率: %s\n", dumpFrame(frames))
	}
}
