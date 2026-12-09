package publish

import (
	"context"
	"github.com/lvxudong/cam-grabber/internal/media"
	"sync"
	"testing"
	"time"
)

func TestReviewConcurrentInputs(t *testing.T) {
	r := &Runner{}
	r.SessionStart()
	var wg sync.WaitGroup
	for _, kind := range []media.Kind{media.Video, media.Audio} {
		wg.Add(1)
		go func(k media.Kind) {
			defer wg.Done()
			for i := uint32(1); i <= 100; i++ {
				f := mkVideo(i, false)
				f.Kind = k
				r.Push(f)
			}
		}(kind)
	}
	wg.Wait()
}

func TestReviewAudioDuringRecovery(t *testing.T) {
	_, _, url := startServer(t)
	r := &Runner{URL: url}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(ctx) }()
	defer func() { cancel(); <-done }()
	r.Push(mkVideo(1, true))
	waitFor(t, "first key frame", func() bool { return r.Opens.Load() == 1 && !r.needKey.Load() })
	r.needKey.Store(true) // queue overflow has just dropped a video frame
	r.Push(media.Frame{Kind: media.Audio, DevTS: 66, Data: []byte{0, 0}})
	r.Push(mkVideo(2, false))
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && r.needKey.Load() {
		time.Sleep(time.Millisecond)
	}
	if !r.needKey.Load() {
		t.Fatal("audio cleared video recovery before a new key frame")
	}
}
