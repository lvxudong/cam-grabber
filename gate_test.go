package main

import (
	"testing"

	"github.com/lvxudong/haima-grabber/tutk"
)

// 会话第一帧就是 P 帧时不能放行——否则后面的 P 帧全缺参考，
// 一直花到下一个 IDR。
func TestGateRejectsFirstPFrame(t *testing.T) {
	g := newFrameGate()
	accept, lost := g.check(tutk.Frame{FrameNo: 2, Key: false})
	if accept {
		t.Fatal("第一帧是 P 帧时不应放行")
	}
	if lost != 0 {
		t.Fatalf("不应计为丢帧，实际 %d", lost)
	}
}

// 第一帧是关键帧就正常放行。
func TestGateAcceptsFirstKeyFrame(t *testing.T) {
	g := newFrameGate()
	accept, _ := g.check(tutk.Frame{FrameNo: 1, Key: true})
	if !accept {
		t.Fatal("第一帧是关键帧时应放行")
	}
}

// 帧号连续时正常放行。
func TestGateContinuous(t *testing.T) {
	g := newFrameGate()
	g.check(tutk.Frame{FrameNo: 1, Key: true})
	for i := uint32(2); i <= 5; i++ {
		accept, lost := g.check(tutk.Frame{FrameNo: i})
		if !accept || lost != 0 {
			t.Fatalf("帧 %d 应放行且无丢帧，得到 accept=%v lost=%d", i, accept, lost)
		}
	}
}

// 跳号要计数，并且等到下一个关键帧才恢复。
func TestGateGapNeedsKeyframe(t *testing.T) {
	g := newFrameGate()
	g.check(tutk.Frame{FrameNo: 1, Key: true})

	accept, lost := g.check(tutk.Frame{FrameNo: 4})
	if accept {
		t.Fatal("跳号后不应放行")
	}
	if lost != 2 {
		t.Fatalf("应丢 2 帧，实际 %d", lost)
	}
	if accept, _ := g.check(tutk.Frame{FrameNo: 5}); accept {
		t.Fatal("关键帧未到，不应放行")
	}
	if accept, _ := g.check(tutk.Frame{FrameNo: 6, Key: true}); !accept {
		t.Fatal("关键帧到达后应放行")
	}
}

// 帧号倒退（重复帧或设备重置编号）不能回绕成天文数字。
func TestGateRegressNoOverflow(t *testing.T) {
	g := newFrameGate()
	g.check(tutk.Frame{FrameNo: 10, Key: true})

	accept, lost := g.check(tutk.Frame{FrameNo: 9})
	if accept {
		t.Fatal("帧号倒退应丢弃这一帧")
	}
	if lost != 0 {
		t.Fatalf("不应计为丢帧，实际 %d", lost)
	}
	if g.lost != 0 {
		t.Fatalf("累计丢帧应保持 0，实际 %d", g.lost)
	}
	if g.needKey {
		t.Fatal("单纯重复帧不应触发 resync")
	}

	// 之后正常帧仍能通过
	if accept, _ := g.check(tutk.Frame{FrameNo: 11}); !accept {
		t.Fatal("倒退之后的正常帧应放行")
	}
}

// 音频帧不参与视频连续性，也不放行。
func TestGateSkipsAudio(t *testing.T) {
	g := newFrameGate()
	g.check(tutk.Frame{FrameNo: 1, Key: true})

	accept, lost := g.check(tutk.Frame{FrameNo: 999, Audio: true})
	if accept || lost != 0 {
		t.Fatalf("音频帧应忽略，得到 accept=%v lost=%d", accept, lost)
	}
	// 视频帧号不受影响
	if accept, _ := g.check(tutk.Frame{FrameNo: 2}); !accept {
		t.Fatal("音频之后视频应继续放行")
	}
}
