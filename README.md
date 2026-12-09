# haima-grabber

海马爸比摄像头（TUTK/IOTC 协议）的抓流客户端，用 Go 实现。

建立 TUTK 会话后接收 HEVC 视频，输出裸 Annex-B 码流到 TCP 端口。

## 协议

```
ARP 表      按 MAC 查当前 IP
UDP 动态端口  TUTK 会话
  IOTC 握手，session_ver 26 / SDK 3.4.1.0
  avClientStart，account 填 admin
  START 序列：IOCTRL 255 / 511 / 768
```

实现中有三处需要注意：

- account 必须是 `admin`，用 UID 当账号只能拿到 640x360
- 必须发 START 序列，不发只能收到控制帧
- 音频帧（784 字节，不带起始码）要过滤掉，混进视频流会破坏解码

## 使用

```bash
go build -o haima-grabber .

./haima-grabber \
  --mac  90:DE:80:0B:BB:78 \
  --uid  <tutk-uid> \
  --pass <tutk-password> \
  --port   5090 \
  --listen 127.0.0.1
```

输出是 TCP 5090 上的裸 HEVC Annex-B 流。

凭据也可以从环境变量读取，避免出现在 `ps` 输出和 shell 历史里：

```bash
export HAIMA_UID=<tutk-uid>
export HAIMA_PASS=<tutk-password>
./haima-grabber --mac 90:DE:80:0B:BB:78
```

### IP 自动发现

`--mac` 会读系统 ARP 表找当前 IP，找不到时用 `--host`。

## 已知现象

**客户端从 GOP 中间接入时会花屏约 2 秒。**

推流是单向的：grabber 只有一条到 go2rtc 的连接，看不到下游有几个客户端、什么时候接入，所以无法按客户端做缓冲。go2rtc 收到新客户端时会请求关键帧，但那只对它自己拉流的源有效，对推流过来的源不起作用（mediamtx 和普通网络摄像头也一样）。

这个摄像头 2 秒一个关键帧，所以最坏情况是刚连上花 2 秒，之后解码器自己恢复。如果某个客户端对此敏感，在客户端那边处理——比如 Scrypted 的预缓冲会从关键帧开始。

## 接入 RTSP

```yaml
streams:
  haima: "exec:ffmpeg -f hevc -use_wallclock_as_timestamps 1 -i tcp://127.0.0.1:5090 -c:v h264_videotoolbox -b:v 5M -f mpegts -"
```

裸 HEVC 不带时间戳，`-use_wallclock_as_timestamps 1` 让 ffmpeg 按到达时间打戳，否则它按默认 25fps 均分，帧率一波动播放速度就不对。

## 帧尾长度

每帧末尾有 FRAMEINFO。上游 go2rtc 的小米分支按 32 字节处理，但这款设备的实测结果是 **24 字节**。

按 32 切会把每帧最后 8 字节视频数据当成帧尾丢掉。软件解码能容忍被截断的 CABAC 数据（画面右下角几个 CTU 花掉，不报错），VideoToolbox 会直接拒绝整帧并报 `hardware accelerator failed to decode picture`。

`session25.go` 里的 `frameInfoLen` 现在是 24，并带运行时校验：帧尾第一个字节必须是已知的编码类型，对不上会打一条日志。`tutk/frameinfo_test.go` 会检查切割后视频数据一个字节都不少。

换别的型号时如果发现画面异常，先看那条日志。

## 已知限制

音频还没实现。TUTK 的音频在另一个 channel，库里已有 `handleAudio`。

IP 自动发现依赖 ARP 表，只在本机近期和摄像头通信过时才有效。查不到时回退到 `--host`。

环境变量 `TUTK_KEEPALIVE=off` 可以关闭 TUTK 心跳。

## 安全

默认只监听 127.0.0.1。局域网其它设备也要取流时用 `--listen 0.0.0.0` 显式开放，程序本身没有鉴权。

## 依赖

`tutk/` 目录来自 [Mi-Bee-Studio/MiBeeNvr](https://github.com/Mi-Bee-Studio/MiBeeNvr) 的 `internal/tutk`，`slogx/` 是它的日志依赖。

## License

MIT

## 音画同步验收

「找离视频帧最近的音频帧」这个测法测不出同步——音频 50ms 一帧，最近的一帧必然在 25ms 以内，这是数据结构决定的，音频整体偏移 300ms 算出来也差不多。

要测同步，必须用同一个物理事件：

1. 在镜头前拍手，录 30 秒 MKV（`-c copy`，不要转码）
2. 逐帧找出「双手合拢」那一帧，记下它的 PTS
3. 在这段时间的音轨上找幅度峰值，记下它的 PTS
4. 两者相减，绝对值应小于 100ms
5. 换 3 个不同的时间点各做一次，避免偶然

```bash
ffmpeg -rtsp_transport tcp -i rtsp://127.0.0.1:18554/haima-src -c copy -t 30 clap.mkv
ffmpeg -i clap.mkv -vf "select='between(t,12,14)',showinfo" -f null -   # 定位合掌帧
ffmpeg -i clap.mkv -af "atrim=12:14,astats=metadata=1:reset=1,ametadata=print" -f null -  # 找峰值
```

## A3 的判定标准

「18fps 不是 20fps」不是缺陷。这个摄像头会在低光照下自动降帧，实测录制文件里帧号完全连续（一帧没丢），但设备时间戳间隔的中位数是 54ms，对应 17.95 fps。

所以判定标准是：

1. 录制文件里帧号连续（`tools/capinfo` 会打印）
2. 下游的帧间隔逐帧等于录制里的设备时间戳间隔（误差 ≤1ms 的比例 ≥ 99%）
3. 下游的累计时长和录制一致，相对误差 < 1%

不要求「20 ± 0.2 fps」，只要求「和设备时间戳推算出的帧率一致」。

`tools/e2e/run.sh` 会自动做这三项检查。要注意它必须录满整段（默认就是），只录一部分的话帧数比会被误读成丢帧。
