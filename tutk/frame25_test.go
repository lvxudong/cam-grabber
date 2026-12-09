package tutk

import (
	"bytes"
	"testing"

	"github.com/lvxudong/cam-grabber/internal/media"
)

// 真实抓包里的音频帧尾（16 字节）：
//
//	codec=0x8a(A-law) flags=0x0e ts=0x5631f857
var realAudioTail = []byte{
	0x8a, 0x00, 0x0e, 0x00, 0x02, 0x00, 0x00, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x57, 0xf8, 0x31, 0x56,
}

// 真实抓包里的 IDR 帧尾（24 字节）：codec=0x50 flags 最低位为 1
var realIDRTail = []byte{
	0x50, 0x00, 0x01, 0x00, 0x03, 0x00, 0x01, 0x00,
	0x00, 0x00, 0x00, 0x00, 0x66, 0x8b, 0x2d, 0x56,
	0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
}

// 真实抓包里的 P 帧帧尾（24 字节）：flags 最低位为 0
var realPTail = []byte{
	0x50, 0x00, 0x00, 0x00, 0x03, 0x00, 0x01, 0x00,
	0x00, 0x00, 0x00, 0x00, 0xb1, 0x8b, 0x2d, 0x56,
	0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
}

// buildChunk 拼一条完整的媒体分片：cmd 头 + 载荷 + 帧尾。
// channel 是 cmd[0]（0x03 音频、0x05 I 帧、0x07 P 帧）。
func buildChunk(channel byte, frameNo uint32, data, tail []byte) []byte {
	cmd := make([]byte, 8+20+len(data)+len(tail))
	cmd[0] = channel
	cmd[1] = 0x01 // 最后一个分片，无扩展头

	cmd2 := cmd[8:]
	cmd2[0] = channel
	binaryPut16(cmd2[2:], 1)                 // 分片序号
	binaryPut16(cmd2[4:], 1)                 // 分片总数：单分片帧
	binaryPut16(cmd2[6:], uint16(len(tail))) // 帧尾长度
	binaryPut32(cmd2[16:], frameNo)

	copy(cmd2[20:], data)
	copy(cmd2[20+len(data):], tail)
	return cmd
}

func binaryPut16(b []byte, v uint16) {
	b[0], b[1] = byte(v), byte(v>>8)
}

func binaryPut32(b []byte, v uint32) {
	b[0], b[1], b[2], b[3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
}

// 真实音频分片：应解析成 Audio、codec 0x8a、800 字节、帧号 1、DevTS 0x5631f857。
func TestRealAudioChunk(t *testing.T) {
	s, cli := newTestSession(t)
	defer cli.Close()

	data := bytes.Repeat([]byte{0xd5}, 800)
	if got := s.handleChunk(buildChunk(0x03, 1, data, realAudioTail), false); got != msgMediaFrame {
		t.Fatalf("期望 msgMediaFrame，得到 %d", got)
	}
	rf := <-s.frames
	if rf.Channel != 0x03 {
		t.Fatalf("通道应为 0x03，得到 0x%02x", rf.Channel)
	}
	if len(rf.Tail) != 16 {
		t.Fatalf("音频帧尾应为 16 字节，得到 %d", len(rf.Tail))
	}

	f, err := rf.ToFrame()
	if err != nil {
		t.Fatalf("ToFrame: %v", err)
	}
	if f.Kind != media.Audio {
		t.Fatalf("应为音频，得到 %v", f.Kind)
	}
	if f.Codec != media.Codec(CodecPCMA) {
		t.Fatalf("codec 应为 0x8a，得到 0x%02x", f.Codec)
	}
	if len(f.Data) != 800 {
		t.Fatalf("载荷应为 800 字节，得到 %d", len(f.Data))
	}
	if f.FrameNo != 1 {
		t.Fatalf("帧号应为 1，得到 %d", f.FrameNo)
	}
	if f.DevTS != 0x5631f857 {
		t.Fatalf("DevTS 应为 0x5631f857，得到 0x%08x", f.DevTS)
	}
}

// 真实 P 帧分片：Video、不是关键帧、数据和输入逐字节相同。
func TestRealVideoPChunk(t *testing.T) {
	s, cli := newTestSession(t)
	defer cli.Close()

	data := append([]byte{0, 0, 0, 1, 0x02, 0x01}, bytes.Repeat([]byte{0x42}, 500)...)
	s.handleChunk(buildChunk(0x07, 2, data, realPTail), false)

	rf := <-s.frames
	f, err := rf.ToFrame()
	if err != nil {
		t.Fatalf("ToFrame: %v", err)
	}
	if f.Kind != media.Video {
		t.Fatalf("应为视频，得到 %v", f.Kind)
	}
	if f.Key {
		t.Fatal("P 帧不应标记为关键帧")
	}
	if f.FrameNo != 2 {
		t.Fatalf("帧号应为 2，得到 %d", f.FrameNo)
	}
	if !bytes.Equal(f.Data, data) {
		t.Fatalf("载荷被改动：期望 %d 字节，得到 %d", len(data), len(f.Data))
	}
}

// 真实 IDR 帧尾的 flags 最低位应为 1。
func TestKeyFlag(t *testing.T) {
	ti, err := ParseTail(realIDRTail)
	if err != nil {
		t.Fatalf("ParseTail: %v", err)
	}
	if ti.Flags&0x01 == 0 {
		t.Fatalf("IDR 的 flags 最低位应为 1，得到 0x%02x", ti.Flags)
	}
	tiP, err := ParseTail(realPTail)
	if err != nil {
		t.Fatalf("ParseTail: %v", err)
	}
	if tiP.Flags&0x01 != 0 {
		t.Fatalf("P 帧的 flags 最低位应为 0，得到 0x%02x", tiP.Flags)
	}
}

// 帧尾长度不在 16/24/32 里要被拒绝并计数，不能当成正常帧。
func TestBadTailLenRejected(t *testing.T) {
	s, cli := newTestSession(t)
	defer cli.Close()

	cmd := buildChunk(0x07, 1, make([]byte, 100), realPTail)
	binaryPut16(cmd[8+6:], 0x0400) // 帧尾长度 1024，非法

	if got := s.handleChunk(cmd, false); got != msgMediaLost {
		t.Fatalf("期望 msgMediaLost，得到 %d", got)
	}
	if n := s.badTail.Load(); n != 1 {
		t.Fatalf("badTail 应为 1，得到 %d", n)
	}
	if len(s.frames) != 0 {
		t.Fatal("非法帧尾不应入队")
	}
}

// 队列满时丢最旧的一帧：容量 2 送 4 帧，剩下帧号 12、13，
// 消费端从 11 收到 12 就能发现跳号。
func TestQueueFullDropsOldest(t *testing.T) {
	s, cli := newTestSession(t)
	defer cli.Close()
	s.frames = make(chan RawFrame, 2)

	for i := uint32(11); i <= 14; i++ {
		ch := byte(0x05)
		if i > 11 {
			ch = 0x07
		}
		s.handleChunk(buildChunk(ch, i, make([]byte, 100), realPTail), false)
	}

	if len(s.frames) != 2 {
		t.Fatalf("队列应剩 2 帧，实际 %d", len(s.frames))
	}
	first := <-s.frames
	second := <-s.frames
	if first.FrameNo != 13 || second.FrameNo != 14 {
		t.Fatalf("应剩下帧号 13、14，实际 %d、%d", first.FrameNo, second.FrameNo)
	}
	if d := int32(first.FrameNo - 11); d != 2 {
		t.Fatalf("消费端应算出跳 2 帧，实际 %d", d)
	}
}
