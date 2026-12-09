// Package timeline 把设备的毫秒时间戳映射成单调递增的输出时间轴。
//
// 设备时间戳有三个问题要处理：uint32 回绕、音视频交错时的几毫秒回退、
// 以及摄像头会话切换后设备时间重新从 0 开始。统一在这里解决，
// 音视频共用同一个 Clock，音画才不会漂。
//
// 设备时间戳本身是不均匀的（实测标准差 6.35ms，间隔在 44ms 和 55ms
// 两个峰之间跳），这是摄像头的正常表现，不做平滑——平滑会让音视频
// 对不齐，还会把真实丢帧掩盖掉。
package timeline

import (
	"math/rand"
	"time"
)

// Jump 是判定「设备时钟跳变」的阈值：设备时间自上次对齐以来的推进量，
// 和同一段墙钟的推进量相差超过这个值，就认为设备时钟跳了。
const Jump = 2 * time.Second

// Clock 把设备时间戳换算成输出时间轴上的位置。
//
// 不并发安全：只在推流协程里用，或者由调用方加锁。
type Clock struct {
	started bool

	lastDev  int64 // 展开后的设备时间（毫秒），已处理回绕
	lastOut  time.Duration
	lastWall time.Time // 上一帧的墙钟时间

	outBase   time.Duration
	devBase   int64
	alignWall time.Time // 上次对齐时的墙钟时间

	// Aligns 是累计重新对齐的次数。稳态流下应该只有 1 次（首帧建基准），
	// 每 2 秒涨一次说明跳变检测的基准又搞错了。
	Aligns uint64
}

// NewSession 在摄像头会话重新开始时调用。下一次 Map 会重新对齐，
// 保证输出时间轴在断开期间是「空白」的，不会因为设备时间重置而倒退。
func (c *Clock) NewSession() { c.started = false }

// Map 返回该设备时间戳在输出时间轴上的位置。
//
// now 由调用方传入，测试可以注入任意时间，不需要 sleep。
func (c *Clock) Map(devTS uint32, now time.Time) time.Duration {
	dev := int64(devTS)

	if !c.started {
		c.started = true
		c.lastDev = dev
		c.align(now)
		return c.lastOut
	}

	// 有符号差值：一条语句同时处理 uint32 回绕和交错时的轻微回退
	c.lastDev += int64(int32(uint32(dev) - uint32(c.lastDev)))
	dev = c.lastDev

	// 设备时间自上次对齐以来的推进量，和同一段墙钟的推进量对比。
	// 两边必须是同一个基准，都从上次对齐开始算——拿「自上次对齐的设备
	// 推进」去比「距上一帧的墙钟间隔」会每两秒误判一次跳变。
	devAdv := time.Duration(dev-c.devBase) * time.Millisecond
	wallAdv := now.Sub(c.alignWall)
	// 设备时间倒退（超过阈值）才算跳变。设备时间戳是毫秒精度，
	// 音视频交错时可能出现几毫秒的回退，那是正常的，不该重新对齐。
	if devAdv < -Jump || wallAdv < 0 || diff(devAdv, wallAdv) > Jump {
		c.align(now)
		return c.lastOut
	}

	out := c.outBase + time.Duration(dev-c.devBase)*time.Millisecond
	c.lastOut = out
	c.lastWall = now
	return out
}

// align 按墙钟把输出时间轴往前推，并把设备时间的基准点挪到当前。
func (c *Clock) align(now time.Time) {
	c.Aligns++
	if !c.lastWall.IsZero() {
		// 断开多久，输出时间轴上就空多久
		c.outBase = c.lastOut + now.Sub(c.lastWall)
	}
	c.devBase = c.lastDev
	c.lastWall = now
	c.alignWall = now
	c.lastOut = c.outBase
}

func diff(a, b time.Duration) time.Duration {
	if a > b {
		return a - b
	}
	return b - a
}

// RTP 把输出时间换算成 RTP 时间戳。
//
// 先拆成整秒和余数分别乘，避免 int64 溢出；base 是随机初值，
// 结果按 uint32 自然回绕。
func RTP(pts time.Duration, rate int, base uint32) uint32 {
	sec := int64(pts / time.Second)
	rem := int64(pts % time.Second)
	frac := rem * int64(rate) / int64(time.Second)
	return uint32(sec*int64(rate)+frac) + base
}

// RandBase 生成一个随机的时间戳基准。
func RandBase() uint32 { return rand.Uint32() }
