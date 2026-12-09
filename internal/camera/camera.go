// Package camera 维持摄像头会话：建立、START、读帧、按帧号检测丢帧、断线退避重连。
package camera

import (
	"context"
	"errors"
	"log"
	"sync/atomic"
	"time"

	"github.com/cenkalti/backoff/v4"

	"github.com/lvxudong/haima-grabber/internal/gate"
	"github.com/lvxudong/haima-grabber/internal/media"
)

// Conn 是一次摄像头会话需要的最小接口（tutk.Conn 实现它；测试用假实现）。
type Conn interface {
	ReadFrame() (media.Frame, error)
	SendCommand(ctrlType uint32, data []byte) error
	Close() error
}

// Dialer 建立一次会话。
type Dialer func(ctx context.Context) (Conn, error)

// Sink 接收帧（publish.Runner 实现它）。
type Sink interface {
	SessionStart()
	Push(media.Frame)
}

type Options struct {
	StartCmds    []Cmd         // START 序列
	ResendAfter  time.Duration // 没视频多久重发 START，默认 3s
	IdleTimeout  time.Duration // 没视频多久判定会话死亡，默认 10s
	HealthyAfter time.Duration // 会话跑满多久重置退避，默认 60s
	NewBackOff   func() backoff.BackOff
	Logf         func(string, ...any)
}

type Cmd struct {
	ID   uint32
	Data []byte
}

// DefaultStart 是本设备的 START 序列。
var DefaultStart = []Cmd{{255, make([]byte, 2)}, {511, make([]byte, 8)}, {768, make([]byte, 8)}}

// Stats 供日志与排障。
type Stats struct {
	Sessions, VideoLost, VideoDup, VideoSkipped atomic.Uint64
}

func (o *Options) defaults() {
	if o.StartCmds == nil {
		o.StartCmds = DefaultStart
	}
	if o.ResendAfter == 0 {
		o.ResendAfter = 3 * time.Second
	}
	if o.IdleTimeout == 0 {
		o.IdleTimeout = 10 * time.Second
	}
	if o.HealthyAfter == 0 {
		o.HealthyAfter = 60 * time.Second
	}
	if o.NewBackOff == nil {
		o.NewBackOff = func() backoff.BackOff {
			b := backoff.NewExponentialBackOff()
			b.InitialInterval, b.MaxInterval, b.MaxElapsedTime = 3*time.Second, 60*time.Second, 0
			b.Reset()
			return b
		}
	}
	if o.Logf == nil {
		o.Logf = log.Printf
	}
}

// Run 永久运行直到 ctx 取消。
func Run(ctx context.Context, dial Dialer, sink Sink, opt Options, st *Stats) error {
	opt.defaults()
	bo := opt.NewBackOff()
	for {
		started := time.Now()
		err := session(ctx, dial, sink, opt, st)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Since(started) > opt.HealthyAfter {
			bo.Reset()
		}
		d := bo.NextBackOff()
		opt.Logf("camera: 会话结束：%v，%v 后重连", err, d)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
		}
	}
}

var errIdle = errors.New("camera: no video")

func session(ctx context.Context, dial Dialer, sink Sink, opt Options, st *Stats) error {
	c, err := dial(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()

	if err := sendStart(c, opt.StartCmds); err != nil {
		return err
	}
	st.Sessions.Add(1)
	sink.SessionStart()

	var lastVideo atomic.Int64
	lastVideo.Store(time.Now().UnixNano())
	var idle atomic.Bool
	done := make(chan struct{})
	defer close(done)
	go func() { // 看门狗 + START 重发
		t := time.NewTicker(time.Second)
		defer t.Stop()
		resent := 0
		for {
			select {
			case <-done:
				return
			case <-t.C:
				since := time.Since(time.Unix(0, lastVideo.Load()))
				if since > opt.IdleTimeout {
					idle.Store(true)
					c.Close()
					return
				}
				if since > opt.ResendAfter*time.Duration(resent+1) && resent < 3 {
					resent++
					opt.Logf("camera: %v 没有视频，重发 START（第 %d 次）", since.Round(time.Second), resent)
					_ = sendStart(c, opt.StartCmds)
				}
			}
		}
	}()

	g := gate.New()
	defer func() {
		st.VideoLost.Add(g.Lost)
		st.VideoDup.Add(g.Dup)
		st.VideoSkipped.Add(g.Skipped)
	}()
	for {
		f, err := c.ReadFrame()
		if err != nil {
			if idle.Load() {
				return errIdle
			}
			return err
		}
		if f.Kind == media.Video {
			lastVideo.Store(time.Now().UnixNano())
			lost := g.Lost
			if !g.Video(f.FrameNo, f.Key) {
				if g.Lost != lost {
					opt.Logf("camera: 视频帧号跳变，丢 %d 帧，等待关键帧", g.Lost-lost)
				}
				continue
			}
		}
		sink.Push(f)
	}
}

func sendStart(c Conn, cmds []Cmd) error {
	for _, cmd := range cmds {
		if err := c.SendCommand(cmd.ID, cmd.Data); err != nil {
			return err
		}
	}
	return nil
}
