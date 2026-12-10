// qbbdump 连上亲宝宝摄像头，把每条媒体消息的头部信息打到 QBB_MEDIA_DUMP。
//
// 只用于 P1 的抓包分析：确认时间戳单位、AU 结构、音频格式。
// 不记录画面数据。
//
// 用法：
//
//	QBB_MEDIA_DUMP=/tmp/q.log \
//	QBB_DEV_ID=... QBB_LOCAL_KEY=... QBB_PASSWORD=... QBB_UID=... \
//	qbbdump --ip <摄像头 IP> --clarity 8 --seconds 60
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/lvxudong/cam-grabber/third_party/tuyalan"
)

func main() {
	ip := flag.String("ip", "", "摄像头 IP")
	clarity := flag.Uint("clarity", 8, "清晰度：2=720p 4=1080p 8=4K")
	seconds := flag.Duration("seconds", 60*time.Second, "抓多久")
	stats := flag.Duration("stats", 10*time.Second, "统计间隔")
	flag.Parse()

	if *ip == "" {
		log.Fatal("需要 --ip")
	}
	devID := os.Getenv("QBB_DEV_ID")
	localKey := os.Getenv("QBB_LOCAL_KEY")
	password := os.Getenv("QBB_PASSWORD")
	uid := os.Getenv("QBB_UID")
	if devID == "" || localKey == "" || password == "" || uid == "" {
		log.Fatal("需要环境变量 QBB_DEV_ID / QBB_LOCAL_KEY / QBB_PASSWORD / QBB_UID")
	}
	if os.Getenv("QBB_MEDIA_DUMP") == "" && os.Getenv("QBB_CTRL_DUMP") == "" {
		log.Fatal("需要设置 QBB_MEDIA_DUMP 或 QBB_CTRL_DUMP")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var video, audio int64
	cc := lan.ClientConfig{
		DeviceID: devID,
		LocalKey: localKey,
		Password: password,
		UID:      uid,
		IP:       *ip,
		Clarity:  uint32(*clarity),
		OnVideo:  func(*lan.VideoFrame) { atomic.AddInt64(&video, 1) },
		OnAudio:  func(*lan.AudioFrame) { atomic.AddInt64(&audio, 1) },
		OnClosed: func(err error) { log.Printf("会话结束：%v", err) },
	}

	c := lan.NewClient(cc)
	if err := c.Start(ctx); err != nil {
		log.Fatalf("连接失败：%v", err)
	}
	defer c.Close()
	log.Printf("已连接 %s，清晰度 %d，抓 %v", *ip, *clarity, *seconds)

	t := time.NewTimer(*seconds)
	defer t.Stop()
	tick := time.NewTicker(*stats)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Printf("中断：视频 %d，音频 %d", atomic.LoadInt64(&video), atomic.LoadInt64(&audio))
			return
		case <-t.C:
			log.Printf("结束：视频 %d，音频 %d", atomic.LoadInt64(&video), atomic.LoadInt64(&audio))
			return
		case <-tick.C:
			log.Printf("视频 %d，音频 %d", atomic.LoadInt64(&video), atomic.LoadInt64(&audio))
		}
	}
}
