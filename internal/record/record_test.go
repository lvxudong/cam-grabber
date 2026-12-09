package record

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lvxudong/haima-grabber/internal/media"
)

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cap.hmfr")
	want := []media.Frame{
		{Kind: media.Video, Codec: 0x50, Key: true, FrameNo: 1, DevTS: 0x5631f857, Data: []byte{0, 0, 0, 1, 0x40, 0x01}},
		{Kind: media.Video, Codec: 0x50, Key: false, FrameNo: 2, DevTS: 0x5631f8b0, Data: []byte{0, 0, 0, 1, 0x02, 0x01}},
		{Kind: media.Audio, Codec: 0x8a, Key: false, FrameNo: 1, DevTS: 0x5631f857, Data: bytes.Repeat([]byte{0xd5}, 800)},
	}

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWriter(f)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(0, 1700000000000000000)
	for _, fr := range want {
		if err := w.Write(fr, now); err != nil {
			t.Fatal(err)
		}
		now = now.Add(40 * time.Millisecond)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}

	rf, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Open(rf)
	if err != nil {
		t.Fatal(err)
	}
	for i, exp := range want {
		got, _, err := r.Next()
		if err != nil {
			t.Fatalf("第 %d 帧读取失败: %v", i, err)
		}
		if got.Kind != exp.Kind || got.Codec != exp.Codec || got.Key != exp.Key ||
			got.FrameNo != exp.FrameNo || got.DevTS != exp.DevTS || !bytes.Equal(got.Data, exp.Data) {
			t.Fatalf("第 %d 帧不一致:\n got %+v\nwant %+v", i, got, exp)
		}
	}
	if _, _, err := r.Next(); err != io.EOF {
		t.Fatalf("读完应返回 io.EOF，得到 %v", err)
	}
}

func TestTruncated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cap.hmfr")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWriter(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write(media.Frame{Kind: media.Video, Data: bytes.Repeat([]byte{1}, 100)}, time.Now()); err != nil {
		t.Fatal(err)
	}
	w.Flush()

	// 砍掉尾部，模拟写到一半断电
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw[:len(raw)-20], 0o644); err != nil {
		t.Fatal(err)
	}

	rf, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Open(rf)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Next(); err != io.ErrUnexpectedEOF {
		t.Fatalf("截断文件应返回 io.ErrUnexpectedEOF，得到 %v", err)
	}
}

func TestBadMagic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.bin")
	if err := os.WriteFile(path, []byte("NOPE\x01"), 0o644); err != nil {
		t.Fatal(err)
	}
	rf, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(rf); err != ErrBadMagic {
		t.Fatalf("应返回 ErrBadMagic，得到 %v", err)
	}
}
