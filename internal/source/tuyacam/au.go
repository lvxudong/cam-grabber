// Package tuyacam 把涂鸦 LAN 协议的媒体消息适配成通用帧。
package tuyacam

import "sync/atomic"

// HEVC NAL 类型。只列出组装器关心的几个。
const (
	nalTypeIRAPMin = 16 // BLA_W_LP
	nalTypeIDR     = 19
	nalTypeIDR2    = 20 // CRA
	nalTypeVPS     = 32
	nalTypeSPS     = 33
	nalTypePPS     = 34
	nalTypeAUD     = 35
	nalTypeSEI     = 39
	nalTypeSEI2    = 40

	nalTypeAggregation = 48 // AP
	nalTypeFragUnit    = 49 // FU
)

// AU 是一个完整的访问单元。
type AU struct {
	// TS 是这一帧的设备时间戳（毫秒）。
	TS uint64
	// Key 表示这一帧是随机接入点。
	Key bool
	// NALUs 是拆好、不带起始码的 NALU 列表，参数集在最前面。
	NALUs [][]byte
}

// AnnexB 把 NALU 列表拼成 Annex-B 字节流。
func (au *AU) AnnexB() []byte {
	n := 0
	for _, u := range au.NALUs {
		n += 4 + len(u)
	}
	out := make([]byte, 0, n)
	for _, u := range au.NALUs {
		out = append(out, 0, 0, 0, 1)
		out = append(out, u...)
	}
	return out
}

// Stats 统计组装过程中的丢弃，全部可观测。
type Stats struct {
	AUDDropped     atomic.Uint64 // AUD 被丢弃
	SEIDropped     atomic.Uint64 // 前缀 SEI 被丢弃
	FUIncomplete   atomic.Uint64 // FU 分片不连续
	UnknownDropped atomic.Uint64 // 不认识的 NAL 类型
	NoVCL          atomic.Uint64 // 只有参数集没有画面的 AU
}

// Assembler 把 RTP 载荷拼成访问单元。
//
// 帧边界按 H.265 的 first_slice_segment_in_pic_flag 判断，不能靠时间戳变化：
// 这台设备上同一个 IDR 的所有分片共享同一个时间戳，而一帧画面又会被切成
// 两个 slice（第二个 slice 的 first_slice 标志是 0）。
type Assembler struct {
	Stats Stats

	cur     []byte // 正在重组的 FU，存重拼后的完整 NALU（含 2 字节 NAL 头）
	curTS   uint64
	fuOpen  bool
	pending []byte   // pending 是上一帧攒下的参数集
	acc     [][]byte // 当前 AU 的 NALU
	accTS   uint64
	accKey  bool
	hasVCL  bool
}

// Push 送入一个 RTP 载荷。返回组装完成的上一帧，没有就返回 nil。
//
// ts 是这条消息的设备时间戳（毫秒）。
func (a *Assembler) Push(payload []byte, ts uint64) *AU {
	for _, nalu := range a.split(payload) {
		if out := a.addNALU(nalu, ts); out != nil {
			return out
		}
	}
	return nil
}

// split 把一个 RTP 载荷拆成一个或多个完整 NALU。
// FU 分片会先攒起来，攒齐了才返回。
func (a *Assembler) split(p []byte) [][]byte {
	if len(p) < 2 {
		a.Stats.UnknownDropped.Add(1)
		return nil
	}
	typ := (p[0] >> 1) & 0x3f

	switch typ {
	case nalTypeAggregation:
		// AP：从 p[2:] 起，循环读「2 字节大端长度 + NALU」
		var out [][]byte
		i := 2
		for i+2 <= len(p) {
			n := int(p[i])<<8 | int(p[i+1])
			i += 2
			if n <= 0 || i+n > len(p) {
				a.Stats.UnknownDropped.Add(1)
				break
			}
			out = append(out, p[i:i+n])
			i += n
		}
		return out

	case nalTypeFragUnit:
		if len(p) < 3 {
			a.Stats.FUIncomplete.Add(1)
			return nil
		}
		// FU 头在 p[2]：bit7 = S，bit6 = E，低 6 位是内层类型。
		head := p[2]
		inner := head & 0x3f
		switch {
		case head&0x80 != 0: // 首片
			if a.fuOpen {
				a.Stats.FUIncomplete.Add(1)
			}
			// 重建 2 字节 NAL 头：保留 F 位和 LayerId，把类型换成内层类型。
			a.cur = []byte{p[0]&0x81 | inner<<1, p[1]}
			a.cur = append(a.cur, p[3:]...)
			a.fuOpen = true
			if head&0x40 != 0 { // 单片即是完整帧
				a.fuOpen = false
				return [][]byte{a.cur}
			}
			return nil
		case head&0x40 != 0: // 尾片
			if !a.fuOpen {
				a.Stats.FUIncomplete.Add(1)
				return nil
			}
			a.cur = append(a.cur, p[3:]...)
			a.fuOpen = false
			return [][]byte{a.cur}
		default: // 中间片
			if !a.fuOpen {
				a.Stats.FUIncomplete.Add(1)
				return nil
			}
			a.cur = append(a.cur, p[3:]...)
			return nil
		}
	}

	// 单个完整 NALU
	return [][]byte{p}
}

// addNALU 按 first_slice 判断帧边界。
func (a *Assembler) addNALU(n []byte, ts uint64) *AU {
	if len(n) < 3 {
		a.Stats.UnknownDropped.Add(1)
		return nil
	}
	typ := (n[0] >> 1) & 0x3f

	switch typ {
	case nalTypeAUD:
		a.Stats.AUDDropped.Add(1)
		return nil
	case nalTypeSEI, nalTypeSEI2:
		a.Stats.SEIDropped.Add(1)
		return nil
	}

	// first_slice_segment_in_pic_flag 是 slice 头的最高位，
	// 也就是 NALU 头之后第一个字节的 bit7。
	firstSlice := typ < 32 && n[2]&0x80 != 0
	newAU := firstSlice || typ == nalTypeVPS || typ == nalTypeSPS || typ == nalTypePPS

	var out *AU
	if newAU && a.hasVCL {
		out = a.emit()
	}

	if len(a.acc) == 0 {
		a.accTS = ts
	}
	a.acc = append(a.acc, n)
	if typ < 32 {
		a.hasVCL = true
		a.accTS = ts // 画面帧的时间戳优先于参数集
	}
	if typ == nalTypeIDR || typ == nalTypeIDR2 {
		a.accKey = true
	}
	return out
}

// emit 把攒到的 NALU 输出成一帧。
func (a *Assembler) emit() *AU {
	if len(a.acc) == 0 {
		return nil
	}
	au := &AU{TS: a.accTS, Key: a.accKey, NALUs: a.acc}
	a.acc, a.accKey, a.hasVCL = nil, false, false
	return au
}

// Flush 取出最后一帧。会话结束前调用，调用方负责丢弃。
func (a *Assembler) Flush() *AU {
	if !a.hasVCL {
		a.Stats.NoVCL.Add(1)
		a.acc, a.accKey = nil, false
		return nil
	}
	return a.emit()
}
