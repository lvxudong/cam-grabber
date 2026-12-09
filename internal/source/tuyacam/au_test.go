package tuyacam

import (
	"bytes"
	"testing"
)

// nal 造一个 HEVC NALU。typ 是 NAL 类型，body 是载荷。
// firstSlice 为真时把 slice 头的最高位置 1。
func nal(typ byte, firstSlice bool, body ...byte) []byte {
	n := make([]byte, 2+len(body))
	n[0] = typ << 1 // F=0, LayerId=0
	n[1] = 0x01
	copy(n[2:], body)
	if firstSlice && len(n) > 2 {
		n[2] |= 0x80
	}
	return n
}

// fu 把一个 NALU 切成 FU 分片，每片 fragSize 字节。
func fu(n []byte, fragSize int) [][]byte {
	typ := (n[0] >> 1) & 0x3f
	var out [][]byte
	data := n[2:]
	for i := 0; i < len(data); i += fragSize {
		end := i + fragSize
		if end > len(data) {
			end = len(data)
		}
		head := byte(typ)
		if i == 0 {
			head |= 0x80 // S
		}
		if end == len(data) {
			head |= 0x40 // E
		}
		// FU 的 NALU 类型字段是 49，内层类型放在 FU 头里
		p := []byte{nalTypeFragUnit << 1, n[1], head}
		p = append(p, data[i:end]...)
		out = append(out, p)
	}
	return out
}

func pushAll(a *Assembler, payloads [][]byte, ts uint64) []*AU {
	var got []*AU
	for _, p := range payloads {
		if au := a.Push(p, ts); au != nil {
			got = append(got, au)
		}
	}
	return got
}

// 一帧由参数集 + 两个 slice 组成，每个 slice 都是 FU 分片。
//
// 这是这台设备的真实结构：一帧 4K 画面被切成 2 个 slice，
// 第二个 slice 的 first_slice 标志是 0，不能当成新的一帧。
func TestTwoSlicesOneFrame(t *testing.T) {
	st := &SourceStats{}
	a := NewAssembler(st)
	var payloads [][]byte
	payloads = append(payloads, nal(nalTypeVPS, false, 1, 2, 3))
	payloads = append(payloads, nal(nalTypeSPS, false, 4, 5, 6))
	payloads = append(payloads, nal(nalTypePPS, false, 7, 8, 9))

	// 载荷首字节的 bit7 是 first_slice_segment_in_pic_flag，
	// 填充值必须让 bit7 为 0，否则两个 slice 都会被当成新的一帧。
	s1 := nal(nalTypeIDR, true, bytes.Repeat([]byte{0x2a}, 100)...)
	s2 := nal(nalTypeIDR, false, bytes.Repeat([]byte{0x3b}, 100)...)
	payloads = append(payloads, fu(s1, 40)...)
	payloads = append(payloads, fu(s2, 40)...)

	got := pushAll(a, payloads, 1000)
	if len(got) != 0 {
		t.Fatalf("帧还没结束就输出了 %d 个 AU", len(got))
	}

	// 下一帧的第一个 slice 到来说明上一帧结束了
	next := nal(nalTypeIDR2-16, true, 0x11) // 类型 3，非 IRAP 的 slice
	if au := a.Push(next, 1080); au == nil {
		t.Fatal("应当输出上一帧")
	} else {
		if !au.Key {
			t.Fatal("这一帧应当是关键帧")
		}
		// 参数集 3 个 + 2 个 slice = 5 个 NALU
		if len(au.NALUs) != 5 {
			t.Fatalf("应为 5 个 NALU（3 参数集 + 2 slice），得到 %d", len(au.NALUs))
		}
		// s1 的首字节被 first_slice 位置过 1，比对时要用实际数据
		want := append(append([]byte{}, s1[2:]...), s2[2:]...)
		var gotBody []byte
		for _, n := range au.NALUs[3:] {
			gotBody = append(gotBody, n[2:]...)
		}
		if !bytes.Equal(gotBody, want) {
			t.Fatalf("两个 slice 的数据不对：期望 %d 字节，得到 %d 字节", len(want), len(gotBody))
		}
	}
}

