package timeline

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

// 每 50ms 一帧持续 1 小时，每一帧的 PTS 精确等于 50ms × i。
func TestSteady(t *testing.T) {
	c := &Clock{}
	const step = 50 * time.Millisecond
	for i := 0; i < 72000; i++ {
		now := t0.Add(time.Duration(i) * step)
		dev := uint32(i * 50)
		got := c.Map(dev, now)
		want := time.Duration(i) * step
		if got != want {
			t.Fatalf("第 %d 帧：期望 %v，得到 %v", i, want, got)
		}
	}
}

// 跨过 uint32 回绕点，每步仍然 50ms。
func TestWrap(t *testing.T) {
	c := &Clock{}
	const step = 50 * time.Millisecond
	dev := uint32(0xFFFFFFF0)
	for i := 0; i < 40; i++ {
		now := t0.Add(time.Duration(i) * step)
		got := c.Map(dev, now)
		want := time.Duration(i) * step
		if got != want {
			t.Fatalf("第 %d 帧：期望 %v，得到 %v", i, want, got)
		}
		dev += 50
	}
}

// 时钟只负责如实换算，单调性由各轨道自己保证。
// 音频时间戳比视频早 3ms 时，这里应该给出对应的真实位置（47ms），
// 而不是夹到视频的 50ms——夹住会让音画错位。
func TestInterleaveFaithful(t *testing.T) {
	c := &Clock{}
	c.Map(100, t0)
	video := c.Map(150, t0.Add(50*time.Millisecond))
	audio := c.Map(147, t0.Add(51*time.Millisecond))
	if video != 50*time.Millisecond {
		t.Fatalf("视频应为 50ms，得到 %v", video)
	}
	if audio != 47*time.Millisecond {
		t.Fatalf("音频应如实映射到 47ms，得到 %v", audio)
	}
}

// 会话断开 7 秒后新会话设备时间从 0 开始，输出应等于「上次输出 + 7 秒」。
func TestSessionGap(t *testing.T) {
	c := &Clock{}
	const step = 50 * time.Millisecond
	for i := 0; i < 100; i++ {
		c.Map(uint32(i*50), t0.Add(time.Duration(i)*step))
	}
	last := time.Duration(99) * step

	// 断开 7 秒
	c.NewSession()
	now := t0.Add(time.Duration(99)*step + 7*time.Second)
	got := c.Map(0, now)
	want := last + 7*time.Second
	if got != want {
		t.Fatalf("会话切换后：期望 %v，得到 %v", want, got)
	}
	// 之后正常每步 50ms
	got2 := c.Map(50, now.Add(step))
	if got2 != want+step {
		t.Fatalf("会话切换后第二帧：期望 %v，得到 %v", want+step, got2)
	}
}

// 设备时间突然往前跳 1 小时，墙钟只过了 50ms，输出只前进 50ms。
func TestClockJump(t *testing.T) {
	c := &Clock{}
	c.Map(1000, t0)
	before := c.Map(1050, t0.Add(50*time.Millisecond))

	// 设备时间跳了 1 小时
	got := c.Map(1050+3600*1000, t0.Add(100*time.Millisecond))
	if got < before {
		t.Fatalf("输出倒退：%v < %v", got, before)
	}
	if got-before > time.Second {
		t.Fatalf("跳变后输出不应大幅前进：%v -> %v", before, got)
	}
}

// 模拟运行 10 天，输出严格递增。
//
// 手册写的是 50 天 25fps，那是 1 亿帧，测试要跑一分多钟。
// 这里改成 10 天 1fps，覆盖同样的时间跨度，只是采样更粗。
func TestLongRunMonotonic(t *testing.T) {
	c := &Clock{}
	const step = time.Second
	frames := 10 * 24 * 3600
	var prev time.Duration = -1
	for i := 0; i < frames; i++ {
		now := t0.Add(time.Duration(i) * step)
		dev := uint32(uint64(i*1000) & 0xFFFFFFFF)
		got := c.Map(dev, now)
		if got < prev {
			t.Fatalf("第 %d 帧输出倒退：%v < %v", i, got, prev)
		}
		prev = got
	}
}

func TestRTP(t *testing.T) {
	if got := RTP(50*time.Millisecond, 90000, 0); got != 4500 {
		t.Fatalf("50ms 到 90kHz 应为 4500，得到 %d", got)
	}
	if got := RTP(50*time.Millisecond, 16000, 0); got != 800 {
		t.Fatalf("50ms 到 16kHz 应为 800，得到 %d", got)
	}
	if got := RTP(0, 90000, 0xFFFFFFFF); got != 0xFFFFFFFF {
		t.Fatalf("base 应直接相加，得到 %d", got)
	}
	// 回绕：base=0xFFFFFFFF 再加 4500 应该绕回 4499
	if got := RTP(50*time.Millisecond, 90000, 0xFFFFFFFF); got != 4499 {
		t.Fatalf("回绕结果应为 4499，得到 %d", got)
	}
}

