package tuyacam

// tsToMillis 把库传上来的设备时间戳换算成毫秒。
//
// third_party/tuyalan 的 mediaPayload 已经把两种子头格式都解析成
// 大端毫秒了（长格式在 [8:12]，短格式在 [0:4]），所以这里只是
// uint64 → uint32。
//
// 注意：不要用 VideoFrame.FPS 字段。这台设备写的 20，实测只有
// 10.4 fps，任何基于它的换算都会错。
func tsToMillis(ts uint64) uint32 {
	return uint32(ts)
}
