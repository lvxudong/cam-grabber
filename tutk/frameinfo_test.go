package tutk

import (
	"bytes"
	"encoding/binary"
	"github.com/lvxudong/haima-grabber/internal/media"
	"net"
	"testing"
)

// 构造一条媒体消息：cmd 头 + 视频数据 + 24 字节帧尾。
// 帧尾格式取自真实抓包：codec(1) flags(1) cam(1) online(1) 4字节保留
// 4字节时间戳 4字节保留 4字节保留。
func buildMediaCmd(seq uint16, last bool, video []byte, frameNo uint32) []byte {
	return buildMediaCmdKey(seq, last, video, frameNo, false)
}

// buildMediaCmdKey 同上，但可以指定帧尾的关键帧标志。
func buildMediaCmdKey(seq uint16, last bool, video []byte, frameNo uint32, key bool) []byte {
	// cmd[0]=0x01 cmd[1]=flags；flags 的最高位为 0 表示没有扩展头
	// 帧尾长度按真实抓包写死 24，不用 frameInfoLen：
	// 否则构造端和切割端共用同一个常量，改了常量测试也不会失败。
	const realTail = 24
	cmd := make([]byte, 8+20+len(video)+realTail)

	cmd[0] = 0x01
	// 第 3 位为 0 表示没有扩展头（handleChunk 据此选 cmd[8:]）；
	// 第 0 位是「帧的最后一个分片」。
	cmd[1] = 0x00
	if last {
		cmd[1] = 0x01
	}

	cmd2 := cmd[8:]
	binary.LittleEndian.PutUint16(cmd2[0:], 0x0001) // 帧内分片计数
	binary.LittleEndian.PutUint16(cmd2[2:], seq)    // 分片序号
	if last {
		binary.LittleEndian.PutUint16(cmd2[4:], 1) // 分片总数：单分片帧
	}

	copy(cmd2[20:], video)

	// cmd2[6:8] 是帧尾长度，cmd2[16:20] 是帧号
	binary.LittleEndian.PutUint16(cmd2[6:], realTail)
	binary.LittleEndian.PutUint32(cmd2[16:], frameNo)

	// 帧尾
	tail := cmd2[20+len(video):]
	tail[0] = CodecH265
	tail[1] = 0
	if key {
		tail[2] = 1
	}
	tail[3] = 0
	binary.LittleEndian.PutUint32(tail[8:], 0x12345678) // 时间戳
	binary.LittleEndian.PutUint16(tail[16:], 1)
	return cmd
}

// 关键回归测试：帧尾必须被完整切掉，视频数据一个字节都不能少。
// 之前用 32 字节切，每帧少了 8 字节，软解能忍、硬解直接失败。
func TestFrameTailCutExactly(t *testing.T) {
	video := make([]byte, 1000)
	for i := range video {
		video[i] = byte(i % 251)
	}

	// 用 net.Pipe 当会话连接，handleChunk 会回 ACK 包
	srv, cli := net.Pipe()
	defer cli.Close()
	go func() {
		buf := make([]byte, 64)
		for {
			if _, err := cli.Read(buf); err != nil {
				return
			}
		}
	}()
	s := NewSession25(srv, make([]byte, 8))
	s.frames = make(chan RawFrame, 4)

	cmd := buildMediaCmd(1, true, video, 1)
	if got := s.handleChunk(cmd, false); got != msgMediaFrame {
		t.Fatalf("期望 msgMediaFrame，得到 %d", got)
	}

	pkt := <-s.frames
	if len(pkt.Tail) != frameInfoLen {
		t.Fatalf("帧尾应为 %d 字节，得到 %d", frameInfoLen, len(pkt.Tail))
	}
	if !bytes.Equal(pkt.Data, video) {
		t.Fatalf("视频数据被改动：期望 %d 字节，得到 %d，首字节 0x%02x",
			len(video), len(pkt.Data), pkt.Data[0])
	}
}