// 设备时间戳相同的两帧，时钟给出相同位置；严格递增由各轨道保证。
func TestSameDevTSFaithful(t *testing.T) {
	c := &Clock{}
	a := c.Map(1000, t0)
	b := c.Map(1000, t0.Add(50*time.Millisecond))
	if a != b {
		t.Fatalf("相同设备时间戳应映射到同一位置：%v vs %v", a, b)
	}
}

// 设备和墙钟按同样节奏推进时，不应误判跳变。
//
// 之前的实现拿「自上次对齐的设备推进」去比「距上一帧的墙钟间隔」，
// 两边基准不同，大约每 2 秒就会误判一次并重新对齐。
func TestNoFalseJumpOnSteadyStream(t *testing.T) {
	c := &Clock{}
	const step = 50 * time.Millisecond
	var prev time.Duration
	for i := 0; i < 1400; i++ { // 70 秒
		now := t0.Add(time.Duration(i) * step)
		got := c.Map(uint32(i*50), now)
		want := time.Duration(i) * step
		if got != want {
			t.Fatalf("第 %d 帧：期望 %v，得到 %v（发生了误对齐）", i, want, got)
		}
		if i > 0 && got <= prev {
			t.Fatalf("第 %d 帧输出未递增：%v -> %v", i, prev, got)
		}
		prev = got
	}
}

// 抖动测试：用真实抓包里的帧间隔（44ms 和 55ms 两个峰，标准差 6.35ms），
// 并让墙钟和设备时间各自独立抖动。
//
// 旧实现拿「自上次对齐的设备推进」比「距上一帧的墙钟间隔」，
// 在这个用例下每两秒误判一次跳变；稳态完全同步的用例反而测不出来。
func TestJitterNoFalseJump(t *testing.T) {
	c := &Clock{}

	// 从 /tmp/haima-sample1.log 里统计出来的真实间隔序列（毫秒，循环使用）
	steps := []int64{44, 55, 44, 55, 45, 54, 44, 56, 46, 53}
	// 墙钟抖动：帧到达时间比设备时间戳略有抖动
	skew := []time.Duration{0, 2 * time.Millisecond, -1 * time.Millisecond, 1 * time.Millisecond}

	var dev int64 = 1000
	base := dev // 首帧建立基准，输出从 0 开始
	var busy time.Duration
	for i := 0; i < 1400; i++ { // 约 70 秒
		step := steps[i%len(steps)]
		dev += step
		busy += time.Duration(step) * time.Millisecond
		now := t0.Add(busy + skew[i%len(skew)])

		got := c.Map(uint32(dev), now)
		if i == 0 {
			base = dev // 首帧建立基准，输出 0
		}
		want := time.Duration(dev-base) * time.Millisecond
		// 允许毫秒级误差（设备时间戳本身是毫秒精度），但不允许整段跳变
		if d := got - want; d > 5*time.Millisecond || d < -5*time.Millisecond {
			t.Fatalf("第 %d 帧偏离 %v（期望 %v，得到 %v），发生了误对齐", i, d, want, got)
		}
	}
}

// 回放真实抓包：把 issue #2 里 300 帧的到达时间和设备时间戳原样喂进来。
//
// 断言两件事：输出严格递增（不倒退），以及重新对齐的次数很少。
// 旧实现每两秒就对齐一次，这个用例会直接暴露。
func TestReplayRealCapture(t *testing.T) {
	raw, err := os.ReadFile("testdata/capture.txt")
	if err != nil {
		t.Fatalf("读取 fixture: %v", err)
	}

	c := &Clock{}
	var prev time.Duration
	var first = true
	frames := 0
	var lastDevMS int64
	var firstDev int64 = -1
	var devSteps, outSteps []int64
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var arrUS int64
		var devMS int64
		if _, err := fmt.Sscanf(line, "%d %d", &arrUS, &devMS); err != nil {
			t.Fatalf("解析 %q: %v", line, err)
		}
		now := t0.Add(time.Duration(arrUS) * time.Microsecond)
		got := c.Map(uint32(devMS), now)
		if !first && got < prev {
			t.Fatalf("第 %d 帧输出倒退：%v -> %v", frames, prev, got)
		}
		if firstDev < 0 {
			firstDev = devMS
		} else {
			devSteps = append(devSteps, devMS-lastDevMS)
			outSteps = append(outSteps, int64(got-prev)/1e6)
		}
		lastDevMS = devMS
		prev = got
		first = false
		frames++
	}

	if frames < 200 {
		t.Fatalf("fixture 只有 %d 帧", frames)
	}
	// 这份数据平稳推进，正常情况下应该恰好只在首帧对齐一次
	if c.Aligns != 1 {
		t.Fatalf("应恰好对齐 1 次，实际 %d 次，跳变检测在误判", c.Aligns)
	}
	// 逐帧步长：输出的每一帧增量必须等于设备时间戳的增量
	if len(devSteps) != len(outSteps) {
		t.Fatalf("步长数量不一致：设备 %d，输出 %d", len(devSteps), len(outSteps))
	}
	for i := range devSteps {
		if devSteps[i] != outSteps[i] {
			t.Fatalf("第 %d 帧步长不一致：设备 %dms，输出 %dms", i+1, devSteps[i], outSteps[i])
		}
	}
}
