package tuyacam

import (
	"bytes"
	"testing"
)

func TestS16LEToBE(t *testing.T) {
	got := S16LEToBE([]byte{0x34, 0x12})
	if !bytes.Equal(got, []byte{0x12, 0x34}) {
		t.Fatalf("应为 {0x12,0x34}，得到 %v", got)
	}
}

func TestS16LEToBEMulti(t *testing.T) {
	in := []byte{0x01, 0x00, 0xff, 0xff, 0x34, 0x12}
	got := S16LEToBE(in)
	want := []byte{0x00, 0x01, 0xff, 0xff, 0x12, 0x34}
	if !bytes.Equal(got, want) {
		t.Fatalf("期望 %v，得到 %v", want, got)
	}
	// 不能改入参
	if in[0] != 0x01 {
		t.Fatal("不应修改入参")
	}
}

func TestS16LEToBEOddLength(t *testing.T) {
	got := S16LEToBE([]byte{0x34, 0x12, 0x99})
	if len(got) != 2 {
		t.Fatalf("奇数长度应丢掉最后一个字节，得到 %d", len(got))
	}
	if !bytes.Equal(got, []byte{0x12, 0x34}) {
		t.Fatalf("得到 %v", got)
	}
}

func TestS16LEToBEEmpty(t *testing.T) {
	if got := S16LEToBE(nil); len(got) != 0 {
		t.Fatalf("空输入应返回空切片，得到 %d", len(got))
	}
}

// 实测量：512 字节的静音帧（全 0）转换后仍是全 0，长度不变。
func TestS16LEToBESilence(t *testing.T) {
	in := make([]byte, 512)
	got := S16LEToBE(in)
	if len(got) != 512 {
		t.Fatalf("长度应保持 512，得到 %d", len(got))
	}
	for i, b := range got {
		if b != 0 {
			t.Fatalf("第 %d 字节应为 0，得到 %d", i, b)
		}
	}
}

func TestTsToMillis(t *testing.T) {
	// 抓包里的真实值：长格式 1014996402，短格式 1014996482
	if got := tsToMillis(1014996402); got != 1014996402 {
		t.Fatalf("长格式应原样返回，得到 %d", got)
	}
	if got := tsToMillis(1014996482); got != 1014996482 {
		t.Fatalf("短格式应原样返回，得到 %d", got)
	}
	// uint32 回绕
	if got := tsToMillis(1<<32 + 5); got != 5 {
		t.Fatalf("超范围应回绕到 5，得到 %d", got)
	}
}
