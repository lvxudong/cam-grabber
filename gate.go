package main

import "github.com/lvxudong/haima-grabber/tutk"

// frameGate 判断一帧该不该放行，并统计丢帧。
//
// 丢帧检测放在消费端，是因为丢帧可能发生在任何一层：组装时丢分片、
// 重排缓冲跳包、或者接收队列满了被挤掉。最后这种情况在组装层完全看不到，
// 只有拿到帧号之后才能发现。
type frameGate struct {
	last    uint32
	seen    bool
	needKey bool // 默认为真：每一路视频都要从关键帧开始
	lost    int64
}

func newFrameGate() *frameGate {
	return &frameGate{needKey: true}
}

// check 返回这帧是否放行，以及因为跳号新发现的丢帧数。
func (g *frameGate) check(fr tutk.Frame) (accept bool, lost int64) {
	if fr.Audio {
		return false, 0 // 音频帧号独立编号，不参与视频连续性
	}

	if g.seen {
		switch d := int32(fr.FrameNo - g.last); {
		case d == 1:
			// 正常，继续
		case d <= 0:
			// 重复帧，或者设备重置了编号。丢掉这一帧，
			// 不计数也不进 resync——用 uint32 直接相减这里会回绕成天文数字。
			return false, 0
		default:
			lost = int64(d - 1)
			g.lost += lost
			g.needKey = true
		}
	}
	g.last = fr.FrameNo
	g.seen = true

	if fr.Key {
		g.needKey = false
	}
	if g.needKey {
		return false, lost
	}
	return true, lost
}
