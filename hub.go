package main

// 每个客户端一个发送队列，广播不阻塞读循环。
//
// 阻塞写会把 ReadPacket 卡住，rawPkt 队列填满后 SDK 会静默丢帧。

import (
	"log"
	"net"
	"sync"
	"time"
)

const (
	clientQueueDepth = 256
	clientWriteWait  = 5 * time.Second
	histLimit        = 8 << 20
)

type client struct {
	conn net.Conn
	ch   chan []byte
	done chan struct{}
	once sync.Once
}

func (c *client) close() {
	c.once.Do(func() {
		close(c.done)
		c.conn.Close()
	})
}

type hub struct {
	mu      sync.Mutex
	clients map[*client]struct{}
	hist    []byte
}

func newHub() *hub {
	return &hub{clients: make(map[*client]struct{})}
}

// add 在锁内完成「取历史快照、入队、注册」，保证客户端收到的字节序列
// 是「历史 → 实时」，中间不漏帧也不乱序。
func (h *hub) add(conn net.Conn) *client {
	c := &client{
		conn: conn,
		ch:   make(chan []byte, clientQueueDepth),
		done: make(chan struct{}),
	}

	h.mu.Lock()
	if len(h.hist) > 0 {
		c.ch <- h.hist
	}
	h.clients[c] = struct{}{}
	n := len(h.clients)
	h.mu.Unlock()

	log.Printf("客户端接入 %s（共 %d）", conn.RemoteAddr(), n)
	go h.writeLoop(c)
	return c
}

func (h *hub) writeLoop(c *client) {
	for {
		select {
		case <-c.done:
			return
		case buf := <-c.ch:
			c.conn.SetWriteDeadline(time.Now().Add(clientWriteWait))
			if _, err := c.conn.Write(buf); err != nil {
				log.Printf("客户端 %s 写入失败: %v", c.conn.RemoteAddr(), err)
				h.remove(c)
				return
			}
		}
	}
}

func (h *hub) remove(c *client) {
	h.mu.Lock()
	if _, ok := h.clients[c]; !ok {
		h.mu.Unlock()
		return
	}
	delete(h.clients, c)
	n := len(h.clients)
	h.mu.Unlock()

	c.close()
	log.Printf("客户端断开 %s（剩余 %d）", c.conn.RemoteAddr(), n)
}

func (h *hub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// publish 把一帧同时写进历史和所有客户端队列。
//
// 两步在同一把锁内完成：如果先广播再更新历史，恰好在中间接入的客户端
// 会拿到「不含这一帧的历史」，之后就再也补不回来。
//
// isHeader 为真表示这帧是参数集（VPS），历史从它重开。
func (h *hub) publish(buf []byte, isHeader bool) {
	var drop []*client

	h.mu.Lock()

	if isHeader {
		h.hist = append([]byte{}, buf...)
	} else if h.hist != nil {
		h.hist = append(h.hist, buf...)
		if len(h.hist) > histLimit {
			log.Printf("历史缓冲超过 %d MB，作废，等下一个参数集", histLimit>>20)
			h.hist = nil
		}
	}

	for c := range h.clients {
		select {
		case c.ch <- buf:
		default:
			drop = append(drop, c)
		}
	}
	h.mu.Unlock()

	for _, c := range drop {
		log.Printf("客户端 %s 积压过多，断开", c.conn.RemoteAddr())
		h.remove(c)
	}
}
