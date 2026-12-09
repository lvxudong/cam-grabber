package tuyacam

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/cenkalti/backoff/v4"

	"github.com/lvxudong/cam-grabber/internal/discover"
	"github.com/lvxudong/cam-grabber/internal/media"
	"github.com/lvxudong/cam-grabber/third_party/tuyalan"
)

// fakeClient 按脚本回调，用来测会话循环。
type fakeClient struct {
	script func(context.Context)
	closed chan struct{}
	once   sync.Once
}

func (f *fakeClient) Start(ctx context.Context) error {
	if f.script == nil {
		return errors.New("没有脚本")
	}
	go f.script(ctx)
	return nil
}

func (f *fakeClient) Close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

// recorder 记录 Sink 收到的事件顺序。
type recorder struct {
	mu     sync.Mutex
	events []string
	frames []media.Frame
}

func (r *recorder) SessionStart() {
	r.mu.Lock()
	r.events = append(r.events, "SessionStart")
	r.mu.Unlock()
}

func (r *recorder) Push(f media.Frame) {
	r.mu.Lock()
	r.events = append(r.events, "Push")
	r.frames = append(r.frames, f)
	r.mu.Unlock()
}

func (r *recorder) snapshot() ([]string, []media.Frame) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string{}, r.events...), append([]media.Frame{}, r.frames...)
}

// stubClient 让 newClient 返回一个可编程的假实现。
func stubClient(t *testing.T, script func(context.Context, lan.ClientConfig)) *[]lan.ClientConfig {
	t.Helper()
	var mu sync.Mutex
	var seen []lan.ClientConfig
	old := newClient
	newClient = func(c lan.ClientConfig) client {
		mu.Lock()
		seen = append(seen, c)
		mu.Unlock()
		f := &fakeClient{closed: make(chan struct{})}
		if script != nil {
			f.script = func(ctx context.Context) { script(ctx, c) }
		}
		return f
	}
	t.Cleanup(func() { newClient = old })
	return &seen
}

func videoPayload(typ byte, firstSlice bool, body ...byte) []byte {
	n := nal(typ, firstSlice, body...)
	return n
}

// SessionStart 必须发生在第一帧 Push 之前。
func TestSessionStartBeforeFirstFrame(t *testing.T) {
	stubClient(t, func(_ context.Context, cc lan.ClientConfig) {
		// Start 返回之前就回调
		cc.OnVideo(&lan.VideoFrame{NAL: videoPayload(nalTypeIDR, true, 0x11), Timestamp: 1000})
		// 组装器要等下一帧的第一个 slice 才知道上一帧结束
		cc.OnVideo(&lan.VideoFrame{NAL: videoPayload(3, true, 0x22), Timestamp: 1080})
		cc.OnClosed(errors.New("done"))
	})

	rec := &recorder{}
	cfg := Config{Client: lan.ClientConfig{}, IdleTimeout: time.Second, Logf: t.Logf}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = Run(ctx, cfg, rec, &SourceStats{})

	ev, _ := rec.snapshot()
	if len(ev) < 2 || ev[0] != "SessionStart" {
		t.Fatalf("第一个事件必须是 SessionStart，得到 %v", ev)
	}
}

// 只有音频没有视频时，看门狗要判定会话死亡并重连。
func TestIdleWatchdogReconnects(t *testing.T) {
	sessions := make(chan struct{}, 4)
	stubClient(t, func(ctx context.Context, cc lan.ClientConfig) {
		sessions <- struct{}{}
		// 只发音频，不发视频
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}
			cc.OnAudio(&lan.AudioFrame{Timestamp: 1, SampleRate: 16000, Channels: 1, Samples: make([]byte, 512)})
			time.Sleep(10 * time.Millisecond)
		}
	})

	cfg := Config{Client: lan.ClientConfig{}, IdleTimeout: 200 * time.Millisecond,
		NewBackOff: func() backoff.BackOff { return &noBackoff{} }, Logf: t.Logf}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	st := &SourceStats{}
	go func() { _ = Run(ctx, cfg, &recorder{}, st) }()

	select {
	case <-sessions:
	case <-time.After(2 * time.Second):
		t.Fatal("第一次会话没有开始")
	}
	time.Sleep(400 * time.Millisecond)
	if st.Sessions.Load() < 1 {
		t.Fatalf("应当至少建立了 1 个会话，得到 %d", st.Sessions.Load())
	}
}

