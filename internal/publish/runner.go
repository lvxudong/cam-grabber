package publish

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph265"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtplpcm"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
	"github.com/cenkalti/backoff/v4"

	"github.com/lvxudong/cam-grabber/internal/media"
	"github.com/lvxudong/cam-grabber/internal/timeline"
)

// queueDepth 是排队等推流的帧数。满了说明推流跟不上，丢帧并计数。
const queueDepth = 512

// Runner 维持一条到服务端的推流。
//
// Push 在摄像头读帧协程里调用，Run 是唯一的消费者，
// 所以写 RTP 不需要加锁。
// AudioSpec 描述推上去的音频轨。Codec 为 0 表示不推音频。
type AudioSpec struct {
	Codec    media.Codec // CodecPCMA 或 CodecL16
	Rate     int         // 采样率，比如 16000
	Channels int         // 声道数
}

// Runner 维持一条到服务端的推流。
type Runner struct {
	URL   string
	Clock *timeline.Clock
	Audio AudioSpec
	Logf  func(string, ...any)

	Opens   atomic.Uint64 // 建流次数
	Dropped atomic.Uint64 // 队列满丢弃的帧数

	once   sync.Once
	pushMu sync.Mutex // 保护 Clock 和入队顺序
	q      chan payload

	vBase, aBase uint32
	needKey      atomic.Bool

	// 每条轨道各自保证时间戳严格递增：设备时间戳是毫秒精度，
	// 连发两帧时会撞到同一个值，下游 muxer 会报 dts 重复。
	lastVPTS, lastAPTS time.Duration
	vPTSSeen, aPTSSeen bool
}

func (r *Runner) init() {
	r.once.Do(func() {
		r.q = make(chan payload, queueDepth)
		if r.Clock == nil {
			r.Clock = &timeline.Clock{}
		}
		if r.Logf == nil {
			r.Logf = log.Printf
		}
		r.vBase = timeline.RandBase()
		r.aBase = timeline.RandBase()
		r.needKey.Store(true)
	})
}

// SessionStart 在摄像头会话重新开始时调用，让时间轴重新对齐。
// 推流连接不动——下游不会因为摄像头重连而断开。
func (r *Runner) SessionStart() {
	r.init()
	// 和 Push 走同一把锁，保证「重置时钟」不会插在一次映射中间。
	r.pushMu.Lock()
	defer r.pushMu.Unlock()
	r.Clock.NewSession()
	// 新会话的时间轴从头开始，必须等一个关键帧才能继续推，
	// 否则第一帧是 P 帧的话下游解不出来。
	r.needKey.Store(true)
}

// Push 入队一帧。不阻塞：队列满就丢并计数，视频丢帧后等下一个关键帧。
func (r *Runner) Push(fr media.Frame) {
	r.init()

	// 涂鸦那边不同的 KCP 媒体通道会并发调用 Push。Clock.Map 会改共享的
	// 设备时间基准和上一帧时间，必须和时间戳计算、入队放在同一个有序
	// 操作里，否则音视频的时间戳会算错。
	r.pushMu.Lock()
	defer r.pushMu.Unlock()

	p := payload{fr: fr, pts: r.Clock.Map(fr.DevTS, time.Now())}
	if fr.Kind == media.Video {
		au, err := SplitAU(fr.Data)
		if err != nil {
			r.Logf("publish: 拆分 AU 失败: %v", err)
			return
		}
		p.au = au
	}

	select {
	case r.q <- p:
	default:
		r.Dropped.Add(1)
		if fr.Kind == media.Video {
			r.needKey.Store(true)
		}
	}
}

