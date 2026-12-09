// capinfo 统计录制文件的帧序列特征，用来判断「帧少了」是丢包还是摄像头降帧。
//
// 关键区别：
//   - 丢包：网络丢包后 gate 一直丢弃到下一个关键帧，帧号会出现跳变
//   - 降帧：摄像头自己降帧，帧号连续，但设备时间戳间隔本身变长
//
// 所以两项都要看：帧号连续性 + 设备时间戳间隔。
// 不能用「到达时间」代替设备时间戳——到达时间反映的是网络节奏，
// 不是摄像头出帧的节奏。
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
	args := os.Args[1:]
	stepsMode := false
	if len(args) > 0 && args[0] == "--steps" {
		stepsMode = true
		args = args[1:]
	}
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "用法: capinfo [--steps] <cap.hmfr>")
		os.Exit(1)
	}

	if stepsMode {
		if err := printSteps(args[0]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	f, err := os.Open(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer f.Close()
	r, err := record.Open(f)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	var (
		video, audio, key int
		firstDev, lastDev uint32
		devSeen           bool
		devSteps          []int64  // 设备时间戳间隔（毫秒）
		gaps              []uint32 // 帧号跳变（差值 > 1）
		dups              int
		prevVideoFrameNo  uint32
		videoSeen         bool
		gopSizes          []int
		curGOP            int
	)
	for {
		fr, _, err := r.Next()
		if err != nil {
			if err != io.EOF {
				fmt.Fprintln(os.Stderr, "读取中断:", err)
			}
			break
		}
		if fr.Kind == media.Audio {
			audio++
			continue
		}
		if fr.Kind != media.Video {
			continue
		}
		video++
		if fr.Key {
			key++
			if curGOP > 0 {
				gopSizes = append(gopSizes, curGOP)
			}
			curGOP = 0
		}
		curGOP++

		if !devSeen {
			firstDev, devSeen = fr.DevTS, true
		} else {
			d := int64(int32(fr.DevTS - lastDev))
			if len(devSteps) < 100000 {
				devSteps = append(devSteps, d)
			}
		}
		lastDev = fr.DevTS

		if videoSeen {
			switch d := int32(fr.FrameNo - prevVideoFrameNo); {
			case d == 1:
			case d <= 0:
				dups++
			default:
				gaps = append(gaps, uint32(d-1))
			}
		}
		prevVideoFrameNo = fr.FrameNo
		videoSeen = true
	}
	if curGOP > 0 {
		gopSizes = append(gopSizes, curGOP)
	}

	spanMS := int64(int32(lastDev - firstDev))
	fmt.Printf("  视频 %d 帧（关键帧 %d），音频 %d 帧\n", video, key, audio)
	if spanMS > 0 {
		fmt.Printf("  设备时间戳跨度 %.1fs，按设备时间算 %.2f fps\n",
			float64(spanMS)/1000, float64(video)*1000/float64(spanMS))
	}

	if len(devSteps) > 0 {
		stats(devSteps)
	}

	// 帧号连续性
	var lostTotal uint64
	for _, g := range gaps {
		lostTotal += uint64(g)
	}
	if len(gaps) == 0 && dups == 0 {
		fmt.Printf("  帧号：完全连续，没有丢帧 ✅\n")
	} else {
		fmt.Printf("  帧号：跳变 %d 次共 %d 帧，重复/回退 %d 次 ⚠️\n", len(gaps), lostTotal, dups)
	}

	if len(gopSizes) > 0 {
		s := append([]int(nil), gopSizes...)
		sort.Ints(s)
		fmt.Printf("  GOP 大小：中位 %d 帧，最小 %d，最大 %d（共 %d 个）\n",
			s[len(s)/2], s[0], s[len(s)-1], len(s))
	}
}

func stats(v []int64) {
	s := append([]int64(nil), v...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	var sum, sum2 float64
	for _, x := range s {
		sum += float64(x)
	}
	mean := sum / float64(len(s))
	for _, x := range s {
		sum2 += (float64(x) - mean) * (float64(x) - mean)
	}
	sd := 0.0
	if len(s) > 1 {
		sd = sqrt(sum2 / float64(len(s)-1))
	}
	over80 := 0
	for _, x := range s {
		if x > 80 {
			over80++
		}
	}
	fmt.Printf("  设备时间戳间隔：中位 %dms，均值 %.1fms，标准差 %.2fms，最大 %dms，>80ms 共 %d 次\n",
		s[len(s)/2], mean, sd, s[len(s)-1], over80)
}

func sqrt(x float64) float64 {
	if x <= 0 {
		return 0
	}
	z := x
	for i := 0; i < 30; i++ {
		z = (z + x/z) / 2
	}
	return z
}

// printSteps 输出视频帧的设备时间戳步长，每行一个。
// 用来和下游拉回来的帧间隔逐帧对比。
func printSteps(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r, err := record.Open(f)
	if err != nil {
		return err
	}
	var last uint32
	seen := false
	for {
		fr, _, err := r.Next()
		if err != nil {
			if err != io.EOF {
				return err
			}
			return nil
		}
		if fr.Kind != media.Video {
			continue
		}
		if seen {
			fmt.Println(int32(fr.DevTS - last))
		}
		last, seen = fr.DevTS, true
	}
}
