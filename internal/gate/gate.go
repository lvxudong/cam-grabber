// Package gate 按视频帧号检测丢帧，丢帧后丢弃到下一个关键帧。
package gate

// Gate 每个摄像头会话新建一个。不并发安全（只在读帧协程里用）。
type Gate struct {
	seen    bool
	last    uint32
	needKey bool
	Lost    uint64 // 跳号累计丢失帧数
	Dup     uint64 // 重复/回退帧数
	Skipped uint64 // 等关键帧期间丢弃的帧数
}

func New() *Gate { return &Gate{needKey: true} }

// Video 返回该视频帧是否应当输出。
func (g *Gate) Video(frameNo uint32, key bool) bool {
	if g.seen {
		d := int32(frameNo - g.last)
		if d <= 0 {
			g.Dup++
			return false
		}
		if d > 1 {
			g.Lost += uint64(d - 1)
			g.needKey = true
		}
	}
	g.seen, g.last = true, frameNo
	if key {
		g.needKey = false
	}
	if g.needKey {
		g.Skipped++
		return false
	}
	return true
}
