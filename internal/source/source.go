// Package source 定义各种摄像头适配层共用的接口。
package source

import "github.com/lvxudong/cam-grabber/internal/media"

// Sink 接收帧。publish.Runner 和录制包装器都实现它。
type Sink interface {
	// SessionStart 在摄像头会话重新开始时调用，用来让时间轴重新对齐。
	SessionStart()
	Push(media.Frame)
}
