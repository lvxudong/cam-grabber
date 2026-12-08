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

## 接入 RTSP

```yaml
streams:
  haima: "exec:ffmpeg -f hevc -use_wallclock_as_timestamps 1 -i tcp://127.0.0.1:5090 -c:v h264_videotoolbox -b:v 5M -f mpegts -"
```

裸 HEVC 不带时间戳，`-use_wallclock_as_timestamps 1` 让 ffmpeg 按到达时间打戳，否则它按默认 25fps 均分，帧率一波动播放速度就不对。

## 硬件解码

macOS 的 VideoToolbox 会拒绝部分 HEVC 码流，报 `hardware accelerator failed to decode picture`。用 `-hwaccel none` 软解，2560x1440 约占 27% 单核。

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