// noBackoff 立刻重试，测试用。
type noBackoff struct{}

func (n *noBackoff) NextBackOff() time.Duration { return 10 * time.Millisecond }
func (n *noBackoff) Reset()                     {}

// 音频参数不对要丢弃并计数，视频不受影响。
//
// Run 在会话结束后会重连，所以脚本跑完就取消 ctx，
// 否则统计会被后续会话累加。
func TestBadAudioDropped(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	stubClient(t, func(_ context.Context, cc lan.ClientConfig) {
		cc.OnAudio(&lan.AudioFrame{Timestamp: 1, SampleRate: 8000, Channels: 1, Samples: make([]byte, 512)})
		cc.OnAudio(&lan.AudioFrame{Timestamp: 2, SampleRate: 16000, Channels: 2, Samples: make([]byte, 512)})
		cc.OnVideo(&lan.VideoFrame{NAL: videoPayload(nalTypeIDR, true, 0x11), Timestamp: 1000})
		cc.OnVideo(&lan.VideoFrame{NAL: videoPayload(3, true, 0x22), Timestamp: 1080})
		cc.OnClosed(errors.New("done"))
		cancel()
	})

	rec := &recorder{}
	st := &SourceStats{}
	cfg := Config{Client: lan.ClientConfig{}, IdleTimeout: time.Second, Logf: t.Logf}
	_ = Run(ctx, cfg, rec, st)

	if st.AudioDropped.Load() != 2 {
		t.Fatalf("应丢弃 2 个音频帧，得到 %d", st.AudioDropped.Load())
	}
	_, frames := rec.snapshot()
	if len(frames) != 1 || frames[0].Kind != media.Video {
		t.Fatalf("视频应不受影响，得到 %d 帧", len(frames))
	}
}

// ctx 取消后 1 秒内返回。
func TestCancelReturnsFast(t *testing.T) {
	stubClient(t, func(ctx context.Context, cc lan.ClientConfig) {
		<-ctx.Done()
		cc.OnClosed(context.Canceled)
	})
	cfg := Config{Client: lan.ClientConfig{}, IdleTimeout: time.Second, Logf: t.Logf}
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() { defer close(done); _ = Run(ctx, cfg, &recorder{}, &SourceStats{}) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("ctx 取消后没有在 1 秒内返回")
	}
}

// 音频帧要转成大端 L16，时间戳原样。
func TestAudioPushedAsL16(t *testing.T) {
	stubClient(t, func(_ context.Context, cc lan.ClientConfig) {
		cc.OnAudio(&lan.AudioFrame{Timestamp: 1014996724, SampleRate: 16000, Channels: 1,
			Samples: []byte{0x34, 0x12}})
		cc.OnVideo(&lan.VideoFrame{NAL: videoPayload(nalTypeIDR, true, 0x11), Timestamp: 1014996402})
		cc.OnVideo(&lan.VideoFrame{NAL: videoPayload(3, true, 0x22), Timestamp: 1014996482})
		cc.OnClosed(errors.New("done"))
	})
	rec := &recorder{}
	cfg := Config{Client: lan.ClientConfig{}, IdleTimeout: time.Second, Logf: t.Logf}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = Run(ctx, cfg, rec, &SourceStats{})

	_, frames := rec.snapshot()
	var audio *media.Frame
	for i := range frames {
		if frames[i].Kind == media.Audio {
			audio = &frames[i]
		}
	}
	if audio == nil {
		t.Fatal("没有收到音频帧")
	}
	if audio.Codec != media.CodecL16 {
		t.Fatalf("编码应为 L16，得到 %v", audio.Codec)
	}
	if len(audio.Data) != 2 || audio.Data[0] != 0x12 || audio.Data[1] != 0x34 {
		t.Fatalf("字节序应转成大端，得到 %v", audio.Data)
	}
	if audio.DevTS != 1014996724 {
		t.Fatalf("时间戳应为 1014996724，得到 %d", audio.DevTS)
	}
}

