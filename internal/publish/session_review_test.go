package publish

import (
	"bytes"
	"context"
	"github.com/bluenviron/gortsplib/v5"
	"testing"
	"time"
)

func TestReviewNewCameraSession(t *testing.T) {
	h := &reviewSlowReceiver{}
	s := &gortsplib.Server{Handler: h, RTSPAddress: freePort(t)}
	h.srv = s
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r := &Runner{URL: "rtsp://" + s.RTSPAddress + "/cam"}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(ctx) }()
	defer func() { cancel(); <-done }()
	r.Push(mkVideo(1, true))
	waitFor(t, "first frame", func() bool { return h.received.Load() == 1 })
	r.SessionStart()
	r.Push(mkVideo(1, false))
	time.Sleep(150 * time.Millisecond)
	if n := h.received.Load(); n != 1 {
		t.Fatalf("new session P frame reached receiver before a key frame (received %d)", n)
	}
}

func TestReviewChangedParameters(t *testing.T) {
	_, h, url := startServer(t)
	r := &Runner{URL: url}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(ctx) }()
	defer func() { cancel(); <-done }()
	r.Push(mkVideo(1, true))
	waitFor(t, "first key frame", func() bool { return r.Opens.Load() == 1 && !r.needKey.Load() })
	fr := mkVideo(2, true)
	i := bytes.Index(fr.Data, []byte{0x44, 0x01, 0xc0, 0xf7, 0xc0, 0xe6, 0xd9})
	if i < 0 {
		t.Fatal("no PPS in fixture")
	}
	fr.Data[i+6] ^= 0x02
	r.Push(fr)
	r.Push(mkVideo(3, false))
	time.Sleep(150 * time.Millisecond)
	if n, _ := h.counts(); n != 2 {
		t.Fatalf("changed-parameter key frame did not reopen stream: announces=%d", n)
	}
}
