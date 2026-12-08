package tutk

// 临时调试输出：只在设置 HAIMA_DUMP 环境变量时生效。
// 只记头部字段，不记视频内容，也不含 UID 和密码。
// 排查完可以整份删掉这个文件。

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"sync"
	"time"
)

var (
	dumpOnce sync.Once
	dumpW    *os.File
	dumpMu   sync.Mutex

	// dropRate 是调试用的丢包率，来自 HAIMA_DROP（如 0.02 表示 2%）。
	// 用于在没有 root 权限做 dummynet 时模拟网络丢包。
	dropRate float64
)

func dumpInit() {
	dumpOnce.Do(func() {
		if r := os.Getenv("HAIMA_DROP"); r != "" {
			if v, err := strconv.ParseFloat(r, 64); err == nil {
				dropRate = v
			}
		}
		if p := os.Getenv("HAIMA_DUMP"); p != "" {
			f, err := os.Create(p)
			if err == nil {
				dumpW = f
			}
		}
	})
}

// dumpf 写一行带微秒时间戳的调试记录。未开启时是空操作。
func dumpf(format string, a ...any) {
	dumpInit()
	if dumpW == nil {
		return
	}
	dumpMu.Lock()
	defer dumpMu.Unlock()
	fmt.Fprintf(dumpW, "%d "+format+"\n", append([]any{time.Now().UnixMicro()}, a...)...)
}

// shouldDrop 按 dropRate 决定是否丢掉这个分片。未设置 HAIMA_DROP 时永远返回 false。
func shouldDrop() bool {
	if dropRate <= 0 {
		return false
	}
	return rand.Float64() < dropRate
}
