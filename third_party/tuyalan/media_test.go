package lan

import (
	"encoding/hex"
	"testing"
)

// 测试向量来自 issue #6 的抓包。
//
// 两种格式里的毫秒字段都是大端，而且位置不同：
//
//	长格式 [8:12]，短格式 [0:4]。
//
// 这两个值相差 80，正好是一个帧间隔。
const (
	longSubHex  = "43000000805f00003c7f9db20000000a"
	shortSubHex = "3c7f9e020000000a"
)

// buildMsg 拼一条媒体消息：32 字节头 + 子头 + 载荷。
//
// 长格式子头里 [0:4] 是「载荷长度 + 12」，mediaPayload 会用这个值校验，
// 所以载荷长度必须和它一致。
func buildMsg(cmd uint32, sub []byte, payloadLen int) []byte {
	msg := make([]byte, mediaHeaderLen)
	msg[0] = byte(cmd)
	msg[1] = byte(cmd >> 8)
	msg[2] = byte(cmd >> 16)
	msg[3] = byte(cmd >> 24)
	msg = append(msg, sub...)
	return append(msg, make([]byte, payloadLen)...)
}

func TestMediaPayloadLongFormTimestamp(t *testing.T) {
	sub, err := hex.DecodeString(longSubHex)
	if err != nil {
		t.Fatal(err)
	}
	_, ts, long, payload, ok := mediaPayload(buildMsg(CmdMediaVideo, sub, 55))
	if !ok {
		t.Fatal("应当解析成功")
	}
	if !long {
		t.Fatal("应当是长格式")
	}
	if ts != 1014996402 {
		t.Fatalf("长格式时间戳应为 1014996402，得到 %d", ts)
	}
	if len(payload) != 55 {
		t.Fatalf("载荷应为 55 字节，得到 %d", len(payload))
	}
}

func TestMediaPayloadShortFormTimestamp(t *testing.T) {
	sub, err := hex.DecodeString(shortSubHex)
	if err != nil {
		t.Fatal(err)
	}
	_, ts, long, payload, ok := mediaPayload(buildMsg(CmdMediaVideo, sub, 40))
	if !ok {
		t.Fatal("应当解析成功")
	}
	if long {
		t.Fatal("应当是短格式")
	}
	if ts != 1014996482 {
		t.Fatalf("短格式时间戳应为 1014996482，得到 %d", ts)
	}
	if len(payload) != 40 {
		t.Fatalf("载荷应为 40 字节，得到 %d", len(payload))
	}
}

// 两个向量的时间戳差应当正好是一个帧间隔。
func TestMediaPayloadTwoFormsShareClock(t *testing.T) {
	ls, _ := hex.DecodeString(longSubHex)
	ss, _ := hex.DecodeString(shortSubHex)
	_, lts, _, _, _ := mediaPayload(buildMsg(CmdMediaVideo, ls, 55))
	_, sts, _, _, _ := mediaPayload(buildMsg(CmdMediaVideo, ss, 40))
	if d := sts - lts; d != 80 {
		t.Fatalf("长短格式的时间戳应相差 80ms，得到 %d", d)
	}
}

// 音频走同一个 mediaPayload，时间戳也要是毫秒。
func TestMediaPayloadAudioTimestamp(t *testing.T) {
	// 抓包里的音频长格式子头：[8:12] 大端毫秒
	sub, _ := hex.DecodeString("0c02000080e300003c7f9ef40000000b")
	_, ts, long, payload, ok := mediaPayload(buildMsg(CmdMediaAudio, sub, 512))
	if !ok || !long {
		t.Fatalf("应当解析成长格式 ok=%v long=%v", ok, long)
	}
	if ts != 1014996724 {
		t.Fatalf("音频时间戳应为 1014996724，得到 %d", ts)
	}
	if len(payload) != 512 {
		t.Fatalf("音频载荷应为 512 字节，得到 %d", len(payload))
	}
}