// 单个 NALU（非 FU）的 P 帧也要正确处理。
func TestSingleNALUPFrame(t *testing.T) {
	st := &SourceStats{}
	a := NewAssembler(st)
	a.Push(nal(nalTypeVPS, false, 1), 100)
	a.Push(nal(nalTypeIDR, true, 0x22), 100)
	// P 帧的第一个 slice 到达，说明 IDR 那一帧结束了
	first := a.Push(nal(3, true, 0x33), 180)
	if first == nil {
		t.Fatal("P 帧到达时应当输出 IDR 那一帧")
	}
	if !first.Key {
		t.Fatal("IDR 那一帧应当是关键帧")
	}
	if len(first.NALUs) != 2 {
		t.Fatalf("IDR 帧应为 2 个 NALU（VPS + IDR），得到 %d", len(first.NALUs))
	}
	if first.TS != 100 {
		t.Fatalf("IDR 帧的时间戳应为 100，得到 %d", first.TS)
	}
	// Flush 取出还没结束的 P 帧
	au := a.Flush()
	if au == nil || au.Key {
		t.Fatalf("应输出一个非关键帧，得到 %+v", au)
	}
	if len(au.NALUs) != 1 {
		t.Fatalf("P 帧应为 1 个 NALU，得到 %d", len(au.NALUs))
	}
	if au.TS != 180 {
		t.Fatalf("时间戳应取画面帧的 180，得到 %d", au.TS)
	}
}

// AP 聚合包要拆开。
func TestAggregationPacket(t *testing.T) {
	st := &SourceStats{}
	a := NewAssembler(st)
	n1 := nal(nalTypeVPS, false, 1)
	n2 := nal(nalTypeSPS, false, 2)
	ap := []byte{nalTypeAggregation << 1, n1[1]} // 类型 48

	ap = append(ap, byte(len(n1)>>8), byte(len(n1)))
	ap = append(ap, n1...)
	ap = append(ap, byte(len(n2)>>8), byte(len(n2)))
	ap = append(ap, n2...)

	a.Push(ap, 100)
	a.Push(nal(nalTypeIDR, true, 0x44), 100)
	au := a.Flush()
	if au == nil {
		t.Fatal("应当输出一帧")
	}
	if len(au.NALUs) != 3 {
		t.Fatalf("AP 拆出 2 个 + IDR 1 个 = 3，得到 %d", len(au.NALUs))
	}
}

// AUD 和 SEI 要丢弃并计数。
func TestAUDAndSEIDropped(t *testing.T) {
	st := &SourceStats{}
	a := NewAssembler(st)
	a.Push(nal(nalTypeAUD, false, 1), 100)
	a.Push(nal(nalTypeSEI, false, 2), 100)
	a.Push(nal(nalTypeIDR, true, 0x55), 100)
	a.Flush()
	if st.AUDDropped.Load() != 1 {
		t.Fatalf("AUD 应丢弃 1 个，得到 %d", st.AUDDropped.Load())
	}
	if st.SEIDropped.Load() != 1 {
		t.Fatalf("SEI 应丢弃 1 个，得到 %d", st.SEIDropped.Load())
	}
}

// FU 缺首片要计数，不能拼出半截 NALU。
func TestFUIncomplete(t *testing.T) {
	st := &SourceStats{}
	a := NewAssembler(st)
	body := nal(nalTypeIDR, true, bytes.Repeat([]byte{0x66}, 100)...)
	parts := fu(body, 40)
	// 跳过第一个分片
	for _, p := range parts[1:] {
		a.Push(p, 100)
	}
	if st.FUIncomplete.Load() == 0 {
		t.Fatal("缺首片应当计数")
	}
}

// AnnexB 输出每个 NALU 前带起始码。
func TestAnnexB(t *testing.T) {
	au := &AU{NALUs: [][]byte{{1, 2}, {3}}}
	got := au.AnnexB()
	want := []byte{0, 0, 0, 1, 1, 2, 0, 0, 0, 1, 3}
	if !bytes.Equal(got, want) {
		t.Fatalf("AnnexB 输出不对：%v", got)
	}
}

