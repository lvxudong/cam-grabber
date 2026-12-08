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

// 历史应是连续拼接，供客户端一次读完。
func TestHubHistoryConcat(t *testing.T) {
	h := newHub()
	h.publish([]byte("A"), true)
	h.publish([]byte("B"), false)

	server, client := net.Pipe()
	defer client.Close()

	cl := h.add(server)
	defer h.remove(cl)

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
func TestHubSendNonBlocking(t *testing.T) {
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
		t.Fatal("send 阻塞了")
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

// 写失败的客户端应从广播列表中移除。
func TestHubRemove(t *testing.T) {
	h := newHub()
	server, client := net.Pipe()
	cl := h.add(server)
	if h.count() != 1 {
		t.Fatal("接入后应有 1 个客户端")
	}
	client.Close()
	h.remove(cl)
	if h.count() != 0 {
		t.Fatalf("移除后应为 0，实际 %d", h.count())
	}
}

// stripStartCode 不应吃掉非起始码的字节。
func TestStripStartCode(t *testing.T) {
	cases := []struct {
		in   []byte
		want []byte
	}{
		{[]byte{0, 0, 0, 1, 0x40, 0x01}, []byte{0x40, 0x01}},
		{[]byte{0, 0, 1, 0x40, 0x01}, []byte{0x40, 0x01}},
		{[]byte{0x40, 0x01}, []byte{0x40, 0x01}},
		{[]byte{0, 0}, []byte{0, 0}},
	}
	for _, c := range cases {
		got := stripStartCode(c.in)
		if string(got) != string(c.want) {
			t.Fatalf("%x 期望 %x，得到 %x", c.in, c.want, got)
		}
	}
}

// emit 之后不应出现双起始码。
func TestEmitSingleStartCode(t *testing.T) {
	h := newHub()
	var frames int64
	emit(h, nil, &frames, []byte{0, 0, 0, 1, 0x40, 0x01}, true)
	if len(h.hist) != 6 {
		t.Fatalf("期望 6 字节（起始码+2字节载荷），得到 %d: %x", len(h.hist), h.hist)
	}
	if h.hist[0] != 0 || h.hist[1] != 0 || h.hist[2] != 0 || h.hist[3] != 1 {
		t.Fatalf("应以起始码开头: %x", h.hist)
	}
	if h.hist[4] == 0 && h.hist[5] == 0 && h.hist[6] == 0 && h.hist[7] == 1 {
		t.Fatalf("不应出现双起始码: %x", h.hist)
	}
}
