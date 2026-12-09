package lan

// 按每条媒体消息输出一行的调试日志，只在设置 QBB_DUMP 时生效。
//
// 只记头部信息（NAL 类型、FU 分片标志、时间戳、帧率），不记画面数据。
// 用来回答 P1 的未知量：时间戳单位、AU 结构、音频格式。

import (
	"encoding/hex"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

var (
	mediaDumpOnce sync.Once
	mediaDumpW    *os.File
	mediaDumpMu   sync.Mutex
	mediaDumpSeq  atomic.Int64
)

func mediaDumpInit() {
	mediaDumpOnce.Do(func() {
		if p := os.Getenv("QBB_MEDIA_DUMP"); p != "" {
			if f, err := os.Create(p); err == nil {
				mediaDumpW = f
			}
		}
	})
}

// dumpVideo 输出一行视频消息。
//
//	pkt 是 RTP 载荷。类型 48 是 AP 聚合包，49 是 FU 分片，50 是 PACI。
//
//	到达时间用微秒，方便和帧尾里的设备时间戳对时间轴。
func dumpVideo(v *VideoFrame, msg []byte) {
	mediaDumpInit()
	if mediaDumpW == nil {
		return
	}
	line := describeVideo(v, msg)

	mediaDumpMu.Lock()
	fmt.Fprintf(mediaDumpW, "%d %s\n", time.Now().UnixMicro(), line)
	mediaDumpMu.Unlock()
}

func describeVideo(v *VideoFrame, msg []byte) string {
	var typ, fu, inner string
	typ, fu, inner = "-", "-", "-"
	if len(v.NAL) > 0 {
		t := (v.NAL[0] >> 1) & 0x3f
		typ = fmt.Sprintf("%d", t)
		// HEVC 的载荷头是 2 字节，FU 头在第 3 字节（NAL[2]）：
		// bit7 = S，bit6 = E，低 6 位是内层 NAL 类型。
		if t == 49 && len(v.NAL) > 2 {
			head := v.NAL[2]
			switch {
			case head&0x80 != 0 && head&0x40 != 0:
				fu = "SE"
			case head&0x80 != 0:
				fu = "S"
			case head&0x40 != 0:
				fu = "E"
			default:
				fu = "M"
			}
			inner = fmt.Sprintf("%d", v.NAL[2]&0x3f)
		}
	}
	return fmt.Sprintf("V hdr=%s sub=%s long=%d ts=%d w=%d h=%d fps=%d pt=%s fu=%s inner=%s len=%d",
		hexPrefix(msg, mediaHeaderLen), subHex(msg), b2i(v.LongForm), v.Timestamp, v.Width, v.Height, v.FPS, typ, fu, inner, len(v.NAL))
}

// dumpAudio 输出一行音频消息。
func dumpAudio(a *AudioFrame, msg []byte) {
	mediaDumpInit()
	if mediaDumpW == nil {
		return
	}
	head := a.Samples
	if len(head) > 8 {
		head = head[:8]
	}
	line := fmt.Sprintf("A sub=%s long=%d ts=%d codec=%d rate=%d ch=%d len=%d head=%s",
		subHex(msg), b2i(a.LongForm), a.Timestamp, a.Codec, a.SampleRate, a.Channels,
		len(a.Samples), hex.EncodeToString(head))

	mediaDumpMu.Lock()
	fmt.Fprintf(mediaDumpW, "%d %s\n", time.Now().UnixMicro(), line)
	mediaDumpMu.Unlock()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// hexPrefix 取前 n 字节的十六进制，调试用。
func hexPrefix(b []byte, n int) string {
	if len(b) < n {
		n = len(b)
	}
	return hex.EncodeToString(b[:n])
}

// subHex 取子头部分的十六进制。长格式 16 字节，短格式 8 字节，
// 按第三个字节猜不出来，所以两个都留：这里只取前 16 字节。
func subHex(msg []byte) string {
	if len(msg) <= mediaHeaderLen {
		return ""
	}
	return hexPrefix(msg[mediaHeaderLen:], subHeaderLen)
}
