// SPDX-License-Identifier: MIT
//
// TUTK P2P transport adapted from go2rtc (https://github.com/AlexxIT/go2rtc)
// Copyright (c) go2rtc contributors
// Licensed under the MIT License.

package tutk

import (
	"bytes"
	"encoding/binary"
	"log"
	"net"
	"sync/atomic"
	"time"
)

// frameInfoLen 是每帧末尾 FRAMEINFO 的字节数。
// 上游 go2rtc 的小米分支按 32 处理，但这款设备的实测结果是 24，
// 见 https://github.com/lvxudong/haima-grabber/issues/1
const frameInfoLen = 24

// NewSession25 creates a new Session25 (TUTK protocol version >= 25).
func NewSession25(conn net.Conn, sid []byte) *Session25 {
	return &Session25{
		Session16: NewSession16(conn, sid),
		rb:        NewReorderBuffer(64),
	}
}

// Session25 extends Session16 with fragmentation/reassembly and reorder buffer.
type Session25 struct {
	*Session16

	rb *ReorderBuffer

	seqSendCmd2 uint16
	seqSendCnt  uint16

	seqRecvPkt0 uint16
	seqRecvPkt1 uint16
	seqRecvCmd2 uint16

	lost atomic.Int64
	// badTail 记录帧尾校验失败的次数，非零说明 frameInfoLen 可能不对。
	badTail atomic.Int64
	// waitAudio 记录正在拼的这一帧是不是音频，丢了尾分片时按它归类。
	waitAudio bool
	// waitBusy 表示当前有一帧正在拼，还没收到尾分片。
	waitBusy bool

	// 视频帧号追踪，用于丢帧检测。
	lastVideoFrame uint32
	videoFrameSeen bool
	needKey        bool
}

const cmdHdrSize25 = 28

func (s *Session25) SendIOCtrl(ctrlType uint32, ctrlData []byte) []byte {
	size := msgHhrSize + cmdHdrSize25 + 4 + uint16(len(ctrlData))
	msg := s.Msg(size)

	cmd := msg[msgHhrSize:]
	copy(cmd, "\x00\x70\x0b\x00")
	binary.LittleEndian.PutUint16(cmd[4:], s.seqSendCmd1)
	s.seqSendCmd1++

	// 8  0070      command (second time)
	// 10 0300      seq
	// 12 0100      chunks count
	// 14 0000      chunk seq (starts from 0)
	// 16 5500      size
	// 18 0000      random msg id (always 0)
	// 20 03000000  seq (second time)
	// 24 00000000
	// 28 01010000  ctrlType
	cmd[9] = 0x70
	cmd[12] = 1
	binary.LittleEndian.PutUint16(cmd[16:], size-52)

	binary.LittleEndian.PutUint16(cmd[10:], s.seqSendCmd2)
	binary.LittleEndian.PutUint16(cmd[20:], s.seqSendCmd2)
	s.seqSendCmd2++

	data := cmd[28:]
	binary.LittleEndian.PutUint32(data, ctrlType)
	copy(data[4:], ctrlData)
	return msg
}

func (s *Session25) SendFrameData(frameInfo, frameData []byte) []byte {
	return nil
}

func (s *Session25) SessionRead(chID byte, cmd []byte) (res int) {
	if chID != 0 {
		return s.handleCh1(cmd)
	}

	switch cmd[0] {
	case 0x03, 0x05, 0x07:
		dumpf("RX ch=%02x fl=%02x len=%d raw=%x", cmd[0], cmd[1], len(cmd), cmd[:min(len(cmd), 36)])
		if shouldDrop() {
			dumpf("DROP ch=%02x", cmd[0])
			return
		}
		for i := 0; cmd != nil; i++ {
			res = s.handleChunk(cmd, i == 0)
			cmd = s.rb.Pop()
		}
		return

	case 0x00:
		_ = s.SessionWrite(0, s.msgAckCounters())
		s.seqRecvCmd2 = binary.LittleEndian.Uint16(cmd[2:])

		switch cmd[1] {
		case 0x10:
			return msgUnknown0010
		case 0x21:
			return msgClientStartAck2
		case 0x70:
			select {
			case s.rawCmd <- append([]byte{}, cmd[28:]...):
			default:
			}
			return msgCommand
		case 0x71:
			return msgCommandAck
		}

	case 0x09:
		seq := binary.LittleEndian.Uint16(cmd[12:])
		if s.seqSendCmd1 > seq {
			return msgCommandAck
		}
		return msgCounters

	case 0x0a:
		_ = s.SessionWrite(0, s.msgAck0A08(cmd))
		return msgUnknown0a08
	}

	return msgUnknown
}

// isAudioChunk 判断这条媒体消息是不是音频。
// cmd[0]: 0x03 音频，0x05 I 帧，0x07 P 帧。三者共用同一套重组逻辑，
// 所以丢帧计数必须区分，否则音频丢包会让视频进入 resync。
func isAudioChunk(cmd []byte) bool {
	return len(cmd) > 0 && cmd[0] == 0x03
}

