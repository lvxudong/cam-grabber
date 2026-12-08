package lan

import (
	"bytes"
	"testing"
)

func TestIVFromTraceID(t *testing.T) {
	iv := IVFromTraceID("AABBCCDD-1122-3344-5566-778899AABBCC")
	if len(iv) != gcmIVLen {
		t.Fatalf("IV 长度应为 %d，得到 %d", gcmIVLen, len(iv))
	}
	if !bytes.Equal(iv, []byte("AABBCCDD1122")) {
		t.Fatalf("IV 应是扁平化后的前 12 个字符，得到 %q", iv)
	}
}

// 太短的输入要补齐，不能越界。
func TestIVFromTraceIDShort(t *testing.T) {
	iv := IVFromTraceID("AB")
	if len(iv) != gcmIVLen {
		t.Fatalf("应补齐到 %d，得到 %d", gcmIVLen, len(iv))
	}
}

// 两个不同的 trace 应派生出不同的 IV。
func TestIVFromTraceIDDistinct(t *testing.T) {
	a := IVFromTraceID("AAAAAAAA-0000-0000-0000-000000000000")
	b := IVFromTraceID("BBBBBBBB-0000-0000-0000-000000000000")
	if bytes.Equal(a, b) {
		t.Fatal("不同 trace 不应派生出相同 IV")
	}
}

// UseDistinctCandidateIV 后 candidate 的 IV 要和 offer 的 IV 不同。
func TestDistinctCandidateIV(t *testing.T) {
	o := &Offer{IV: IVFromTraceID("AAAAAAAA-0000-0000-0000-000000000000")}
	o.UseDistinctCandidateIV()
	if bytes.Equal(o.IV, o.CandidateIV) {
		t.Fatal("开启后 candidate IV 应与 offer IV 不同")
	}
}
