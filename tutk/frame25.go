package tutk

import (
	"encoding/binary"
	"errors"
	"io"

	"github.com/lvxudong/cam-grabber/internal/media"
)

// RawFrame 是会话层重组完的一帧：载荷和帧尾分开，帧尾还没解析。
//
// 会话层不解释帧尾内容，只负责重组和切分。解析在 ParseTail 里做，
// 丢帧判断在消费端做——丢帧可能发生在接收队列，那里只有帧号能看出来。
type RawFrame struct {
	Channel byte
	FrameNo uint32
	Tail    []byte // FRAMEINFO，视频 24 字节、音频 16 字节
	Data    []byte // Annex-B 访问单元（视频）或 A-law 载荷（音频）
}

// ErrBadTail 表示帧尾长度或内容不对。
var ErrBadTail = errors.New("tutk: bad frame tail")

// validTailLen 只接受已知的帧尾长度。
// 别的型号可能是 32 字节，这里放宽到 16/24/32。
func validTailLen(n int) bool {
	switch n {
	case 16, 24, 32:
		return true
	}
	return false
}

// TailInfo 是解析出来的帧尾字段。
type TailInfo struct {
	Codec byte
	Flags byte
	TS    uint32 // 设备毫秒时间戳
}

// ParseTail 解析 FRAMEINFO。
func ParseTail(t []byte) (TailInfo, error) {
	if len(t) < 16 {
		return TailInfo{}, ErrBadTail
	}
	return TailInfo{
		Codec: t[0],
		Flags: t[2],
		TS:    binary.LittleEndian.Uint32(t[12:16]),
	}, nil
}

// ToFrame 把 RawFrame 解析成 media.Frame。
func (rf RawFrame) ToFrame() (media.Frame, error) {
	ti, err := ParseTail(rf.Tail)
	if err != nil {
		return media.Frame{}, err
	}

	var kind media.Kind
	switch {
	case IsVideoCodec(ti.Codec):
		kind = media.Video
	case IsAudioCodec(ti.Codec):
		kind = media.Audio
	default:
		return media.Frame{}, ErrBadTail
	}

	return media.Frame{
		Kind:    kind,
		Codec:   media.Codec(ti.Codec),
		Key:     kind == media.Video && ti.Flags&0x01 != 0,
		FrameNo: rf.FrameNo,
		DevTS:   ti.TS,
		Data:    rf.Data,
	}, nil
}

// RecvFrame 从会话的帧队列读一帧。
func (s *Session25) RecvFrame() (RawFrame, error) {
	rf, ok := <-s.frames
	if !ok {
		return RawFrame{}, io.EOF
	}
	return rf, nil
}

// Close 关闭帧队列，让阻塞在 RecvFrame 的协程返回。
func (s *Session25) Close() error {
	if !s.closedFrames.Swap(true) {
		close(s.frames)
	}
	return s.Session16.Close()
}

// ReadFrame 从摄像头读一帧已经解析好的媒体帧。
//
// 帧尾解析失败只记账并读下一帧，不中断会话——单帧异常不该把整条流打断。
func (c *Conn) ReadFrame() (media.Frame, error) {
	s, ok := c.session.(*Session25)
	if !ok {
		return media.Frame{}, errors.New("tutk: ReadFrame 只支持 protocol >= 25")
	}
	for {
		rf, err := s.RecvFrame()
		if err != nil {
			return media.Frame{}, err
		}
		fr, err := rf.ToFrame()
		if err != nil {
			s.badTail.Add(1)
			continue
		}
		return fr, nil
	}
}