func (s *Session25) handleChunk(cmd []byte, checkSeq bool) int {
	// 音频丢包不该让视频进入 resync。注意不能直接丢掉音频分片：
	// 它和视频共用 ACK 序列，跳过会让摄像头认为丢包。
	audio := isAudioChunk(cmd)

	var cmd2 []byte

	flags := cmd[1]
	if flags&0b1000 == 0 {
		cmd2 = cmd[8:]
	} else {
		cmd2 = cmd[16:]
	}

	seq := binary.LittleEndian.Uint16(cmd2[2:])
	dumpf("CH ch=%02x seq=%d chk=%v c2=%x", cmd[0], seq, checkSeq, cmd2[:20])

	if checkSeq {
		if s.rb.Check(seq) {
			s.rb.Next()
		} else {
			s.rb.Push(seq, cmd)
			return msgMediaReorder
		}
	}

	// Check if this is first chunk for frame.
	// Handle protocol bug "0x20 chunk seq for last chunk" and sometimes
	// "0x20 chunk seq for first chunk if only one chunk".
	if binary.LittleEndian.Uint16(cmd2[6:]) == 0 || binary.LittleEndian.Uint16(cmd2[4:]) == 1 {
		if s.waitBusy {
			dumpf("INCOMPLETE ch=%02x seq=%d", cmd[0], seq)
		}
		s.waitData = s.waitData[:0]
		s.waitCSeq = seq
		s.waitAudio = audio
		s.waitBusy = true
	} else if seq != s.waitCSeq {
		dumpf("SEQ-LOST ch=%02x seq=%d want=%d", cmd[0], seq, s.waitCSeq)
		return msgMediaLost
	}

	s.waitData = append(s.waitData, cmd2[20:]...)

	if flags&0b0001 == 0 {
		s.waitCSeq++
		return msgMediaChunk
	}

	s.seqRecvPkt1 = seq
	_ = s.SessionWrite(0, s.msgAckCounters())

	// 末分片的 cmd2[6:8] 就是这一帧的帧尾长度：视频 24、音频 16。
	// 上游注释里说的「末分片序号是 0x20」协议 bug 说的就是这个字段，
	// 别的设备帧尾是 32 字节。所以不能写死长度。
	tailLen := int(binary.LittleEndian.Uint16(cmd2[6:]))
	frameNo := binary.LittleEndian.Uint32(cmd2[16:])

	s.waitAudio = false
	s.waitBusy = false

	if tailLen <= 0 || tailLen > len(s.waitData) {
		dumpf("BADTAIL ch=%02x frame=%d tailLen=%d total=%d", cmd[0], frameNo, tailLen, len(s.waitData))
		s.waitData = s.waitData[:0]
		return msgMediaLost
	}

	n := len(s.waitData) - tailLen
	packetData := [2][]byte{bytes.Clone(s.waitData[n:]), bytes.Clone(s.waitData[:n])}
	dumpf("FR ch=%02x frame=%d n=%d tail=%x head=%x", cmd[0], frameNo, n, packetData[0], packetData[1][:min(n, 16)])

	if !audio && !knownCodec(packetData[0][0]) {
		s.badTail.Add(1)
		if s.badTail.Load() == 1 {
			log.Printf("帧尾首字节 0x%02x 不是已知编码类型，帧尾长度 %d 可能不对",
				packetData[0][0], tailLen)
		}
	}

	// 丢帧检测按视频帧号：cmd2[16:20] 在视频 I/P 帧之间连续递增，
	// 音频有自己独立的序列。跳号一定意味着丢了整帧——包括只有一个
	// 分片的 P 帧整帧丢失，那种情况以前完全查不到。
	// 跳号后丢掉后续帧，直到帧尾的 keyframe 标志出现。
	if !audio {
		if s.videoFrameSeen && frameNo != s.lastVideoFrame+1 {
			dumpf("GAP frame=%d last=%d", frameNo, s.lastVideoFrame)
			s.lost.Add(int64(frameNo - s.lastVideoFrame - 1))
			s.needKey = true
		}
		s.videoFrameSeen = true
		s.lastVideoFrame = frameNo

		// 帧尾第 2 字节的最低位是关键帧标志（IDR 是 50 00 01 00，P 是 50 00 00 00）
		if len(packetData[0]) > 2 && packetData[0][2]&0x01 != 0 {
			s.needKey = false
		}
		if s.needKey {
			dumpf("DROP-UNTIL-KEY frame=%d", frameNo)
			s.waitData = s.waitData[:0]
			return msgMediaLost
		}
	}

	select {
	case s.rawPkt <- packetData:
	default:
		// 队列满，丢最旧的一帧保最新的。被丢的那帧可能是音频，
		// 按它自己的帧尾首字节判断，别把音频的丢包算成视频的。
		dumpf("QDROP")
		select {
		case <-s.rawPkt:
		default:
		}
		select {
		case s.rawPkt <- packetData:
		default:
		}
	}
	return msgMediaFrame
}