// 只有参数集没有画面时，Flush 要计数并返回 nil。
func TestFlushWithoutVCL(t *testing.T) {
	st := &SourceStats{}
	a := NewAssembler(st)
	a.Push(nal(nalTypeVPS, false, 1), 100)
	au := a.Flush()
	if au != nil {
		t.Fatalf("没有画面 NALU 时不应输出帧，得到 %+v", au)
	}
	if st.NoVCL.Load() != 1 {
		t.Fatalf("应计数 1 次 NoVCL，得到 %d", st.NoVCL.Load())
	}
}

// AP 包里装着 VPS/SPS/PPS 时，碰到帧边界不能提前返回，
// 否则后面的参数集会丢，下一个 IDR 就缺参数集。
func TestAPParamsNotDroppedAtBoundary(t *testing.T) {
	st := &SourceStats{}
	a := NewAssembler(st)

	// 第一帧：IDR
	a.Push(nal(nalTypeIDR, true, 0x11), 100)

	// 第二帧的参数集打成 AP 包，它同时会触发上一帧输出
	vps := nal(nalTypeVPS, false, 1)
	sps := nal(nalTypeSPS, false, 2)
	pps := nal(nalTypePPS, false, 3)
	ap := []byte{nalTypeAggregation << 1, vps[1]}
	for _, n := range [][]byte{vps, sps, pps} {
		ap = append(ap, byte(len(n)>>8), byte(len(n)))
		ap = append(ap, n...)
	}
	first := a.Push(ap, 180)
	if first == nil {
		t.Fatal("AP 包到达时应当输出上一帧")
	}
	if !first.Key {
		t.Fatal("上一帧应当是关键帧")
	}

	// 第二帧的 IDR 到达
	a.Push(nal(nalTypeIDR, true, 0x22), 180)
	second := a.Flush()
	if second == nil {
		t.Fatal("应当输出第二帧")
	}
	// 参数集 3 个 + IDR 1 个 = 4 个。如果 AP 里的 SPS/PPS 被丢，
	// 这里只会剩 2 个。
	if len(second.NALUs) != 4 {
		t.Fatalf("第二帧应有 4 个 NALU（VPS+SPS+PPS+IDR），得到 %d", len(second.NALUs))
	}
}

// CRA(20) 和 BLA(16~18)、IDR_N_LP(21) 也算关键帧。
func TestIRAPTypesCountAsKey(t *testing.T) {
	for _, typ := range []byte{16, 17, 18, 19, 20, 21} {
		st := &SourceStats{}
		a := NewAssembler(st)
		a.Push(nal(typ, true, 0x11), 100)
		au := a.Flush()
		if au == nil {
			t.Fatalf("类型 %d 应当输出一帧", typ)
		}
		if !au.Key {
			t.Fatalf("类型 %d 应当标记为关键帧", typ)
		}
	}
	// 类型 3 不是 IRAP
	st := &SourceStats{}
	a := NewAssembler(st)
	a.Push(nal(3, true, 0x11), 100)
	if au := a.Flush(); au == nil || au.Key {
		t.Fatal("类型 3 不应标记为关键帧")
	}
}

// 丢弃计数要实时可见，不能等会话结束才汇总。
func TestDropCountersLive(t *testing.T) {
	st := &SourceStats{}
	a := NewAssembler(st)
	a.Push(nal(nalTypeAUD, false, 1), 100)
	a.Push(nal(nalTypeSEI, false, 2), 100)
	// 不调用 Flush、不结束会话，计数就应该已经能看到
	if st.AUDDropped.Load() != 1 {
		t.Fatalf("AUD 计数应立即可见，得到 %d", st.AUDDropped.Load())
	}
	if st.SEIDropped.Load() != 1 {
		t.Fatalf("SEI 计数应立即可见，得到 %d", st.SEIDropped.Load())
	}
}
