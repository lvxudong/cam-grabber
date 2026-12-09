package tuyacam

// S16LEToBE 把 16 位小端线性 PCM 转成大端。
//
// 涂鸦发的音频是 16 位小端 PCM（实测每帧 512 字节 = 256 采样 @16kHz
// = 16ms），而 RTP 的 L16 要求大端，所以要两两交换。
//
// 返回新的切片，不动入参。长度是奇数时丢掉最后一个字节。
func S16LEToBE(le []byte) []byte {
	n := len(le) &^ 1
	be := make([]byte, n)
	for i := 0; i < n; i += 2 {
		be[i], be[i+1] = le[i+1], le[i]
	}
	return be
}
