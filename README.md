# haima-grabber

海马爸比摄像头（TUTK/IOTC 协议）的 **Go 原生抓流客户端** —— 替代原来的 Docker + Android bionic 兼容层方案。

## 它解决什么问题

海马摄像头用 TUTK 私有 P2P 协议。原来的方案是把 Android 版 TUTK 库塞进 Docker 跑，启动慢（1-2 秒）、依赖 Docker。

这个工具用纯 Go 实现 TUTK 会话，**建流约 57 毫秒**，零依赖。

## 协议要点

```
UDP 32761  局域网发现（需在宿主机上做，容器看不到二层）
UDP 动态端口 TUTK 会话
  ├ IOTC 握手（session_ver 26 / SDK 3.4.1.0）
  ├ avClientStart(account="admin", password)
  └ START 序列：IOCTRL 255 / 511 / 768  ← 不发这个收不到媒体
```

**三个关键点：**

| 要点 | 说明 |
|---|---|
| **account 必须是 `admin`** | 用 UID 当账号只能拿到 640x360 |
| **必须发 START 序列** | `WriteCommand(255/511/768)`，不发只有控制帧 |
| **音频帧要过滤** | 784 字节那种不带起始码，混进视频流会破坏解码 |

## 用法

```bash
go build -o haima-grabber .

./haima-grabber \
  --mac  90:DE:80:0B:BB:78 \
  --uid  <tutk-uid> \
  --pass <tutk-password> \
  --port 5090
```

输出 `TCP :5090` 的裸 HEVC Annex-B。

### 自动发现 IP

和 [qbb-grabber](https://github.com/xudonlyu/qbb-grabber) 一样，直接读 macOS 内核 ARP 表按 MAC 找 IP。

## 接入 RTSP

```yaml
streams:
  haima: "exec:ffmpeg -f hevc -i tcp://127.0.0.1:5090 -c:v h264_videotoolbox -b:v 5M -f mpegts -"
```

## 已知限制

**VideoToolbox 硬解会拒绝部分 HEVC 流**（`hardware accelerator failed to decode picture`），需要 `-hwaccel none` 软解。软解 2560×1440 约占 27% 单核。

音频（G.711）尚未实现——TUTK 的音频在另一个 channel，库里有 `handleAudio` 可接。

## 依赖

`tutk/` 目录来自 [Mi-Bee-Studio/MiBeeNvr](https://github.com/Mi-Bee-Studio/MiBeeNvr) 的 `internal/tutk`。`slogx/` 是它的日志依赖。

## License

MIT
