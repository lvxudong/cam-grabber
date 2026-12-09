// haima-grabber：常驻持有摄像头会话，把 H.265 + PCMA/16000 以 RTSP 推给 go2rtc。
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/lvxudong/cam-grabber/internal/camera"
	"github.com/lvxudong/cam-grabber/internal/discover"
	"github.com/lvxudong/cam-grabber/internal/media"
	"github.com/lvxudong/cam-grabber/internal/publish"
	"github.com/lvxudong/cam-grabber/internal/record"
	"github.com/lvxudong/cam-grabber/internal/timeline"
	"github.com/lvxudong/cam-grabber/tutk"
)

func main() {
	host := flag.String("host", "", "摄像头 IP；留空则自动发现")
	user := flag.String("user", "admin", "TUTK 账号")
	pub := flag.String("publish", "rtsp://127.0.0.1:8554/haima?timeout=120", "推流地址")
	audio := flag.Bool("audio", true, "推送音频轨（PCMA/16000）")
	rec := flag.String("record-frames", "", "同时把帧录到文件（排障用）")
	statsEvery := flag.Duration("stats-interval", 60*time.Second, "统计打印间隔；排查时可临时调成 10s")
	discoverOn := flag.Bool("discover", true, "连不上时在局域网里按 UID 自动发现摄像头 IP")
	discoverTimeout := flag.Duration("discover-timeout", 5*time.Second, "单次发现的超时")
	flag.Parse()

	uid, pass := os.Getenv("HAIMA_UID"), os.Getenv("HAIMA_PASS")
	if uid == "" || pass == "" {
		log.Fatal("需要环境变量 HAIMA_UID / HAIMA_PASS")
	}
	if *host == "" && !*discoverOn {
		log.Fatal("--host 为空时必须开着 --discover")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	r := &publish.Runner{URL: *pub, Clock: &timeline.Clock{}, Logf: log.Printf}
	if *audio {
		r.Audio = publish.AudioSpec{Codec: media.CodecPCMA, Rate: 16000, Channels: 1}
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
	go logStats(ctx, stats, r, *statsEvery)

	loc := &discover.Locator{
		Discover: func(ctx context.Context) (net.IP, error) {
			return discover.TUTK(ctx, uid,
				discover.WithPort(discover.BroadcastTargets(), discover.TUTKPort))
		},
		Timeout:  *discoverTimeout,
		Disabled: !*discoverOn,
		Logf:     log.Printf,
	}
	if *host != "" {
		loc.Static = net.ParseIP(*host)
	}
	if addrs := discover.BroadcastTargets(); len(addrs) > 0 {
		log.Printf("自动发现：%v → UDP %d", addrs, discover.TUTKPort)
	}

	dial := func(ctx context.Context) (camera.Conn, error) {
		ip, err := loc.Locate(ctx)
		if err != nil {
			return nil, err
		}
		c, dialErr := tutk.Dial(ip.String(), uid, *user, pass)
		loc.Report(ip, dialErr)
		if dialErr != nil {
			return nil, dialErr
		}
		log.Printf("已连接 %s %s %s", ip, c.Protocol(), c.Version())
		return c, nil
	}
	err := camera.Run(ctx, dial, sink, camera.Options{}, stats)
	wg.Wait()
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
	log.Print("退出")
}

// logStats 周期性打印统计。
//
// 每一项都是「本周期新增(累计)」，比如 video_lost=+0(3) 表示这一周期没有
// 新丢帧，但开机以来累计丢了 3 帧。只看累计值分不清「刚刚出事」和
// 「几小时前出过一次」。
func logStats(ctx context.Context, st *camera.Stats, r *publish.Runner, every time.Duration) {
	if every <= 0 {
		every = 60 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()

	type vec struct{ sessions, lost, dup, skipped, opens, dropped uint64 }
	prev := vec{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cur := vec{
				st.Sessions.Load(), st.VideoLost.Load(), st.VideoDup.Load(),
				st.VideoSkipped.Load(), r.Opens.Load(), r.Dropped.Load(),
			}
			log.Printf("stats: sessions=%+d(%d) video_lost=%+d(%d) dup=%+d(%d) skipped=%+d(%d) publish_opens=%+d(%d) queue_dropped=%+d(%d)",
				cur.sessions-prev.sessions, cur.sessions,
				cur.lost-prev.lost, cur.lost,
				cur.dup-prev.dup, cur.dup,
				cur.skipped-prev.skipped, cur.skipped,
				cur.opens-prev.opens, cur.opens,
				cur.dropped-prev.dropped, cur.dropped)
			prev = cur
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