// knownCodec 判断帧尾的编码类型字节是否合法。
// knownCodec 判断帧尾的编码类型字节是否是已知取值。
// 复用 codec.go 的判定，不在这里另写一份。
func knownCodec(b byte) bool {
	return IsVideoCodec(b) || IsAudioCodec(b)
}

func (s *Session25) msgAckCounters() []byte {
	msg := s.Msg(msgHhrSize + cmdHdrSize)

	cmd := msg[msgHhrSize:]
	copy(cmd, "\x09\x00\x0b\x00")

	binary.LittleEndian.PutUint16(cmd[4:], s.seqSendCmd1)
	s.seqSendCmd1++

	// seqRecvPkt0 stores previous value of seqRecvPkt1
	binary.LittleEndian.PutUint16(cmd[8:], s.seqRecvPkt0)
	s.seqRecvPkt0 = s.seqRecvPkt1
	binary.LittleEndian.PutUint16(cmd[10:], s.seqRecvPkt1)
	binary.LittleEndian.PutUint16(cmd[12:], s.seqRecvCmd2)

	binary.LittleEndian.PutUint16(cmd[18:], s.seqSendCnt)
	s.seqSendCnt++
	binary.LittleEndian.PutUint16(cmd[20:], uint16(time.Now().UnixMilli()))
	return msg
}

func (s *Session25) handleCh1(cmd []byte) int {
	switch cid := string(cmd[:2]); cid {
	case "\x00\x00": // client start
		return msgClientStart
	case "\x00\x07": // time sync without data
		_ = s.SessionWrite(1, s.msgAck0007(cmd))
		return msgUnknown0007
	case "\x00\x20": // client start2
		_ = s.SessionWrite(1, s.msgAck0020(cmd))
		return msgClientStart2
	case "\x09\x00":
		return msgUnknown0900
	case "\x0a\x08":
		return msgUnknown0a08
	}
	return msgUnknown
}

func (s *Session25) msgAck0020(msg28 []byte) []byte {
	const cmdDataSize = 36

	msg := s.Msg(msgHhrSize + cmdHdrSize25 + cmdDataSize)

	cmd := msg[msgHhrSize:]
	copy(cmd, "\x00\x21\x0b\x00")
	cmd[16] = cmdDataSize
	copy(cmd[20:], msg28[20:24]) // request id (random)

	data := cmd[cmdHdrSize25:]
	data[5] = 1
	data[7] = 1
	data[8] = 1
	data[12] = 4
	copy(data[16:], "\xfb\x07\x1f\x00")
	data[30] = 3
	data[32] = 1
	return msg
}

func (s *Session25) msgAck0A08(msg28 []byte) []byte {
	msg := s.Msg(msgHhrSize + 20)
	cmd := msg[msgHhrSize:]
	copy(cmd, "\x0b\x00\x0b\x00")
	copy(cmd[8:], msg28[8:10])
	return msg
}

// ReorderBuffer is used for UDP incoming data.
// Because the order of the packets may be mixed up.
type ReorderBuffer struct {
	buf  map[uint16][]byte
	seq  uint16
	size int
	// skipped 记录缓冲满时被跳过的包数，只做统计。
	// 这里分不清被跳过的包属于哪个通道，所以不能直接算成视频丢帧。
	skipped atomic.Int64
}

// NewReorderBuffer creates a new ReorderBuffer with the given max size.
func NewReorderBuffer(size int) *ReorderBuffer {
	return &ReorderBuffer{buf: make(map[uint16][]byte), size: size}
}

// Check returns true if this is the seq we are waiting for.
func (r *ReorderBuffer) Check(seq uint16) (ok bool) {
	return seq == r.seq
}

// Next increments the expected sequence number.
func (r *ReorderBuffer) Next() {
	r.seq++
}

// Available returns how many free slots are in the buffer.
func (r *ReorderBuffer) Available() int {
	return r.size - len(r.buf)
}

// Push adds a new item to the buffer.
func (r *ReorderBuffer) Push(seq uint16, data []byte) {
	if int16(seq-r.seq) <= 0 {
		return
	}
	if _, ok := r.buf[seq]; ok {
		return
	}
	r.buf[seq] = bytes.Clone(data)
}

// Pop returns the next item in sequence. If the item is missing and the buffer
// is full, the missing item is skipped (dropped).
func (r *ReorderBuffer) Pop() []byte {
	for {
		if data := r.buf[r.seq]; data != nil {
			delete(r.buf, r.seq)
			r.Next()
			return data
		}
		if r.Available() > 0 {
			return nil
		}
		dumpf("SKIP seq=%d", r.seq)
		r.skipped.Add(1)
		r.Next() // drop item
	}
}