// 帧尾的编码类型字节要能被识别。
func TestKnownCodec(t *testing.T) {
	for _, b := range []byte{CodecH264, CodecH265, 0x86, 0x8A} {
		if !knownCodec(b) {
			t.Fatalf("0x%02x 应被识别为合法编码类型", b)
		}
	}
	for _, b := range []byte{0x00, 0x12, 0x55, 0xD5} {
		if knownCodec(b) {
			t.Fatalf("0x%02x 不应被识别", b)
		}
	}
}

// 组装出来的 Frame 必须带上帧号、关键帧标志和音频标记，
// 消费端才能判断连续性。
func TestFrameCarriesMetadata(t *testing.T) {
	s, cli := newTestSession(t)
	defer cli.Close()

	key := buildMediaCmdKey(1, true, make([]byte, 1000), 42, true)
	key[0] = 0x05
	s.handleChunk(key, false)

	f := <-s.frames
	if f.FrameNo != 42 {
		t.Fatalf("帧号应为 42，得到 %d", f.FrameNo)
	}
	mf, err := f.ToFrame()
	if err != nil {
		t.Fatalf("ToFrame: %v", err)
	}
	if !mf.Key {
		t.Fatal("应标记为关键帧")
	}
	if mf.Kind != media.Video {
		t.Fatalf("应为视频，得到 %v", mf.Kind)
	}
	if len(f.Data) != 1000 {
		t.Fatalf("载荷应为 1000 字节，得到 %d", len(f.Data))
	}
}

// 音频帧要带上 Audio 标记，消费端才不会把音频帧号算进视频连续性。
func TestAudioFrameFlagged(t *testing.T) {
	s, cli := newTestSession(t)
	defer cli.Close()

	a := buildMediaCmdKey(1, true, make([]byte, 800), 7, false)
	a[0] = 0x03
	// 帧尾的 codec 要写成音频编码，ToFrame 才会识别成音频
	a[len(a)-24] = CodecPCMA
	s.handleChunk(a, false)

	f := <-s.frames
	mf, err := f.ToFrame()
	if err != nil {
		t.Fatalf("ToFrame: %v", err)
	}
	if mf.Kind != media.Audio {
		t.Fatalf("应为音频，得到 %v", mf.Kind)
	}
	if f.FrameNo != 7 {
		t.Fatalf("帧号应为 7，得到 %d", f.FrameNo)
	}
}

// 接收队列满时挤掉最旧的帧，被挤掉的那帧不会出现在队列里——
// 这正是消费端必须按帧号判断连续性的原因。
func TestQueueOverflowVisibleByFrameNo(t *testing.T) {
	s, cli := newTestSession(t)
	defer cli.Close()
	// 缩小队列以便制造溢出
	s.frames = make(chan RawFrame, 2)

	for i := uint32(1); i <= 4; i++ {
		cmd := buildMediaCmdKey(1, true, make([]byte, 500), i, false)
		cmd[0] = 0x07
		s.handleChunk(cmd, false)
	}

	if len(s.frames) != 2 {
		t.Fatalf("队列应只剩 2 帧，实际 %d", len(s.frames))
	}
	first := <-s.frames
	second := <-s.frames
	// 剩下的是最后两帧，帧号 3 和 4
	if first.FrameNo != 3 || second.FrameNo != 4 {
		t.Fatalf("应剩下帧号 3、4，实际 %d、%d", first.FrameNo, second.FrameNo)
	}
	// 消费端从 1 收到 3 就能发现中间少了 2
	if d := int32(first.FrameNo - 1); d != 2 {
		t.Fatalf("消费端应算出跳了 2，实际 %d", d)
	}
}

// newTestSession 造一个带假连接的 Session25。
func newTestSession(t *testing.T) (*Session25, net.Conn) {
	t.Helper()
	srv, cli := net.Pipe()
	go func() {
		buf := make([]byte, 64)
		for {
			if _, err := cli.Read(buf); err != nil {
				return
			}
		}
	}()
	s := NewSession25(srv, make([]byte, 8))
	s.frames = make(chan RawFrame, 8)
	return s, cli
}