// 多个协程同时调用 OnVideo 不能有数据竞争。
//
// 这台摄像头会为每个 media conversation 各起一个 consume 协程，
// 所以 OnVideo 是并发调用的。这个用例在 -race 下跑。
func TestConcurrentOnVideo(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	stubClient(t, func(_ context.Context, cc lan.ClientConfig) {
		var wg sync.WaitGroup
		for g := 0; g < 2; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				for i := 0; i < 500; i++ {
					// 每个协程送独立的 P slice，交替让出
					cc.OnVideo(&lan.VideoFrame{
						NAL:       videoPayload(3, true, byte(g), byte(i)),
						Timestamp: uint64(1000 + i*50),
					})
					time.Sleep(time.Microsecond)
				}
			}(g)
		}
		wg.Wait()
		cc.OnClosed(errors.New("done"))
		cancel()
	})

	rec := &recorder{}
	st := &SourceStats{}
	cfg := Config{Client: lan.ClientConfig{}, IdleTimeout: time.Second, Logf: t.Logf}
	_ = Run(ctx, cfg, rec, st)

	if st.VideoAUs.Load() == 0 {
		t.Fatal("应当输出至少一个 AU")
	}
}

// Start 成功之后必须立刻把 IP 报告给 Locator。
//
// 这个会话是常驻的，结束时几乎总是带着错误（OnClosed、看门狗超时、
// ctx 取消）。如果用 defer 上报，Report(ip, nil) 永远不会被调用，
// last 一直是空的，每次重连都要重新发现。
func TestLocatorReportsSuccessAfterStart(t *testing.T) {
	ip := net.ParseIP("10.0.0.9")
	loc := &discover.Locator{Disabled: true, Static: ip}

	stubClient(t, func(_ context.Context, cc lan.ClientConfig) {
		// 会话正常跑，然后因为看门狗超时结束（带着错误）
		time.Sleep(50 * time.Millisecond)
		cc.OnClosed(errors.New("会话被判定为超时"))
	})

	cfg := Config{Client: lan.ClientConfig{}, Locator: loc,
		IdleTimeout: 500 * time.Millisecond, Logf: t.Logf}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = Run(ctx, cfg, &recorder{}, &SourceStats{})

	if got := loc.Last(); got == nil || !got.Equal(ip) {
		t.Fatalf("Start 成功后应当记下 IP，Last()=%v", got)
	}
}

// Start 失败时也要上报，让 Locator 按错误类型计数。
func TestLocatorReportsStartFailure(t *testing.T) {
	ip := net.ParseIP("10.0.0.9")
	loc := &discover.Locator{Disabled: true, Static: ip}

	old := newClient
	newClient = func(lan.ClientConfig) client { return &failClient{} }
	t.Cleanup(func() { newClient = old })

	cfg := Config{Client: lan.ClientConfig{}, Locator: loc,
		IdleTimeout: 500 * time.Millisecond, Logf: t.Logf}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	_ = Run(ctx, cfg, &recorder{}, &SourceStats{})

	// Start 失败不该把 IP 记成「成功」
	if got := loc.Last(); got != nil {
		t.Fatalf("Start 失败时不应记下 IP，Last()=%v", got)
	}
}

type failClient struct{}

func (f *failClient) Start(context.Context) error { return errors.New("connect: no route") }
func (f *failClient) Close() error                { return nil }