// Idle 等队列排空。回放工具在结束前调它，否则队列里剩下的帧会被
// ctx 取消一起丢掉。
func (r *Runner) Idle(ctx context.Context) {
	r.init()
	for {
		if len(r.q) == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// Run 消费队列直到 ctx 取消。
func (r *Runner) Run(ctx context.Context) error {
	r.init()

	bo := backoff.NewExponentialBackOff()
	bo.InitialInterval, bo.MaxInterval, bo.MaxElapsedTime = 3*time.Second, 60*time.Second, 0
	bo.Reset()

	var (
		c        *gortsplib.Client
		vMedia   *description.Media
		aMedia   *description.Media
		vEnc     *rtph265.Encoder
		aEnc     *rtplpcm.Encoder
		params   Params
		openedAt time.Time
		// ntpBase 是建流那一刻的墙钟，ptsBase 是那一刻对应的输出时间。
		// RTCP 的 NTP 字段用 ntpBase + (pts - ptsBase)：PTS 的绝对值可能是
		// 设备时间轴上的任意位置（比如已经跑了一小时），直接加会算出
		// 偏离本机时钟几小时的 NTP。
		ntpBase time.Time
		ptsBase time.Duration
	)

	closeStream := func() {
		if c != nil {
			c.Close()
			c = nil
			vMedia, aMedia, vEnc, aEnc = nil, nil, nil, nil
		}
	}
	defer closeStream()

	for {
		select {
		case <-ctx.Done():
			closeStream()
			return ctx.Err()
		case p := <-r.q:
			// 参数集变了要重建，否则下游用旧的参数集解新帧。
			// 检查放在建流之前：关掉旧流后同一个关键帧会走下面的建流分支，
			// 用新参数集重新推出去。原来放在后面加 continue 会把这个
			// 关键帧丢掉，结果永远等不到下一次重建。
			if c != nil && p.fr.Kind == media.Video && p.fr.Key {
				if ps, ok := ParamsFromAU(p.au); ok && !ps.Equal(params) {
					r.Logf("publish: 参数集变化，重建推流")
					closeStream()
				}
			}

			if c == nil {
				// 还没建流：只在关键帧处建，否则下游从 P 帧开始解不出来
				if p.fr.Kind != media.Video || !p.fr.Key {
					continue
				}
				ps, ok := ParamsFromAU(p.au)
				if !ok {
					r.Logf("publish: 关键帧缺少参数集，跳过")
					continue
				}
				nc, vm, am, err := r.open(ctx, ps)
				if err != nil {
					d := bo.NextBackOff()
					r.Logf("publish: 建流失败: %v，%v 后重试", err, d)
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-time.After(d):
					}
					continue
				}
				c, vMedia, aMedia, params = nc, vm, am, ps
				// 编码器建一次就复用，每帧新建既慢又会让分片序号从头开始
				var e1 error
				vEnc, e1 = vfOf(vMedia).CreateEncoder()
				if e1 != nil {
					r.Logf("publish: 建视频编码器失败: %v", e1)
					closeStream()
					continue
				}
				if aMedia != nil {
					var e2 error
					aEnc, e2 = audioEncoder(aMedia.Formats[0])
					if e2 != nil {
						r.Logf("publish: 建音频编码器失败: %v", e2)
						closeStream()
						continue
					}
				}
				openedAt = time.Now()
				ntpBase = openedAt
				r.lastVPTS, r.lastAPTS = 0, 0
				r.vPTSSeen, r.aPTSSeen = false, false
				ptsBase = p.pts
				r.Opens.Add(1)
				r.needKey.Store(false)
			}

			// 只有视频关键帧才能结束恢复状态。丢帧只影响视频，
			// 音频帧进来就把 needKey 清掉的话，紧跟的 P 帧会漏出去。
			if r.needKey.Load() {
				if p.fr.Kind != media.Video || !p.fr.Key {
					continue
				}
				r.needKey.Store(false)
			}

			if err := r.write(c, vMedia, aMedia, vEnc, aEnc, ntpBase, ptsBase, p); err != nil {
				var queueFull liberrors.ErrClientWriteQueueFull
				if errors.As(err, &queueFull) {
					// 队列满只是这一帧没写出去，连接本身是好的。
					// 关掉重连反而会让下游看到流断掉，所以只丢这一帧、
					// 等下一个关键帧。
					r.Dropped.Add(1)
					r.needKey.Store(true)
					continue
				}
				r.Logf("publish: 写包失败: %v", err)
				if time.Since(openedAt) > 60*time.Second {
					bo.Reset()
				}
				closeStream()
				r.needKey.Store(true)
			}
		}
	}
}

// open 建一条 RTSP RECORD 连接。
func (r *Runner) open(ctx context.Context, ps Params) (*gortsplib.Client, *description.Media, *description.Media, error) {
	vf := &format.H265{PayloadTyp: 96, VPS: ps.VPS, SPS: ps.SPS, PPS: ps.PPS}
	medias := []*description.Media{{Type: description.MediaTypeVideo, Formats: []format.Format{vf}}}
	var af format.Format
	if r.Audio.Codec != 0 {
		switch r.Audio.Codec {
		case media.CodecPCMA:
			af = &format.G711{PayloadTyp: 97, MULaw: false, SampleRate: r.Audio.Rate, ChannelCount: r.Audio.Channels}
		case media.CodecL16:
			af = &format.LPCM{PayloadTyp: 97, BitDepth: 16, SampleRate: r.Audio.Rate, ChannelCount: r.Audio.Channels}
		default:
			return nil, nil, nil, fmt.Errorf("publish: 不支持的音频编码 %v", r.Audio.Codec)
		}
		medias = append(medias, &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{af}})
	}

	c := &gortsplib.Client{
		// 4K 的一个 IDR 有 340KB，会切成 240 多个 RTP 包，而默认队列只有
		// 256 个，一个 IDR 就能把队列打满。满了之后每个包都写失败，
		// 于是整条推流被判定为断开、重连，下游看到的就是流一直断。
		WriteQueueSize: 4096,
	}
	if err := c.StartRecording(r.URL, &description.Session{Medias: medias}); err != nil {
		return nil, nil, nil, err
	}

	vm := medias[0]
	var am *description.Media
	if len(medias) > 1 {
		am = medias[1]
	}
	return c, vm, am, nil
}

