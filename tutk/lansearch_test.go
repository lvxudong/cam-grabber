package tutk

import (
	"encoding/hex"
	"testing"
)

// D0 抓到的真实应答（还原后的前 64 字节）。
//
// 偏移 0 起是 04 02 1a 02 b8 00 00 00，偏移 8 起是 02 06 12 00，
// 偏移 16 起是设备 UID 的 ASCII。
const realReplyHex = "04021a02b80000000206120000000000" +
	"46444b3858365a5a565745573632423131313141"

const realUID = "FDK8X6ZZVWEW62B1111A"

func TestRealReplyIsLanSearch(t *testing.T) {
	plain, err := hex.DecodeString(realReplyHex)
	if err != nil {
		t.Fatal(err)
	}
	// 线上是混淆过的，这里按发送方向混淆回去再判断
	raw := TransCodePartial(nil, plain)
	if !IsLanSearchReply(raw) {
		t.Fatal("真实应答应当判为搜索应答")
	}
	if !IsLanSearchReplyFor(raw, realUID) {
		t.Fatal("UID 应当匹配")
	}
	if IsLanSearchReplyFor(raw, "SOMEOTHERUID12345678") {
		t.Fatal("UID 不匹配时不应通过")
	}
}

func TestLanSearchReplyTooShort(t *testing.T) {
	if IsLanSearchReply([]byte{1, 2, 3}) {
		t.Fatal("太短的包不应判为应答")
	}
}

func TestLanSearchPacketLength(t *testing.T) {
	p := LanSearchPacket(realUID)
	if len(p) != 68 {
		t.Fatalf("搜索包应为 68 字节，得到 %d", len(p))
	}
	// 不应把自己判成应答
	if IsLanSearchReply(p) {
		t.Fatal("搜索包不应判为应答")
	}
}
