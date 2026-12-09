package tuyacam

import (
	"context"
	"fmt"
	"log"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cenkalti/backoff/v4"

	"github.com/lvxudong/cam-grabber/internal/discover"
	"github.com/lvxudong/cam-grabber/internal/media"
	"github.com/lvxudong/cam-grabber/internal/source"
	"github.com/lvxudong/cam-grabber/third_party/tuyalan"
)

// Config 是一次摄像头会话的配置。
type Config struct {
	// Client 是 lan 的连接配置。回调字段由本包填充，调用方不用设。
	Client lan.ClientConfig

	// IdleTimeout 是多长时间没收到视频就判定会话已死。
	// lan 内部的 mediaIdleTimeout 只要有音频就会被重置，覆盖不到
	// 「只有音频没有视频」这种情况，所以这里要有自己的看门狗。
	IdleTimeout time.Duration

	// HealthyAfter 是会话跑满多久才重置退避。
	HealthyAfter time.Duration

	// Locator 为 nil 时直接用 Client.IP（测试和过渡用）。
	Locator *discover.Locator

	// Version 返回本次会话该用的协议版本。发现结果里带了 version 字段，
	// 有了它就不用写死 3.5。返回 0 表示用 lan 的默认值。
	Version func() lan.Version

	// NewBackOff 便于测试替换。
	NewBackOff func() backoff.BackOff

	Logf func(string, ...any)
}

func (c *Config) defaults() {
	if c.IdleTimeout == 0 {
		c.IdleTimeout = 10 * time.Second
	}
	if c.HealthyAfter == 0 {
		c.HealthyAfter = 60 * time.Second
	}
	if c.NewBackOff == nil {
		c.NewBackOff = func() backoff.BackOff {
			b := backoff.NewExponentialBackOff()
			b.InitialInterval, b.MaxInterval, b.MaxElapsedTime = 3*time.Second, 60*time.Second, 0
			b.Reset()
			return b
		}
	}
	if c.Logf == nil {
		c.Logf = log.Printf
	}
}

// SourceStats 是会话层的累计统计。
//
// 组装器自己那套丢弃计数在 Assembler.Stats 里，会话结束时汇总到这里。
type SourceStats struct {
	Sessions    atomic.Uint64
	VideoAUs    atomic.Uint64
	AudioFrames atomic.Uint64

	AUDDropped     atomic.Uint64
	SEIDropped     atomic.Uint64
	FUIncomplete   atomic.Uint64
	UnknownDropped atomic.Uint64
	NoVCL          atomic.Uint64
	AudioDropped   atomic.Uint64
}

// client 是本包对 lan.Client 的最小依赖，便于测试替换。
type client interface {
	Start(ctx context.Context) error
	Close() error
}

// newClient 在测试里替换成假实现。
var newClient = func(c lan.ClientConfig) client { return lan.NewClient(c) }

var errIdle = fmt.Errorf("tuyacam: 没有视频")

// Run 一直跑到 ctx 取消。
func Run(ctx context.Context, cfg Config, sink source.Sink, st *SourceStats) error {
	cfg.defaults()
	bo := cfg.NewBackOff()
	for {
		started := time.Now()
		err := session(ctx, cfg, sink, st)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Since(started) > cfg.HealthyAfter {
			bo.Reset()
		}
		d := bo.NextBackOff()
		cfg.Logf("tuyacam: 会话结束：%v，%v 后重连", err, d)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
		}
	}
}

func session(ctx context.Context, cfg Config, sink source.Sink, st *SourceStats) error {
	asm := NewAssembler(st)
	var loc *discover.Locator
	var reportIP string
	var mu sync.Mutex // OnVideo 会被多个 consume 协程并发调用

	closed := make(chan error, 1)
	var closeOnce sync.Once
	notify := func(err error) {
		closeOnce.Do(func() {
			select {
			case closed <- err:
			default:
			}
		})
	}

	// OnVideo 会被多个 consume 协程并发调用，看门狗协程在另一边读，
	// 所以必须用原子变量，不能是普通 time.Time。
	var lastVideo atomic.Int64
	lastVideo.Store(time.Now().UnixNano())
	var frameNo atomic.Uint32
	var audioWarned atomic.Bool

	cc := cfg.Client
	if cfg.Locator != nil {
		ip, err := cfg.Locator.Locate(ctx)
		if err != nil {
			return err
		}
		cc.IP = ip.String()
		// 协议版本优先用发现结果，不再写死 3.5
		if cfg.Version != nil {
			if v := cfg.Version(); v != 0 {
				cc.Version = v
				cfg.Logf("tuyacam: 用发现到的协议版本 %s", v)
			}
		}
	}
	// 上报必须紧跟在 Start 之后：这个会话是常驻的，结束时几乎总是带着
	// 错误（OnClosed、看门狗超时、ctx 取消），用 defer 上报的话成功永远
	// 记不下来，last 一直是空的，每次重连都要重新发现。
	reportIP = cc.IP
	if cfg.Locator != nil && reportIP != "" {
		loc = cfg.Locator
	}
	cc.OnVideo = func(v *lan.VideoFrame) {
		mu.Lock()
		au := asm.Push(v.NAL, v.Timestamp)
		mu.Unlock()
		if au == nil {
			return
		}
		lastVideo.Store(time.Now().UnixNano())
		st.VideoAUs.Add(1)
		sink.Push(media.Frame{
			Kind:    media.Video,
			Codec:   media.CodecH265,
			Key:     au.Key,
			FrameNo: frameNo.Add(1),
			DevTS:   tsToMillis(au.TS),
			Data:    au.AnnexB(),
		})
	}

	cc.OnAudio = func(a *lan.AudioFrame) {
		if a.SampleRate != 16000 || a.Channels != 1 {
			st.AudioDropped.Add(1)
			if !audioWarned.Swap(true) {
				cfg.Logf("tuyacam: 音频参数不支持（%d Hz, %d 声道），丢弃", a.SampleRate, a.Channels)
			}
			return
		}
		st.AudioFrames.Add(1)
		sink.Push(media.Frame{
			Kind:  media.Audio,
			Codec: media.CodecL16,
			DevTS: tsToMillis(a.Timestamp),
			Data:  S16LEToBE(a.Samples),
		})
	}

	cc.OnClosed = func(err error) { notify(err) }

	// SessionStart 必须在 Start 之前：lan.Client.Start 返回之前就可能
	// 已经开始回调 OnVideo，顺序反了新会话第一帧会按旧时间轴算。
	sink.SessionStart()

	cli := newClient(cc)
	if err := cli.Start(ctx); err != nil {
		if loc != nil {
			loc.Report(net.ParseIP(reportIP), err)
		}
		return err
	}
	if loc != nil {
		loc.Report(net.ParseIP(reportIP), nil)
	}
	st.Sessions.Add(1)
	defer cli.Close()

	stop := context.AfterFunc(ctx, func() { cli.Close() })
	defer stop()

	done := make(chan struct{})
	defer close(done)
	go func() { // 看门狗
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				idle := time.Since(time.Unix(0, lastVideo.Load()))
				if idle > cfg.IdleTimeout {
					// lan 在 Close 之后不会再回调 OnClosed，所以自己通知
					notify(errIdle)
					cli.Close()
					return
				}
			}
		}
	}()

	var err error
	select {
	case err = <-closed:
	case <-ctx.Done():
		err = ctx.Err()
	}

	// 最后一个不完整的帧丢掉：下一个会话会重新开始时间轴。
	// 丢弃计数是实时累加到 st 的，这里不用汇总。
	mu.Lock()
	asm.Flush()
	mu.Unlock()

	return err
}