func vfOf(m *description.Media) *format.H265 { return m.Formats[0].(*format.H265) }

// audioEncoder 按 format 的具体类型取出编码器。
// G.711 和 L16 的 CreateEncoder 都返回 *rtplpcm.Encoder，所以类型不用变。
func audioEncoder(f format.Format) (*rtplpcm.Encoder, error) {
	switch v := f.(type) {
	case *format.G711:
		return v.CreateEncoder()
	case *format.LPCM:
		return v.CreateEncoder()
	}
	return nil, fmt.Errorf("publish: 不支持的音频格式 %T", f)
}

// write 把一帧写成 RTP 包。
// nextPTS 保证同一条轨道的时间戳严格递增。
func nextPTS(last *time.Duration, seen *bool, pts time.Duration) time.Duration {
	if *seen && pts <= *last {
		pts = *last + time.Millisecond
	}
	*last, *seen = pts, true
	return pts
}

func (r *Runner) write(c *gortsplib.Client, vMedia, aMedia *description.Media,
	vEnc *rtph265.Encoder, aEnc *rtplpcm.Encoder, ntpBase time.Time, ptsBase time.Duration, p payload) error {
	switch p.fr.Kind {
	case media.Video:
		p.pts = nextPTS(&r.lastVPTS, &r.vPTSSeen, p.pts)
		pkts, err := vEnc.Encode(p.au)
		if err != nil {
			return err
		}
		for _, pkt := range pkts {
			pkt.Timestamp += timeline.RTP(p.pts, 90000, r.vBase)
			if err := c.WritePacketRTPWithNTP(vMedia, pkt, ntpBase.Add(p.pts-ptsBase)); err != nil {
				return err
			}
		}
	case media.Audio:
		if aMedia == nil {
			return nil
		}
		p.pts = nextPTS(&r.lastAPTS, &r.aPTSSeen, p.pts)
		pkts, err := aEnc.Encode(p.fr.Data)
		if err != nil {
			return err
		}
		for _, pkt := range pkts {
			pkt.Timestamp += timeline.RTP(p.pts, r.Audio.Rate, r.aBase)
			if err := c.WritePacketRTPWithNTP(aMedia, pkt, ntpBase.Add(p.pts-ptsBase)); err != nil {
				return err
			}
		}
	}
	return nil
}
