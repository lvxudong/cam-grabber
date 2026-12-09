package tutk

import "bytes"

// LanSearchPacket 返回已混淆、可直接发往 UDP 32761 的局域网搜索包。
//
// 它就是 connectDirect 握手的第一步（stageBroadcast），只是目标地址换成
// 了子网广播地址。连接建立之后的流程不变，所以发现到的 IP 仍然要经过
// 完整的 UID + 账号密码认证。
func LanSearchPacket(uid string) []byte {
	return TransCodePartial(nil, ConnectByUID(stageBroadcast, uid, GenSessionID()))
}

// IsLanSearchReply 判断收到的原始数据是不是局域网搜索应答。
//
// 应答的第 8 个字节起是 02 06 12 00，和 connectDirect 里等的条件一致。
func IsLanSearchReply(raw []byte) bool {
	if len(raw) < 16 {
		return false
	}
	plain := ReverseTransCodePartial(nil, raw)
	return bytes.Index(plain, []byte("\x02\x06\x12\x00")) == 8
}

// IsLanSearchReplyFor 在 IsLanSearchReply 的基础上再核对 UID。
//
// 实测（D0 抓包）：应答还原后偏移 16 起是设备自己 UID 的 ASCII，长度 20。
// 局域网里有多台 TUTK 设备时，靠这个才不会认错。应答来自摄像头的临时端口
// 而不是 32761，所以调用方只能按来源 IP 记地址。
func IsLanSearchReplyFor(raw []byte, uid string) bool {
	if !IsLanSearchReply(raw) {
		return false
	}
	if uid == "" {
		return true
	}
	plain := ReverseTransCodePartial(nil, raw)
	const uidOffset = 16
	if len(plain) < uidOffset+len(uid) {
		return false
	}
	return string(plain[uidOffset:uidOffset+len(uid)]) == uid
}
