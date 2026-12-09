package tutk

import (
	"encoding/binary"
	"sync"
	"testing"
)

// START 重发和 ACK 计数包会从不同协程同时进来，
// 两条路径都读改写 seqSendCmd1，必须串行。
//
// 这个用例在 -race 下跑：去掉 sendMu 会直接报 DATA RACE。
func TestSeqAllocationConcurrent(t *testing.T) {
	s, cli := newTestSession(t)
	defer cli.Close()

	const n = 200
	var mu sync.Mutex
	seen := make(map[uint16]int)

	record := func(msg []byte) {
		if len(msg) < msgHhrSize+8 {
			return
		}
		seq := binary.LittleEndian.Uint16(msg[msgHhrSize+4:])
		mu.Lock()
		seen[seq]++
		mu.Unlock()
	}

	var wg sync.WaitGroup
	// 一路模拟 START 重发
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			record(s.SendIOCtrl(255, make([]byte, 2)))
		}
	}()
	// 一路模拟 ACK 计数包
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			record(s.msgAckCounters())
		}
	}()
	wg.Wait()

	if len(seen) != 2*n {
		t.Fatalf("序号应当各不相同：%d 个包只有 %d 个不同序号", 2*n, len(seen))
	}
	dups := 0
	for _, c := range seen {
		if c > 1 {
			dups++
		}
	}
	if dups != 0 {
		t.Fatalf("有 %d 个序号被重复使用", dups)
	}
}
