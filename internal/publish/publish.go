// Package publish 把 Frame 以 RTSP RECORD 推给服务端（go2rtc / mediamtx）。
package publish

import (
	"bytes"
	"errors"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"

	"github.com/lvxudong/haima-grabber/internal/media"
)

// Params 是 H.265 参数集。
type Params struct{ VPS, SPS, PPS []byte }

// Equal 判断两组参数集是否相同。参数集变了必须重建推流，否则下游解错。
func (p Params) Equal(o Params) bool {
	return bytes.Equal(p.VPS, o.VPS) && bytes.Equal(p.SPS, o.SPS) && bytes.Equal(p.PPS, o.PPS)
}

// SplitAU 把 Annex-B 拆成 NALU 列表。
func SplitAU(annexb []byte) ([][]byte, error) {
	var au h264.AnnexB // AnnexB 拆分与编码无关，H.265 同样适用
	if err := au.Unmarshal(annexb); err != nil {
		return nil, err
	}
	return au, nil
}

// ParamsFromAU 从关键帧 AU 中取出 VPS/SPS/PPS。三个都拿到才算成功。
func ParamsFromAU(au [][]byte) (Params, bool) {
	var p Params
	for _, n := range au {
		if len(n) < 2 {
			continue
		}
		switch h265.NALUType((n[0] >> 1) & 0x3f) {
		case h265.NALUType_VPS_NUT:
			p.VPS = n
		case h265.NALUType_SPS_NUT:
			p.SPS = n
		case h265.NALUType_PPS_NUT:
			p.PPS = n
		}
	}
	return p, p.VPS != nil && p.SPS != nil && p.PPS != nil
}

// ErrNoParams 表示关键帧里没有完整的参数集。
var ErrNoParams = errors.New("publish: 关键帧缺少 VPS/SPS/PPS")

// payload 是排队等推流的单位：已经算好 PTS 的帧。
type payload struct {
	fr  media.Frame
	pts time.Duration
	au  [][]byte // 视频的 NALU 列表；音频为 nil
}
