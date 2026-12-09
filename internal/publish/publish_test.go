package publish

import (
	"sync"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"

	"github.com/lvxudong/cam-grabber/internal/media"
)

// 真实的 Annex-B 关键帧：VPS + SPS + PPS + IDR。
func realKeyAU() []byte {
	return concat(
		startCode(), []byte{0x40, 0x01, 0x0c, 0x01, 0xff, 0xff, 0x21, 0x40, 0x00, 0x00, 0x03, 0x00, 0x90},
		startCode(), []byte{0x42, 0x01, 0x01, 0x21, 0x40, 0x00, 0x00, 0x03, 0x00, 0x90, 0xa0, 0x01, 0x40},
		startCode(), []byte{0x44, 0x01, 0xc0, 0xf7, 0xc0, 0xe6, 0xd9},
		startCode(), []byte{0x26, 0x01, 0xac, 0x63, 0xc8, 0x8d, 0x7e},
	)
}

// 一个普通 P 帧 AU。
func realPAU() []byte {
	return concat(startCode(), []byte{0x02, 0x01, 0xd0, 0x04, 0x11, 0x22, 0x33})
}

func startCode() []byte { return []byte{0, 0, 0, 1} }

func concat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func TestSplitAU(t *testing.T) {
	au, err := SplitAU(realKeyAU())
	if err != nil {
		t.Fatalf("SplitAU: %v", err)
	}
	if len(au) != 4 {
		t.Fatalf("应拆出 4 个 NALU，得到 %d", len(au))
	}
	// 拆出来的 NALU 不带起始码
	for i, n := range au {
		if len(n) >= 4 && n[0] == 0 && n[1] == 0 && n[2] == 0 && n[3] == 1 {
			t.Fatalf("第 %d 个 NALU 仍带起始码", i)
		}
	}
}

func TestParamsFromAU(t *testing.T) {
	au, err := SplitAU(realKeyAU())
	if err != nil {
		t.Fatalf("SplitAU: %v", err)
	}
	p, ok := ParamsFromAU(au)
	if !ok {
		t.Fatal("关键帧应能取出完整参数集")
	}
	if h265.NALUType((p.VPS[0]>>1)&0x3f) != h265.NALUType_VPS_NUT {
		t.Fatalf("VPS 类型不对: %d", (p.VPS[0]>>1)&0x3f)
	}
	if h265.NALUType((p.SPS[0]>>1)&0x3f) != h265.NALUType_SPS_NUT {
		t.Fatalf("SPS 类型不对: %d", (p.SPS[0]>>1)&0x3f)
	}
	if h265.NALUType((p.PPS[0]>>1)&0x3f) != h265.NALUType_PPS_NUT {
		t.Fatalf("PPS 类型不对: %d", (p.PPS[0]>>1)&0x3f)
	}
}

// 参数集不全时 ParamsFromAU 应返回 false。
func TestParamsFromAUIncomplete(t *testing.T) {
	au, err := SplitAU(realPAU())
	if err != nil {
		t.Fatalf("SplitAU: %v", err)
	}
	if _, ok := ParamsFromAU(au); ok {
		t.Fatal("P 帧里没有参数集，应返回 false")
	}
}

func TestParamsEqual(t *testing.T) {
	au, _ := SplitAU(realKeyAU())
	p, ok := ParamsFromAU(au)
	if !ok {
		t.Fatal("应能取出参数集")
	}
	q := Params{VPS: p.VPS, SPS: p.SPS, PPS: p.PPS}
	if !p.Equal(q) {
		t.Fatal("相同参数集应相等")
	}
	q.PPS = append([]byte{}, p.PPS...)
	q.PPS[len(q.PPS)-1] ^= 0xff
	if p.Equal(q) {
		t.Fatal("不同的参数集不应相等")
	}
}

// nextPTS 保证同一条轨道严格递增：设备时间戳毫秒截断后可能撞车。
func TestNextPTS(t *testing.T) {
	var last time.Duration
	var seen bool

	if got := nextPTS(&last, &seen, 50*time.Millisecond); got != 50*time.Millisecond {
		t.Fatalf("第一帧应原样返回，得到 %v", got)
	}
	// 同一毫秒的两帧
	if got := nextPTS(&last, &seen, 50*time.Millisecond); got != 51*time.Millisecond {
		t.Fatalf("撞车时应 +1ms，得到 %v", got)
	}
	// 倒退也要抬起来
	if got := nextPTS(&last, &seen, 40*time.Millisecond); got != 52*time.Millisecond {
		t.Fatalf("倒退时应抬到 52ms，得到 %v", got)
	}
	// 正常情况下不干预
	if got := nextPTS(&last, &seen, 100*time.Millisecond); got != 100*time.Millisecond {
		t.Fatalf("正常前进应原样返回，得到 %v", got)
	}
}

// 视频和音频各自独立递增：一个轨道的撞车不应影响另一个。
func TestNextPTSPerTrack(t *testing.T) {
	var vl, al time.Duration
	var vs, as bool
	nextPTS(&vl, &vs, 100*time.Millisecond)
	nextPTS(&al, &as, 100*time.Millisecond)
	// 视频撞车推到 101，音频不受影响
	if got := nextPTS(&vl, &vs, 100*time.Millisecond); got != 101*time.Millisecond {
		t.Fatalf("视频应推到 101ms，得到 %v", got)
	}
	if got := nextPTS(&al, &as, 110*time.Millisecond); got != 110*time.Millisecond {
		t.Fatalf("音频应保持 110ms，得到 %v", got)
	}
}

// 并发调用 Push 不能有数据竞争。
//
// 涂鸦那边不同的 KCP 媒体通道会同时回调，音视频帧会并发进来。
// 每个回调都要调 Clock.Map，而 Map 会改共享的设备时间基准。
func TestConcurrentPushNoRace(t *testing.T) {
	r := &Runner{Logf: t.Logf}
	r.init()

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				if g%2 == 0 {
					r.Push(media.Frame{
						Kind: media.Video, Codec: media.CodecH265,
						Key: i == 0, FrameNo: uint32(i), DevTS: uint32(1000 + i*50),
						Data: realKeyAU(),
					})
				} else {
					r.Push(media.Frame{
						Kind: media.Audio, Codec: media.CodecL16,
						DevTS: uint32(1000 + i*16), Data: make([]byte, 512),
					})
				}
			}
		}(g)
	}

	// 同时重置时钟，模拟摄像头会话重连
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			r.SessionStart()
			time.Sleep(time.Millisecond)
		}
	}()

	wg.Wait()
}
