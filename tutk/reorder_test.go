package tutk

import (
	"bytes"
	"testing"
)

// 按期望顺序到达：Check 命中后直接 Next，不进缓冲。
func TestReorderSequential(t *testing.T) {
	r := NewReorderBuffer(64)
	for i := uint16(0); i < 3; i++ {
		if !r.Check(i) {
			t.Fatalf("seq %d 应命中期望值", i)
		}
		r.Next()
	}
	if got := r.Pop(); got != nil {
		t.Fatalf("缓冲应为空，得到 %q", got)
	}
}

// 超前到达的包先进缓冲，等期望值推进后再取出。
func TestReorderBuffered(t *testing.T) {
	r := NewReorderBuffer(64)
	r.Push(2, []byte("b"))
	r.Push(3, []byte("c"))

	// 期望值 0 缺失，缓冲未满，不前进
	if got := r.Pop(); got != nil {
		t.Fatalf("期望值未到达时不应取出，得到 %q", got)
	}

	// 手动推进到 2，此时应能取出
	r.seq = 2
	if got := r.Pop(); !bytes.Equal(got, []byte("b")) {
		t.Fatalf("期望 b，得到 %q", got)
	}
	if got := r.Pop(); !bytes.Equal(got, []byte("c")) {
		t.Fatalf("期望 c，得到 %q", got)
	}
}

// seq 落后于期望值的包必须被拒绝，否则会永久占位。
func TestReorderRejectsStale(t *testing.T) {
	r := NewReorderBuffer(64)
	r.Next()
	r.Next()
	r.Next() // 期望值 = 3

	r.Push(1, []byte("stale"))
	if _, ok := r.buf[1]; ok {
		t.Fatal("陈旧条目应被拒绝")
	}
	if len(r.buf) != 0 {
		t.Fatalf("缓冲应为空，实际 %d 条", len(r.buf))
	}
}

// 重复到达的同一 seq 也不应重复入缓冲。
func TestReorderRejectsDuplicate(t *testing.T) {
	r := NewReorderBuffer(64)
	r.Push(2, []byte("first"))
	r.Push(2, []byte("second"))
	if !bytes.Equal(r.buf[2], []byte("first")) {
		t.Fatal("重复包不应覆盖已有条目")
	}
}

// 容量耗尽时 Pop 会跳过缺失的包。
func TestReorderSkipOnFull(t *testing.T) {
	r := NewReorderBuffer(2)
	r.Push(1, []byte("a"))
	r.Push(2, []byte("b"))
	// seq 0 缺失且缓冲已满，应跳过 0
	if got := r.Pop(); !bytes.Equal(got, []byte("a")) {
		t.Fatalf("应跳过缺失的 0 取到 a，得到 %q", got)
	}
}

// Pop 里的 skipped 是 atomic，跨协程读写不能有数据竞争。
func TestReorderSkippedNoRace(t *testing.T) {
	r := NewReorderBuffer(2)
	r.Push(1, []byte("a"))
	r.Push(2, []byte("b"))

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 1000; i++ {
			r.Pop()
		}
	}()

	var sum int64
	for i := 0; i < 1000; i++ {
		sum += r.skipped.Load()
	}
	<-done
	_ = sum
}
