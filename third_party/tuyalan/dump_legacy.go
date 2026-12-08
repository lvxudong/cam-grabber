package main

// 临时调试输出：只在设置 QBB_DUMP 环境变量时生效。
// 只记 NAL 类型、长度和时间戳，不记画面内容。
// 排查完可以整份删掉这个文件。

import (
	"fmt"
	"os"
	"sync"
	"time"
)

var (
	dumpOnce sync.Once
	dumpW    *os.File
	dumpMu   sync.Mutex
)

func dumpInit() {
	dumpOnce.Do(func() {
		if p := os.Getenv("QBB_DUMP"); p != "" {
			if f, err := os.Create(p); err == nil {
				dumpW = f
			}
		}
	})
}

// dumpf 写一行带微秒时间戳的记录。未开启时是空操作。
func dumpf(format string, a ...any) {
	dumpInit()
	if dumpW == nil {
		return
	}
	dumpMu.Lock()
	defer dumpMu.Unlock()
	fmt.Fprintf(dumpW, "%d "+format+"\n", append([]any{time.Now().UnixMicro()}, a...)...)
}
