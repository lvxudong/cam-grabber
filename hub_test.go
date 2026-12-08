package main

import (
	"io"
	"net"
	"testing"
	"time"
)

// 接入时应先收到历史，再收到实时帧。
func TestHubHistoryThenLive(t *testing.T) {
	h := newHub()
	h.publish([]byte("HIST"), true)

	server, client := net.Pipe()
	defer client.Close()

	cl := h.add(server)
	defer h.remove(cl)

	buf := make([]byte, 16)
	client.SetReadDeadline(time.Now().Add(time.Second))
	n, err := client.Read(buf)
	if err != nil {
		t.Fatalf("读取历史失败: %v", err)
	}
	if string(buf[:n]) != "HIST" {
		t.Fatalf("期望 HIST，得到 %q", buf[:n])
	}

	h.publish([]byte("LIVE"), false)
	client.SetReadDeadline(time.Now().Add(time.Second))
	n, err = client.Read(buf)
	if err != nil {
		t.Fatalf("读取实时帧失败: %v", err)
	}
	if string(buf[:n]) != "LIVE" {
		t.Fatalf("期望 LIVE，得到 %q", buf[:n])
	}
}

// 历史和广播必须原子：接入后不能漏掉发布中的帧。
func TestHubPublishAtomic(t *testing.T) {
	h := newHub()
	h.publish([]byte("A"), true)
	h.publish([]byte("B"), false)

	server, client := net.Pipe()
	defer client.Close()

	cl := h.add(server)
	defer h.remove(cl)

	// 历史应该是 A+B 拼接
	got := make([]byte, 2)
	client.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := io.ReadFull(client, got); err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if string(got) != "AB" {
		t.Fatalf("期望 AB，得到 %q", got)
	}
}

// 客户端不读数据时广播不能阻塞。
func TestHubPublishNonBlocking(t *testing.T) {
	h := newHub()
	server, client := net.Pipe()
	defer client.Close()

	cl := h.add(server)
	defer h.remove(cl)

	done := make(chan struct{})
	go func() {
		for i := 0; i < clientQueueDepth+200; i++ {
			h.publish([]byte("x"), false)
		}
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("publish 阻塞了")
	}
}

// 历史超过上限后作废，等下一个参数集。
func TestHubHistoryLimit(t *testing.T) {
	h := newHub()
	h.publish(make([]byte, histLimit), true)
	h.publish([]byte{0}, false)
	if h.hist != nil {
		t.Fatal("超过上限后历史应作废")
	}
}

// 参数集到来时历史从它重开。
func TestHubHistoryResetOnHeader(t *testing.T) {
	h := newHub()
	h.publish([]byte("OLD-"), true)
	h.publish([]byte("x"), false)
	h.publish([]byte("NEW"), true)
	if string(h.hist) != "NEW" {
		t.Fatalf("期望 NEW，得到 %q", h.hist)
	}
}

// 写失败的客户端应立即从 hub 移除。
func TestHubRemoveOnWriteError(t *testing.T) {
	h := newHub()
	server, client := net.Pipe()
	client.Close() // 对端立刻关闭，写入会失败

	cl := h.add(server)
	h.publish([]byte("boom"), false)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if h.count() == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("写失败的客户端应被移除，仍剩 %d", h.count())
	_ = cl
}
