package camera

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/cenkalti/backoff/v4"

	"github.com/lvxudong/haima-grabber/internal/media"
)

type fakeConn struct {
	frames chan media.Frame
	closed chan struct{}
	once   sync.Once
	mu     sync.Mutex
	cmds   []uint32
}

func newFakeConn() *fakeConn {
	return &fakeConn{frames: make(chan media.Frame, 100), closed: make(chan struct{})}
}

func (f *fakeConn) ReadFrame() (media.Frame, error) {
	select {
	case fr := <-f.frames:
		return fr, nil
	case <-f.closed:
		return media.Frame{}, errors.New("closed")
	}
}
func (f *fakeConn) SendCommand(id uint32, _ []byte) error {
	f.mu.Lock()
	f.cmds = append(f.cmds, id)
	f.mu.Unlock()
	return nil
}
func (f *fakeConn) Close() error { f.once.Do(func() { close(f.closed) }); return nil }

type sink struct {
	mu       sync.Mutex
	sessions int
	frames   []media.Frame
}

func (s *sink) SessionStart()      { s.mu.Lock(); s.sessions++; s.mu.Unlock() }
func (s *sink) Push(f media.Frame) { s.mu.Lock(); s.frames = append(s.frames, f); s.mu.Unlock() }
func (s *sink) n() (int, int)      { s.mu.Lock(); defer s.mu.Unlock(); return s.sessions, len(s.frames) }

func fastOpts() Options {
	return Options{
		ResendAfter: 50 * time.Millisecond, IdleTimeout: 2500 * time.Millisecond,
		NewBackOff: func() backoff.BackOff { return backoff.NewConstantBackOff(10 * time.Millisecond) },
		Logf:       func(string, ...any) {},
	}
}

func wait(t *testing.T, cond func() bool) {
	for i := 0; i < 300; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timeout")
}

func TestGateAppliedAndReconnect(t *testing.T) {
	var mu sync.Mutex
	var conns []*fakeConn
	dial := func(ctx context.Context) (Conn, error) {
		mu.Lock()
		defer mu.Unlock()
		if len(conns) == 0 { // 第一次拨号失败
			conns = append(conns, nil)
			return nil, errors.New("dial fail")
		}
		c := newFakeConn()
		conns = append(conns, c)
		return c, nil
	}
	s := &sink{}
	var st Stats
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Run(ctx, dial, s, fastOpts(), &st)

	wait(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(conns) == 2 })
	mu.Lock()
	c := conns[1]
	mu.Unlock()
	c.frames <- media.Frame{Kind: media.Video, FrameNo: 1}            // P：丢（等关键帧）
	c.frames <- media.Frame{Kind: media.Video, FrameNo: 2, Key: true} // 放行
	c.frames <- media.Frame{Kind: media.Audio}                        // 音频放行
	c.frames <- media.Frame{Kind: media.Video, FrameNo: 4}            // 跳号：丢
	wait(t, func() bool { _, n := s.n(); return n == 2 })

	c.Close() // 会话断开 → 重连
	wait(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(conns) == 3 })
	wait(t, func() bool { ss, _ := s.n(); return ss == 2 })
	if st.VideoLost.Load() != 1 {
		t.Fatalf("lost=%d", st.VideoLost.Load())
	}
	c.mu.Lock()
	if len(c.cmds) < 3 || c.cmds[0] != 255 || c.cmds[1] != 511 || c.cmds[2] != 768 {
		t.Fatalf("START %v", c.cmds)
	}
	c.mu.Unlock()
}

func TestCancelReturnsFast(t *testing.T) {
	dial := func(ctx context.Context) (Conn, error) { return newFakeConn(), nil }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- Run(ctx, dial, &sink{}, fastOpts(), &Stats{}) }()
	time.Sleep(100 * time.Millisecond)
	t0 := time.Now()
	cancel()
	select {
	case <-done:
		if time.Since(t0) > time.Second {
			t.Fatal("slow")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return")
	}
}

func TestResendStartWhenNoVideo(t *testing.T) {
	c := newFakeConn()
	var once sync.Once
	dial := func(ctx context.Context) (Conn, error) {
		var r Conn = newFakeConn()
		once.Do(func() { r = c })
		return r, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go Run(ctx, dial, &sink{}, fastOpts(), &Stats{})
	wait(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.cmds) >= 6 }) // 至少重发一轮
}
