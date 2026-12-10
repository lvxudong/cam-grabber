package tutk

// 临时调试：把收到的每个报文按 handleMsg 的分类打出来，用来判断摄像头
// 是不是用了我们没识别的消息类型回复控制命令。P7 收尾时删。

import (
	"encoding/hex"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

var msgNames = map[int]string{
	msgUnknown:     "UNKNOWN",
	msgError:       "ERROR",
	msgCommand:     "COMMAND",
	msgCommandAck:  "CMDACK",
	msgMediaFrame:  "MEDIA",
	msgPing:        "PING",
	msgUnknownPing: "PING?",
	msgUnknown0007: "0007",
	msgUnknown0008: "0008",
	msgUnknown0010: "0010",
	msgUnknown0013: "0013",
	msgUnknown0900: "0900",
	msgUnknown0a08: "0a08",
	msgUnknownCh1c: "ch1c",
}

var (
	unknownOnce sync.Once
	unknownW    *os.File
	unknownMu   sync.Mutex
	unknownSeq  atomic.Int64
	unknownT0   = time.Now()
)

func dumpUnknownInit() {
	unknownOnce.Do(func() {
		if p := os.Getenv("TUTK_UNKNOWN_DUMP"); p != "" {
			if f, err := os.Create(p); err == nil {
				unknownW = f
			}
		}
	})
}

func dumpUnknown(b []byte, kind int) {
	dumpUnknownInit()
	if unknownW == nil || len(b) == 0 {
		return
	}
	name, ok := msgNames[kind]
	if !ok {
		name = fmt.Sprintf("#%d", kind)
	}
	n := len(b)
	if n > 32 {
		n = 32
	}
	unknownMu.Lock()
	fmt.Fprintf(unknownW, "%8.3f %-8s len=%d ch=%02x %s\n",
		time.Since(unknownT0).Seconds(), name, len(b), b[0], hex.EncodeToString(b[:n]))
	unknownMu.Unlock()
}
