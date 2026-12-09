package main

import (
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/lvxudong/haima-grabber/internal/media"
	"github.com/lvxudong/haima-grabber/internal/record"
)

func main() {
	f, _ := os.Open(os.Args[1])
	defer f.Close()
	r, _ := record.Open(f)
	var prev int64
	var d []int64
	var n, key int
	for {
		fr, wall, err := r.Next()
		if err != nil {
			if err != io.EOF {
				fmt.Println("err:", err)
			}
			break
		}
		if fr.Kind != media.Video {
			continue
		}
		n++
		if fr.Key {
			key++
		}
		now := wall.UnixNano() / 1000
		if prev != 0 {
			d = append(d, now-prev)
		}
		prev = now
	}
	sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
	var sum int64
	over80 := 0
	for _, x := range d {
		sum += x
		if x > 80000 {
			over80++
		}
	}
	fmt.Printf("  录制: %d 视频帧, %d 关键帧\n", n, key)
	fmt.Printf("  间隔: 中位数 %dms, 均值 %.1fms, >80ms 共 %d 次\n",
		d[len(d)/2]/1000, float64(sum)/float64(len(d))/1000, over80)
	fmt.Printf("  最小 %dms 最大 %dms\n", d[0]/1000, d[len(d)-1]/1000)
}
