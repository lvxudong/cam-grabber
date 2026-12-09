package lan

import (
	"encoding/hex"
	"sync"
	"testing"
)

func TestReviewMediaReaders(t *testing.T) {
	sub, _ := hex.DecodeString(shortSubHex)
	var wg sync.WaitGroup
	for _, cmd := range []uint32{CmdMediaAudio, CmdMediaVideo} {
		msg := buildMsg(cmd, sub, 40)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				mediaPayload(msg)
			}
		}()
	}
	wg.Wait()
}
