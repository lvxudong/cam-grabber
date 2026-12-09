package record

import (
	"bytes"
	"github.com/lvxudong/cam-grabber/internal/media"
	"io"
	"testing"
	"time"
)

func TestReviewMissingFrameBody(t *testing.T) {
	var b bytes.Buffer
	w, err := NewWriter(&b)
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Write(media.Frame{Kind: media.Video, Data: []byte{1, 2, 3}}, time.Now())
	_ = w.Flush()
	b.Truncate(b.Len() - 3)
	r, err := Open(&b)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = r.Next()
	if err != io.ErrUnexpectedEOF {
		t.Fatalf("truncated after complete header: got %v, want unexpected EOF", err)
	}
}
