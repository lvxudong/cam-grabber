// qbb-grabber：常驻持有亲宝宝（涂鸦方案）摄像头会话，把 H.265 + L16/16000
// 以 RTSP 推给 go2rtc。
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

	"github.com/lvxudong/cam-grabber/internal/discover"
	"github.com/lvxudong/cam-grabber/internal/media"
	"github.com/lvxudong/cam-grabber/internal/publish"
	"github.com/lvxudong/cam-grabber/internal/record"
	"github.com/lvxudong/cam-grabber/internal/source"
	"github.com/lvxudong/cam-grabber/internal/source/tuyacam"
	"github.com/lvxudong/cam-grabber/internal/timeline"
	"github.com/lvxudong/cam-grabber/third_party/tuyalan"
)

func main() {
	ip := flag.String("ip", "", "摄像头 IP；留空则自动发现")
	devID := flag.String("dev-id", "", "设备 ID（必填）")
	clarity := flag.Uint("clarity", 8, "清晰度：2=720p 4=1080p 8=4K")
	pub := flag.String("publish", "rtsp://127.0.0.1:18554/qbb-src?timeout=120", "推流地址")
	audio := flag.Bool("audio", true, "推送音频轨（L16/16000）")
	rec := flag.String("record-frames", "", "同时把帧录到文件（排障用）")
	statsEvery := flag.Duration("stats-interval", 60*time.Second, "统计打印间隔；排查时可临时调成 10s")
	discoverOn := flag.Bool("discover", true, "连不上时在局域网里按 devId 自动发现摄像头 IP")
	discoverTimeout := flag.Duration("discover-timeout", 4*time.Second, "单次发现的超时")
	distinctIV := flag.Bool("distinct-candidate-iv", true,
		"candidate 帧用独立的 AES-GCM IV；固件不接受时用这个开关关掉")
	flag.Parse()

	localKey := os.Getenv("QBB_LOCAL_KEY")
	password := os.Getenv("QBB_PASSWORD")
	uid := os.Getenv("QBB_UID")
	if *devID == "" || localKey == "" || password == "" || uid == "" {
		log.Fatal("需要 --dev-id，以及环境变量 QBB_LOCAL_KEY / QBB_PASSWORD / QBB_UID")
	}
	if *ip == "" && !*discoverOn {
		log.Fatal("--ip 为空时必须开着 --discover")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	r := &publish.Runner{URL: *pub, Clock: &timeline.Clock{}, Logf: log.Printf}
	if *audio {
		r.Audio = publish.AudioSpec{Codec: media.CodecL16, Rate: 16000, Channels: 1}
	}
	var sink source.Sink = r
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

	stats := &tuyacam.SourceStats{}
	go logStats(ctx, stats, r, *statsEvery)

	// 最近一次发现拿到的 version，用来设置协议版本
	var lastInfo discover.TuyaInfo
	var infoMu sync.Mutex
	// 没发现过时按 3.5 处理（lan 里 Version 零值就是 3.5）
	versionOf := func() lan.Version {
		infoMu.Lock()
		defer infoMu.Unlock()
		if lastInfo.Version == "" {
			return 0
		}
		v, err := lan.ParseVersion(lastInfo.Version)
		if err != nil {
			return 0
		}
		return v
	}
	loc := &discover.Locator{
		Discover: func(ctx context.Context) (net.IP, error) {
			info, found, err := discover.Tuya(ctx, *devID, nil, true,
				discover.WithPort(discover.BroadcastTargets(), 7000), discover.LocalIPv4())
			if err != nil {
				return nil, err
			}
			infoMu.Lock()
			lastInfo = info
			infoMu.Unlock()
			return found, nil
		},
		Timeout:  *discoverTimeout,
		Disabled: !*discoverOn,
		Logf:     log.Printf,
	}
	if *ip != "" {
		loc.Static = net.ParseIP(*ip)
	}
	if addrs := discover.BroadcastTargets(); len(addrs) > 0 {
		log.Printf("自动发现：%v → UDP 6666/6667/7000", addrs)
	}

	cfg := tuyacam.Config{
		Locator: loc,
		Version: versionOf,
		Client: lan.ClientConfig{
			DeviceID: *devID,
			LocalKey: localKey,
			Password: password,
			UID:      uid,
			IP:       *ip,
			Clarity:  uint32(*clarity),
			// 默认开启：offer 和 candidate 用同一个 IV 违反 AES-GCM 的
			// nonce 唯一性要求。已在目标摄像头上验证过固件接受。
			DistinctCandidateIV: *distinctIV,
		},
		Logf: log.Printf,
	}
	err := tuyacam.Run(ctx, cfg, sink, stats)
	wg.Wait()
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
	log.Print("退出")
}

// logStats 周期性打印统计。
//
// 每一项都是「本周期新增(累计)」，比如 video_aus=+0(5400) 表示这一周期
// 没有新帧，但开机以来累计 5400 个访问单元。
func logStats(ctx context.Context, st *tuyacam.SourceStats, r *publish.Runner, every time.Duration) {
	if every <= 0 {
		every = 60 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()

	type vec struct {
		sessions, aus, audio, aud, sei, fu, unknown, novcl, adrop, opens, dropped uint64
	}
	prev := vec{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cur := vec{
				st.Sessions.Load(), st.VideoAUs.Load(), st.AudioFrames.Load(),
				st.AUDDropped.Load(), st.SEIDropped.Load(), st.FUIncomplete.Load(),
				st.UnknownDropped.Load(), st.NoVCL.Load(), st.AudioDropped.Load(),
				r.Opens.Load(), r.Dropped.Load(),
			}
			log.Printf("stats: sessions=%+d(%d) video_aus=%+d(%d) audio=%+d(%d) "+
				"aud_dropped=%+d(%d) sei_dropped=%+d(%d) fu_incomplete=%+d(%d) "+
				"unknown=%+d(%d) no_vcl=%+d(%d) audio_dropped=%+d(%d) "+
				"publish_opens=%+d(%d) queue_dropped=%+d(%d)",
				cur.sessions-prev.sessions, cur.sessions,
				cur.aus-prev.aus, cur.aus,
				cur.audio-prev.audio, cur.audio,
				cur.aud-prev.aud, cur.aud,
				cur.sei-prev.sei, cur.sei,
				cur.fu-prev.fu, cur.fu,
				cur.unknown-prev.unknown, cur.unknown,
				cur.novcl-prev.novcl, cur.novcl,
				cur.adrop-prev.adrop, cur.adrop,
				cur.opens-prev.opens, cur.opens,
				cur.dropped-prev.dropped, cur.dropped)
			prev = cur
		}
	}
}

// recordingSink 在转发前把帧录到文件。
type recordingSink struct {
	next source.Sink
	f    *os.File
	mu   sync.Mutex
	w    *record.Writer
}

func newRecordingSink(path string, next source.Sink) (*recordingSink, error) {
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
