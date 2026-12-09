package tutk

import (
	"sync"
	"testing"
	"time"
)

func TestReviewConcurrentStartAndACK(t *testing.T) {
	s, cli := newTestSession(t)
	defer cli.Close()
	c := &Conn{session: s}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 12; i++ {
			_ = c.SendCommand(255, []byte{0, 0})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 12; i++ {
			_ = s.SessionWrite(0, s.msgAckCounters())
		}
	}()
	wg.Wait()
}

func TestReviewReadPacket25(t *testing.T) {
	s, cli := newTestSession(t)
	defer cli.Close()
	c := &Conn{session: s}
	if got := s.handleChunk(buildMediaCmdKey(0, true, []byte{1, 2, 3}, 42, true), false); got != msgMediaFrame {
		t.Fatal("setup failed")
	}
	done := make(chan error, 1)
	go func() { _, err := c.ReadPacket(); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(100 * time.Millisecond):
		_ = s.Close()
		<-done
		t.Fatal("ReadPacket blocked with a complete frame already buffered")
	}
}
