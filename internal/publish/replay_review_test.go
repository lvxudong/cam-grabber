package publish

import (
	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/lvxudong/cam-grabber/internal/record"
	"github.com/pion/rtp"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type reviewSlowReceiver struct {
	recordingHandler
	received atomic.Int32
}

func (h *reviewSlowReceiver) OnAnnounce(c *gortsplib.ServerHandlerOnAnnounceCtx) (*base.Response, error) {
	time.Sleep(350 * time.Millisecond)
	return h.recordingHandler.OnAnnounce(c)
}
func (h *reviewSlowReceiver) OnRecord(c *gortsplib.ServerHandlerOnRecordCtx) (*base.Response, error) {
	c.Session.OnPacketRTPAny(func(_ *description.Media, _ format.Format, p *rtp.Packet) {
		if p.Marker {
			h.received.Add(1)
		}
	})
	return h.recordingHandler.OnRecord(c)
}
func TestReviewReplayEOF(t *testing.T) {
	replay := filepath.Join(t.TempDir(), "replay")
	build := exec.Command("go", "build", "-o", replay, "../../tools/replay")
	if log, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building replay: %v: %s", err, log)
	}
	h := &reviewSlowReceiver{}
	s := &gortsplib.Server{Handler: h, RTSPAddress: freePort(t)}
	h.srv = s
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path := filepath.Join(t.TempDir(), "clip.hmfr")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w, err := record.NewWriter(out)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for i := uint32(0); i < 40; i++ {
		if err := w.Write(mkVideo(i, i == 0), start.Add(time.Duration(i)*50*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	log, err := exec.Command(replay, "--file", path, "--speed", "10", "--publish", "rtsp://"+s.RTSPAddress+"/cam").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, log)
	}
	time.Sleep(80 * time.Millisecond)
	if got := h.received.Load(); got != 40 {
		t.Fatalf("receiver got %d of 40 video frames: %s", got, log)
	}
}
