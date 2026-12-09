// Package record 把帧序列写成文件、再从文件读回来，用于排障和回放测试。
//
// 文件格式（全部小端）：
//
//	魔数 "HMFR"  4 字节
//	版本 1       1 字节
//	每帧记录：
//	  kind     1 字节
//	  codec    1 字节
//	  key      1 字节
//	  frameNo  4 字节
//	  devTS    4 字节
//	  wallNano 8 字节（到达时间，回放时用）
//	  dataLen  4 字节
//	  data     dataLen 字节
package record

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"time"

	"github.com/lvxudong/cam-grabber/internal/media"
)

const (
	magic   = "HMFR"
	version = 1
	recHdr  = 23 // kind+codec+key+frameNo+devTS+wallNano+dataLen
)

// ErrBadMagic 表示文件不是这个格式。
var ErrBadMagic = errors.New("record: bad magic")

// Writer 写帧序列。
type Writer struct {
	w   *bufio.Writer
	buf [recHdr]byte
}

// NewWriter 在 w 上新建一个写入器。
func NewWriter(w io.Writer) (*Writer, error) {
	bw := bufio.NewWriter(w)
	if _, err := bw.WriteString(magic); err != nil {
		return nil, err
	}
	if err := bw.WriteByte(version); err != nil {
		return nil, err
	}
	return &Writer{w: bw}, nil
}

// Write 追加一帧。now 是该帧的到达时间。
func (w *Writer) Write(fr media.Frame, now time.Time) error {
	w.buf[0] = byte(fr.Kind)
	w.buf[1] = byte(fr.Codec)
	if fr.Key {
		w.buf[2] = 1
	} else {
		w.buf[2] = 0
	}
	binary.LittleEndian.PutUint32(w.buf[3:], fr.FrameNo)
	binary.LittleEndian.PutUint32(w.buf[7:], fr.DevTS)
	binary.LittleEndian.PutUint64(w.buf[11:], uint64(now.UnixNano()))
	binary.LittleEndian.PutUint32(w.buf[19:], uint32(len(fr.Data)))

	if _, err := w.w.Write(w.buf[:]); err != nil {
		return err
	}
	_, err := w.w.Write(fr.Data)
	return err
}

// Flush 把缓冲刷到底层。
func (w *Writer) Flush() error { return w.w.Flush() }

// Reader 读帧序列。
type Reader struct {
	r *bufio.Reader
}

// Open 从一个流打开录制内容。
func Open(r io.Reader) (*Reader, error) {
	br := bufio.NewReader(r)
	var hdr [5]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return nil, err
	}
	if string(hdr[:4]) != magic {
		return nil, ErrBadMagic
	}
	return &Reader{r: br}, nil
}

// Next 读下一帧及其到达时间。
// 正常读到结尾返回 io.EOF，文件被截断返回 io.ErrUnexpectedEOF。
func (r *Reader) Next() (media.Frame, time.Time, error) {
	var hdr [recHdr]byte
	if _, err := io.ReadFull(r.r, hdr[:]); err != nil {
		return media.Frame{}, time.Time{}, err
	}
	fr := media.Frame{
		Kind:    media.Kind(hdr[0]),
		Codec:   media.Codec(hdr[1]),
		Key:     hdr[2] != 0,
		FrameNo: binary.LittleEndian.Uint32(hdr[3:]),
		DevTS:   binary.LittleEndian.Uint32(hdr[7:]),
	}
	wall := time.Unix(0, int64(binary.LittleEndian.Uint64(hdr[11:])))
	n := binary.LittleEndian.Uint32(hdr[19:])
	if n > 32<<20 {
		return media.Frame{}, time.Time{}, io.ErrUnexpectedEOF
	}
	fr.Data = make([]byte, n)
	if _, err := io.ReadFull(r.r, fr.Data); err != nil {
		// 头部读全了但载荷不够，说明文件写到一半断了（或者被截断）。
		// 这种情况要报 ErrUnexpectedEOF，不能和「正常读完」混为一谈。
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return media.Frame{}, time.Time{}, err
	}
	return fr, wall, nil
}
