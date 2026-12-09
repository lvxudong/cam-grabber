// Package media 定义各层之间传递的唯一数据结构。
package media

// Kind 区分视频帧和音频帧。
type Kind uint8

const (
	Video Kind = iota + 1
	Audio
)

// Codec 是编码类型。
//
// 取值和 TUTK 的编码号保持一致，这样旧的 .hmfr 录制文件不用转换就能继续用。
type Codec uint8

const (
	CodecH265 Codec = 0x50 // HEVC
	CodecPCMA Codec = 0x8A // G.711 A-law
	// CodecL16 是 16 位大端线性 PCM（RTP 的 L16）。
	// 0xA1 不在 TUTK 的编码号范围里，不会冲突。
	CodecL16 Codec = 0xA1
)

func (c Codec) String() string {
	switch c {
	case CodecH265:
		return "H265"
	case CodecPCMA:
		return "PCMA"
	case CodecL16:
		return "L16"
	}
	return "unknown"
}

// Frame 是一帧媒体数据，从会话层一路传到推流层。
type Frame struct {
	Kind    Kind
	Codec   Codec
	Key     bool
	FrameNo uint32
	// DevTS 是设备的毫秒时间戳，用于换算输出时间轴。
	DevTS uint32
	Data  []byte
}
