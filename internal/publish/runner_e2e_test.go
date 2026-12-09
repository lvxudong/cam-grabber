package publish

// 集成测试：真实 go2rtc 作为接收端。
//
// go2rtc 的配置里必须先把流名声明成空源（`haima:` 后面不填），
// 推流才被接受；否则 ANNOUNCE 会被直接忽略。
//
// 没有 go2rtc 时整组跳过，不影响 CI。

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lvxudong/haima-grabber/internal/media"
)

func findGo2RTC(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("GO2RTC"); p != "" {
		return p
	}
	for _, p := range []string{
		"/Users/lvxudong/working/GWF/haima-cam/go2rtc/go2rtc",
		"/opt/homebrew/bin/go2rtc",
		"/usr/local/bin/go2rtc",
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath("go2rtc"); err == nil {
		return p
	}
	t.Skip("没有 go2rtc，跳过端到端测试（设置 GO2RTC 或装到常见路径）")
	return ""
}

// startGo2RTC 起一个只用于测试的 go2rtc，返回推流地址和 API 地址。
func startGo2RTC(t *testing.T, bin string) (pushURL, apiURL string) {
	t.Helper()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "go2rtc.yaml")
	// 端口用高位避免和本机已有的 go2rtc 冲突
	cfgBody := "api:\n  listen: \":21984\"\nrtsp:\n  listen: \":28554\"\nstreams:\n  haima:\n"
	if err := os.WriteFile(cfg, []byte(cfgBody), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-config", cfg)
	var logBuf strings.Builder
	cmd.Stdout, cmd.Stderr = &logBuf, &logBuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动 go2rtc: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		if t.Failed() {
			t.Logf("go2rtc 输出:\n%s", logBuf.String())
		}
	})

	apiURL = "http://127.0.0.1:21984"
	// 等 API 起来
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := exec.Command("curl", "-s", "-o", "/dev/null", apiURL).CombinedOutput(); err == nil {
			return "rtsp://127.0.0.1:28554/haima?timeout=120", apiURL
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("go2rtc 没起来:\n%s", logBuf.String())
	return "", ""
}

func mkVideo(frameNo uint32, key bool) media.Frame {
	au := realPAU()
	if key {
		au = realKeyAU()
	}
	return media.Frame{Kind: media.Video, Codec: 0x50, Key: key, FrameNo: frameNo, DevTS: frameNo * 50, Data: au}
}

// TestPublishBasic：首帧是 P 帧时不建流；关键帧到了才建；建流后 Opens == 1。
func TestPublishBasic(t *testing.T) {
	bin := findGo2RTC(t)
	pushURL, _ := startGo2RTC(t, bin)

	r := &Runner{URL: pushURL, Logf: t.Logf}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(ctx) }()

	// 先送一个 P 帧：此时还没有参数集，不应建流
	r.Push(mkVideo(1, false))
	time.Sleep(300 * time.Millisecond)
	if n := r.Opens.Load(); n != 0 {
		t.Fatalf("首帧是 P 帧时不应建流，Opens=%d", n)
	}

	// 送关键帧，应该建流
	r.Push(mkVideo(2, true))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && r.Opens.Load() == 0 {
		time.Sleep(50 * time.Millisecond)
	}
	if n := r.Opens.Load(); n != 1 {
		t.Fatalf("关键帧到了应建流一次，Opens=%d", n)
	}

	// 继续送数据，不应重复建流
	for i := uint32(3); i < 40; i++ {
		r.Push(mkVideo(i, i%20 == 0))
		time.Sleep(20 * time.Millisecond)
	}
	if n := r.Opens.Load(); n != 1 {
		t.Fatalf("不应重复建流，Opens=%d", n)
	}
	if d := r.Dropped.Load(); d != 0 {
		t.Fatalf("不应丢帧，Dropped=%d", d)
	}

	cancel()
	<-done
}

// TestSessionStartKeepsPublish：摄像头会话重连时，推流连接不动。
func TestSessionStartKeepsPublish(t *testing.T) {
	bin := findGo2RTC(t)
	pushURL, _ := startGo2RTC(t, bin)

	r := &Runner{URL: pushURL, Logf: t.Logf}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _ = r.Run(ctx) }()

	r.Push(mkVideo(1, true))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && r.Opens.Load() == 0 {
		time.Sleep(50 * time.Millisecond)
	}
	if r.Opens.Load() != 1 {
		t.Fatalf("应建流一次，Opens=%d", r.Opens.Load())
	}

	// 模拟摄像头会话重连
	r.SessionStart()
	for i := uint32(1); i < 30; i++ {
		r.Push(mkVideo(i, i == 1))
		time.Sleep(20 * time.Millisecond)
	}
	if n := r.Opens.Load(); n != 1 {
		t.Fatalf("会话重连后推流不应重建，Opens=%d", n)
	}

	cancel()
	<-done
}

// TestQueueDropCounted：队列满时要计数，不能静默丢。
func TestQueueDropCounted(t *testing.T) {
	r := &Runner{Logf: t.Logf}
	r.init()
	// 不启动 Run，队列会很快填满
	for i := 0; i < queueDepth+50; i++ {
		r.Push(mkVideo(uint32(i), i == 0))
	}
	if d := r.Dropped.Load(); d == 0 {
		t.Fatal("队列满时应计入 Dropped")
	}
}
