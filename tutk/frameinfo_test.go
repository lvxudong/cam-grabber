package tutk

import (
	"bytes"
	"encoding/binary"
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
	s.rawPkt = make(chan [2][]byte, 4)

	cmd := buildMediaCmd(1, true, video, 1)
	if got := s.handleChunk(cmd, false); got != msgMediaFrame {
		t.Fatalf("期望 msgMediaFrame，得到 %d", got)
	}

	pkt := <-s.rawPkt
	if len(pkt[0]) != frameInfoLen {
		t.Fatalf("帧尾应为 %d 字节，得到 %d", frameInfoLen, len(pkt[0]))
	}
	if !bytes.Equal(pkt[1], video) {
		t.Fatalf("视频数据被改动：期望 %d 字节，得到 %d，首字节 0x%02x",
			len(video), len(pkt[1]), pkt[1][0])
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

// 音频帧号跳号不该影响视频（音频有独立序列）。
func TestAudioGapNotCounted(t *testing.T) {
	s, cli := newTestSession(t)
	defer cli.Close()

	before := s.lost.Load()
	// 音频帧号从 1 跳到 100，跳了 98 帧
	a := buildMediaCmd(1, true, make([]byte, 800), 1)
	a[0] = 0x03
	s.handleChunk(a, false)
	a2 := buildMediaCmd(2, true, make([]byte, 800), 100)
	a2[0] = 0x03
	s.handleChunk(a2, false)

	if got := s.lost.Load(); got != before {
		t.Fatalf("音频跳号不应计入视频丢帧，%d -> %d", before, got)
	}
}

// 视频帧号跳号必须计入，并且丢到下一个关键帧。
func TestVideoGapCounted(t *testing.T) {
	s, cli := newTestSession(t)
	defer cli.Close()

	// 帧 1 是关键帧
	v1 := buildMediaCmdKey(1, true, make([]byte, 1000), 1, true)
	v1[0] = 0x05
	s.handleChunk(v1, false)
	if s.needKey {
		t.Fatal("关键帧不应进入 resync")
	}

	// 帧 5 跳过了 2、3、4
	v5 := buildMediaCmd(2, true, make([]byte, 1000), 5)
	v5[0] = 0x07
	s.handleChunk(v5, false)

	if got := s.lost.Load(); got != 3 {
		t.Fatalf("应计入 3 个丢帧，实际 %d", got)
	}
	if !s.needKey {
		t.Fatal("跳号后应进入 resync")
	}
	if len(s.rawPkt) != 1 {
		t.Fatalf("resync 期间不应再投递帧，队列长度 %d", len(s.rawPkt))
	}
}

// 关键帧到达后 resync 应该结束。
func TestResyncEndsOnKeyframe(t *testing.T) {
	s, cli := newTestSession(t)
	defer cli.Close()

	v1 := buildMediaCmdKey(1, true, make([]byte, 1000), 1, true)
	v1[0] = 0x05
	s.handleChunk(v1, false)

	v9 := buildMediaCmd(2, true, make([]byte, 1000), 9) // 跳号
	v9[0] = 0x07
	s.handleChunk(v9, false)
	if !s.needKey {
		t.Fatal("应进入 resync")
	}

	// 中间再来几个 P 帧，仍处于 resync
	v10 := buildMediaCmd(3, true, make([]byte, 1000), 10)
	v10[0] = 0x07
	s.handleChunk(v10, false)
	if !s.needKey {
		t.Fatal("关键帧未到，应仍在 resync")
	}

	// 关键帧（帧尾第 2 字节最低位为 1）结束 resync
	v11 := buildMediaCmdKey(4, true, make([]byte, 1000), 11, true)
	v11[0] = 0x05
	s.handleChunk(v11, false)
	if s.needKey {
		t.Fatal("关键帧到达后应退出 resync")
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
	s.rawPkt = make(chan [2][]byte, 8)
	return s, cli
}
