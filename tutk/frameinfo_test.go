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
func buildMediaCmd(seq uint16, last bool, video []byte) []byte {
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
	binary.LittleEndian.PutUint16(cmd2[4:], 1)      // 首个分片
	binary.LittleEndian.PutUint16(cmd2[6:], 0)      // 最后一个分片

	copy(cmd2[20:], video)

	// 帧尾
	tail := cmd2[20+len(video):]
	tail[0] = CodecH265
	tail[1] = 0
	tail[2] = 1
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

	cmd := buildMediaCmd(1, true, video)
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
