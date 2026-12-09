package publish

import (
	"context"
	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/lvxudong/cam-grabber/internal/timeline"
	"github.com/pion/rtcp"
	"testing"
	"time"
)

type reviewRTCPHandler struct {
	recordingHandler
	offset chan int64
}

func (h *reviewRTCPHandler) OnRecord(ctx *gortsplib.ServerHandlerOnRecordCtx) (*base.Response, error) {
	ctx.Session.OnPacketRTCPAny(func(_ *description.Media, p rtcp.Packet) {
		if sr, ok := p.(*rtcp.SenderReport); ok {
			offset := int64(sr.NTPTime>>32) - 2208988800 - time.Now().Unix()
			select {
			case h.offset <- offset:
			default:
			}
		}
	})
	return h.recordingHandler.OnRecord(ctx)
}

func TestReviewRTCPOffset(t *testing.T) {
	h := &reviewRTCPHandler{offset: make(chan int64, 1)}
	srv := &gortsplib.Server{Handler: h, RTSPAddress: freePort(t)}
	h.srv = srv
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	clock := &timeline.Clock{}
	clock.Map(0, time.Now().Add(-time.Hour))
	r := &Runner{Clock: clock, URL: "rtsp://" + srv.RTSPAddress + "/cam"}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(ctx) }()
	defer func() { cancel(); <-done }()
	fr := mkVideo(1, true)
	fr.DevTS = 3600000
	r.Push(fr)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	start := time.Now()
	for {
		select {
		case offset := <-h.offset:
			if offset > 2 || offset < -2 {
				t.Fatalf("RTCP sender report differs from local wall clock by %d seconds", offset)
			}
			return
		case <-tick.C:
			elapsed := time.Since(start)
			if elapsed > 15*time.Second {
				t.Fatal("no sender report")
			}
			fr.DevTS = 3600000 + uint32(elapsed.Milliseconds())
			r.Push(fr)
		}
	}
}
