package main

// 每个客户端一个发送队列，广播不阻塞 SDK 读循环。
//
// 阻塞写会把 ReadPacket 卡住，rawPkt 队列填满后 SDK 会静默丢帧。
// 整个读循环会卡住，KCP 窗口填满后开始丢包，所有客户端一起断流。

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

// writeLoop 按顺序消费队列。队列满说明客户端跟不上，直接断开，不拖累其它客户端。
func (c *client) writeLoop() {
	for {
		select {
		case <-c.done:
			return
		case buf := <-c.ch:
			c.conn.SetWriteDeadline(time.Now().Add(clientWriteWait))
			if _, err := c.conn.Write(buf); err != nil {
				log.Printf("客户端 %s 写入失败: %v", c.conn.RemoteAddr(), err)
				c.close()
				return
			}
		}
	}
}

type hub struct {
	mu      sync.Mutex
	clients map[*client]struct{}
	hist    []byte
}

func newHub() *hub {
	return &hub{clients: make(map[*client]struct{})}
}

// add 在锁内完成「取历史快照、入队、加入广播列表」三步，
// 保证客户端收到的字节序列是「历史 → 实时」，中间不漏帧也不乱序。
func (h *hub) add(conn net.Conn) *client {
	c := &client{
		conn: conn,
		ch:   make(chan []byte, clientQueueDepth),
		done: make(chan struct{}),
	}

	h.mu.Lock()
	if len(h.hist) > 0 {
		// 历史是完整的一段（从 VPS 起），直接入队
		c.ch <- h.hist
	}
	h.clients[c] = struct{}{}
	n := len(h.clients)
	h.mu.Unlock()

	log.Printf("客户端接入 %s（共 %d）", conn.RemoteAddr(), n)
	go c.writeLoop()
	return c
}

func (h *hub) remove(c *client) {
	h.mu.Lock()
	delete(h.clients, c)
	n := len(h.clients)
	h.mu.Unlock()
	c.close()
	log.Printf("客户端断开 %s（剩余 %d）", c.conn.RemoteAddr(), n)
}

// send 只做非阻塞投递。队列满说明该客户端跟不上，断开它。
func (h *hub) send(buf []byte) {
	var drop []*client

	h.mu.Lock()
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

func (h *hub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// resetHist 从参数集开始重开历史缓冲。
func (h *hub) resetHist(buf []byte) {
	h.mu.Lock()
	h.hist = append([]byte{}, buf...)
	h.mu.Unlock()
}

// appendHist 追加到历史缓冲。超过上限则作废，等下一个参数集。
func (h *hub) appendHist(buf []byte) {
	h.mu.Lock()
	if h.hist != nil {
		h.hist = append(h.hist, buf...)
		if len(h.hist) > histLimit {
			log.Printf("历史缓冲超过 %d MB，作废，等下一个参数集", histLimit>>20)
			h.hist = nil
		}
	}
	h.mu.Unlock()
}
