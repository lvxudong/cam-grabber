// haima-grabber：常驻持有摄像头会话，把 H.265 + PCMA/16000 以 RTSP 推给 go2rtc。
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/lvxudong/haima-grabber/internal/camera"
	"github.com/lvxudong/haima-grabber/internal/media"
	"github.com/lvxudong/haima-grabber/internal/publish"
	"github.com/lvxudong/haima-grabber/internal/record"
	"github.com/lvxudong/haima-grabber/internal/timeline"
	"github.com/lvxudong/haima-grabber/tutk"
)

func main() {
	host := flag.String("host", "", "摄像头 IP（必填；请在路由器上做 DHCP 地址保留）")
	user := flag.String("user", "admin", "TUTK 账号")
	pub := flag.String("publish", "rtsp://127.0.0.1:8554/haima?timeout=120", "推流地址")
	audio := flag.Bool("audio", true, "推送音频轨（PCMA/16000）")
	rec := flag.String("record-frames", "", "同时把帧录到文件（排障用）")
	flag.Parse()

	uid, pass := os.Getenv("HAIMA_UID"), os.Getenv("HAIMA_PASS")
	if *host == "" || uid == "" || pass == "" {
		log.Fatal("需要 --host，以及环境变量 HAIMA_UID / HAIMA_PASS")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	r := &publish.Runner{URL: *pub, Clock: &timeline.Clock{}, Logf: log.Printf}
	if *audio {
		r.AudioRate = 16000
	}
	var sink camera.Sink = r
	if *rec != "" {
		rs, err := newRecordingSink(*rec, r)
		if err != nil {
			log.Fatal(err)
		}
		defer rs.Close()
		sink = rs
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); _ = r.Run(ctx) }()

	stats := &camera.Stats{}
	go logStats(ctx, stats, r)

	dial := func(ctx context.Context) (camera.Conn, error) {
		c, err := tutk.Dial(*host, uid, *user, pass)
		if err != nil {
			return nil, err
		}
		log.Printf("已连接 %s %s", c.Protocol(), c.Version())
		return c, nil
	}
	err := camera.Run(ctx, dial, sink, camera.Options{}, stats)
	wg.Wait()
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
	log.Print("退出")
}

func logStats(ctx context.Context, st *camera.Stats, r *publish.Runner) {
	t := time.NewTicker(60 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			log.Printf("stats: sessions=%d video_lost=%d dup=%d skipped=%d publish_opens=%d queue_dropped=%d",
				st.Sessions.Load(), st.VideoLost.Load(), st.VideoDup.Load(), st.VideoSkipped.Load(),
				r.Opens.Load(), r.Dropped.Load())
		}
	}
}

// recordingSink 在转发前把帧录到文件。
type recordingSink struct {
	next camera.Sink
	f    *os.File
	mu   sync.Mutex
	w    *record.Writer
}

func newRecordingSink(path string, next camera.Sink) (*recordingSink, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	w, err := record.NewWriter(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	return &recordingSink{next: next, f: f, w: w}, nil
}

func (s *recordingSink) SessionStart() { s.next.SessionStart() }

func (s *recordingSink) Push(fr media.Frame) {
	s.mu.Lock()
	if err := s.w.Write(fr, time.Now()); err != nil {
		log.Printf("record: %v", err)
	}
	s.mu.Unlock()
	s.next.Push(fr)
}

func (s *recordingSink) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.w.Flush()
	_ = s.f.Close()
}
