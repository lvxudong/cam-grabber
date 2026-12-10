package lan

// 临时：把控制通道的消息按帧打到 QBB_CTRL_DUMP，用来确认摄像头会不会
// 主动上报 DP（移动侦测是 DP 115）。P1/P7 收尾时和 dump_media.go 一起删。

import (
	"encoding/hex"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
)

var (
	ctrlDumpOnce sync.Once
	ctrlDumpW    *os.File
	ctrlDumpMu   sync.Mutex
	ctrlDumpSeq  atomic.Int64
)

func ctrlDumpInit() {
	ctrlDumpOnce.Do(func() {
		if p := os.Getenv("QBB_CTRL_DUMP"); p != "" {
			if f, err := os.Create(p); err == nil {
				ctrlDumpW = f
			}
		}
	})
}

// dumpControl 记一条控制通道的消息。
func dumpControl(b []byte) {
	ctrlDumpInit()
	if ctrlDumpW == nil || len(b) == 0 {
		return
	}
	n := len(b)
	if n > 96 {
		n = 96
	}
	ctrlDumpMu.Lock()
	fmt.Fprintf(ctrlDumpW, "%d len=%d %s\n", ctrlDumpSeq.Add(1), len(b), hex.EncodeToString(b[:n]))
	ctrlDumpMu.Unlock()
}
