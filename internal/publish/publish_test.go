package publish

import (
	"testing"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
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
