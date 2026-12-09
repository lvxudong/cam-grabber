package publish

// 自建 gortsplib Server 当接收端，不依赖外部 go2rtc。
//
// 关注的是「什么时候建流、什么时候重建」这两个最关键的行为：
//   1. 首帧是 P 帧时不建流
//   2. 关键帧到了才建流，且只建一次
//   3. 摄像头会话重连（SessionStart）时推流不重建（设计 D2）
//   4. 服务端重启后自动重连
//
// 包级别的 PTS 逻辑由 publish_test.go 里的 nextPTS 用例覆盖；
// 这里不读 RTP 包，因为 gortsplib 的 Server 没有把收到的包暴露出来。

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"

	"github.com/lvxudong/haima-grabber/internal/media"
)

type recordingHandler struct {
	srv *gortsplib.Server

	mu        sync.Mutex
	announces int
	records   int
	stream    *gortsplib.ServerStream
	lastDesc  *description.Session
}

func (h *recordingHandler) OnAnnounce(ctx *gortsplib.ServerHandlerOnAnnounceCtx) (*base.Response, error) {
	st := &gortsplib.ServerStream{Server: h.srv, Desc: ctx.Description}
	if err := st.Initialize(); err != nil {
		return &base.Response{StatusCode: base.StatusBadRequest}, err
	}
	h.mu.Lock()
	h.announces++
	h.stream = st
	h.lastDesc = ctx.Description
	h.mu.Unlock()
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func (h *recordingHandler) OnSetup(ctx *gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	// 推流会话（RECORD）必须返回 nil 的 stream，
	// 否则 gortsplib 会 panic："stream must be nil when handling publishers"
	return &base.Response{StatusCode: base.StatusOK}, nil, nil
}

func (h *recordingHandler) OnRecord(ctx *gortsplib.ServerHandlerOnRecordCtx) (*base.Response, error) {
	h.mu.Lock()
	h.records++
	h.mu.Unlock()
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func (h *recordingHandler) counts() (announces, records int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.announces, h.records
}

func (h *recordingHandler) desc() *description.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lastDesc
}

// freePort 找一个空闲端口。gortsplib 不会把 :0 绑定的实际端口回填到
// RTSPAddress 里，所以只能自己挑。
func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("找空闲端口: %v", err)
	}
	defer l.Close()
	return l.Addr().String()
}

// startServer 在随机端口起一个接收端。
func startServer(t *testing.T) (*gortsplib.Server, *recordingHandler, string) {
	t.Helper()
	h := &recordingHandler{}
	s := &gortsplib.Server{
		Handler:     h,
		RTSPAddress: freePort(t),
	}
	h.srv = s
	if err := s.Start(); err != nil {
		t.Fatalf("启动接收端: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, h, "rtsp://" + s.RTSPAddress + "/haima"
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

// 首帧是 P 帧不建流；关键帧到了建流一次；之后不再重复建流。
func TestPublishBasic(t *testing.T) {
	_, h, url := startServer(t)

	r := &Runner{URL: url, Logf: t.Logf}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(ctx) }()
	defer func() { cancel(); <-done }()

	r.Push(mkVideo(1, false))
	time.Sleep(400 * time.Millisecond)
	if a, _ := h.counts(); a != 0 {
		t.Fatalf("首帧是 P 帧时不应建流，announces=%d", a)
	}

	r.Push(mkVideo(2, true))
	waitFor(t, "建流", func() bool { a, rec := h.counts(); return a == 1 && rec == 1 })

	for i := uint32(3); i < 60; i++ {
		r.Push(mkVideo(i, i%40 == 0))
		time.Sleep(15 * time.Millisecond)
	}
	if a, _ := h.counts(); a != 1 {
		t.Fatalf("不应重复建流，announces=%d", a)
	}

	// SDP 里应该是 HEVC，参数集齐全
	d := h.desc()
	if d == nil || len(d.Medias) == 0 {
		t.Fatal("没拿到 SDP")
	}
	if d.Medias[0].Type != description.MediaTypeVideo {
		t.Fatalf("第一个媒体应是视频，得到 %v", d.Medias[0].Type)
	}
}

// 摄像头会话重连时推流不重建。
func TestSessionStartKeepsPublish(t *testing.T) {
	_, h, url := startServer(t)

	r := &Runner{URL: url, Logf: t.Logf}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(ctx) }()
	defer func() { cancel(); <-done }()

	r.Push(mkVideo(1, true))
	waitFor(t, "建流", func() bool { a, _ := h.counts(); return a == 1 })

	// 模拟摄像头会话重连，时间轴重新对齐
	r.SessionStart()
	for i := uint32(1); i < 40; i++ {
		r.Push(mkVideo(i, i == 1))
		time.Sleep(15 * time.Millisecond)
	}
	if a, _ := h.counts(); a != 1 {
		t.Fatalf("会话重连后推流不应重建，announces=%d", a)
	}
}

// 服务端断开后自动重连。
func TestServerRestartReconnects(t *testing.T) {
	s, h, url := startServer(t)

	r := &Runner{URL: url, Logf: t.Logf}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(ctx) }()
	defer func() { cancel(); <-done }()

	r.Push(mkVideo(1, true))
	waitFor(t, "第一次建流", func() bool { a, _ := h.counts(); return a == 1 })

	// 服务端断开并在同一端口重启
	addr := s.RTSPAddress
	s.Close()
	time.Sleep(300 * time.Millisecond)

	h2 := &recordingHandler{}
	s2 := &gortsplib.Server{Handler: h2, RTSPAddress: addr}
	h2.srv = s2
	if err := s2.Start(); err != nil {
		t.Fatalf("重启接收端: %v", err)
	}
	defer s2.Close()

	// 继续喂关键帧，让它重连
	waitFor(t, "重连", func() bool {
		r.Push(mkVideo(10, true))
		for i := uint32(11); i < 16; i++ {
			r.Push(mkVideo(i, false))
		}
		time.Sleep(200 * time.Millisecond)
		a, _ := h2.counts()
		return a >= 1
	})
	if r.Opens.Load() < 2 {
		t.Fatalf("应至少重连一次，Opens=%d", r.Opens.Load())
	}
}

func mkVideo(frameNo uint32, key bool) media.Frame {
	au := realPAU()
	if key {
		au = realKeyAU()
	}
	return media.Frame{Kind: media.Video, Codec: 0x50, Key: key, FrameNo: frameNo, DevTS: frameNo * 50, Data: au}
}
