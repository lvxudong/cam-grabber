// replay 按录制文件里的真实节奏回放帧序列。
//
// 用途：没有摄像头时验证推流链路。喂给它的时间戳和真实抓包完全一致，
// 所以下游收到的帧间隔应该和录制时逐帧对得上——这是 A3 的判定依据。
//
// 用法：
//
//	replay --file cap.hmfr --publish rtsp://127.0.0.1:18554/haima-src?timeout=120
//	replay --file cap.hmfr --speed 4        # 4 倍速，快速跑完
//	replay --file cap.hmfr --stats 5s
package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/lvxudong/cam-grabber/internal/media"
	"github.com/lvxudong/cam-grabber/internal/publish"
	"github.com/lvxudong/cam-grabber/internal/record"
	"github.com/lvxudong/cam-grabber/internal/timeline"
)

func main() {
	file := flag.String("file", "", "录制文件（.hmfr）")
	pub := flag.String("publish", "", "推流地址；留空则只统计不推流")
	speed := flag.Float64("speed", 1, "回放倍速")
	flag.Parse()

	if *file == "" {
		log.Fatal("需要 --file")
	}
	if *speed <= 0 {
		log.Fatal("--speed 必须大于 0")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 回放结束后要主动取消，否则 Runner.Run 的协程永远不返回，
	// 外面的 wg.Wait() 会把整个进程卡住。
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	f, err := os.Open(*file)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	r, err := record.Open(f)
	if err != nil {
		log.Fatal(err)
	}

	var runner *publish.Runner
	if *pub != "" {
		// 音频编码从录制里读，不能写死。haima 的是 PCMA，qbb 的是 L16，
		// 写死的话回放 qbb 的录制会声明 PCMA 却发 L16 数据，音频变噪声。
		codec := detectAudioCodec(*file)
		if codec == 0 {
			log.Printf("警告：录制里没有音频帧，不推音频轨")
		} else {
			log.Printf("音频编码：%v", codec)
		}
		clk := &timeline.Clock{}
		defer func() { log.Printf("时间轴对齐 %d 次", clk.Aligns) }()
		runner = &publish.Runner{URL: *pub, Clock: clk,
			Audio: publish.AudioSpec{Codec: codec, Rate: 16000, Channels: 1}, Logf: log.Printf}
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); _ = runner.Run(ctx) }()
		defer wg.Wait()
	}

	var frames, video, audio, key int
	start := time.Now()
	var firstWall time.Time

	for {
		fr, wall, err := r.Next()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				log.Printf("读取中断：%v", err)
			}
			break
		}
		if firstWall.IsZero() {
			firstWall = wall
		}

		// 按录制时的相对到达时间回放
		due := start.Add(time.Duration(float64(wall.Sub(firstWall)) / *speed))
		select {
		case <-ctx.Done():
			// 这里必须 return：break 只跳出 select，循环会继续把所有剩下的帧
			// 一瞬间全推出去。那样设备时间往前跳好几秒、墙钟几乎没动，
			// 会触发时钟跳变检测并重新对齐。
			log.Printf("收到中断，回放 %d 帧后停止", frames)
			return
		case <-time.After(time.Until(due)):
		}

		frames++
		switch fr.Kind {
		case media.Video:
			video++
			if fr.Key {
				key++
			}
		case media.Audio:
			audio++
		}
		if runner != nil {
			runner.Push(fr)
		}
	}

	elapsed := time.Since(start)
	log.Printf("回放结束：%d 帧（视频 %d，其中关键帧 %d；音频 %d），耗时 %.1fs，实际 %.1f fps",
		frames, video, key, audio, elapsed.Seconds(), float64(video+audio)/elapsed.Seconds())
	// 等队列排空再取消，否则最后几帧会被 ctx 取消一起丢掉
	if runner != nil {
		runner.Idle(ctx)
	}
	cancel()
}

// detectAudioCodec 扫一遍录制文件，返回第一个音频帧的编码。
func detectAudioCodec(path string) media.Codec {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	r, err := record.Open(f)
	if err != nil {
		return 0
	}
	for {
		fr, _, err := r.Next()
		if err != nil {
			return 0
		}
		if fr.Kind == media.Audio {
			return fr.Codec
		}
	}
}
