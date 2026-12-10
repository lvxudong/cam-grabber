# cam-grabber

两台家用摄像头的取流客户端，用 Go 实现。各自建立到摄像头的局域网会话，把
HEVC 和音频以 RTSP RECORD 推给 [go2rtc](https://github.com/AlexxIT/go2rtc)，
再由 go2rtc 转成 H.264 分发给 HomeKit 等下游。

不经过厂商云端，不使用 TURN，也不依赖 App 运行。

| 目录 | 摄像头 | 协议 |
|---|---|---|
| `cmd/haima-grabber` | 海马爸比 | TUTK / IOTC |
| `cmd/qbb-grabber` | 亲宝宝 | 涂鸦 LAN（TCP 6668 + KCP/UDP） |

## 架构

```
海马爸比 ──TUTK──────────────┐
                             │  haima-grabber
                             │    tutk/            会话、帧尾解析
                             │    internal/camera/ 会话循环、START 重发、看门狗
                             │    internal/gate/   按帧号检测丢帧
                             │
                             ├──▶ RTSP RECORD ──▶ go2rtc :18554 ──▶ haima      H.264 2560x1440
                             │      HEVC + PCMA                     haima-sub  H.264 1280x720
                             │
亲宝宝 ───涂鸦 LAN───────────┤  qbb-grabber
                             │    third_party/tuyalan/  涂鸦协议
                             │    internal/source/tuyacam/  AU 组装、L16 转换
                             │
                             └──▶ RTSP RECORD ──▶ go2rtc :18554 ──▶ qbb        H.264 3840x2160
                                    HEVC + L16                        qbb-sub    H.264 1280x720
```

两台摄像头共用这些包：

```
internal/media     Frame 类型（视频/音频、编码、时间戳、载荷）
internal/timeline  设备毫秒时间戳 → 单调输出时间轴
internal/publish   RTSP RECORD 推流、断线重连、参数集变化时重建
internal/record    帧录制与回放
internal/source    Sink 接口
tools/             capinfo、replay、e2e、qbbdump
```

两个可执行文件是独立的，一个进程崩了不影响另一个，各自由 launchd 守护。

## 两台摄像头的色彩范围不同（已知问题）

**接入新摄像头时，`pix_fmt` 和 `color_range` 要和分辨率、帧率一起查：**

```bash
for s in haima-src qbb-src haima qbb; do
  printf "%-10s " $s
  ffprobe -v error -rtsp_transport tcp -select_streams v \
    -show_entries stream=pix_fmt,color_range -of csv=p=0 rtsp://127.0.0.1:18554/$s
done
```

实测结果：

| 流 | pix_fmt | color_range |
|---|---|---|
| `haima-src` | `yuvj420p` | **pc（full，0-255）** |
| `qbb-src` | `yuv420p` | **tv（limited，16-235）** |
| `haima` | `yuvj420p` | pc |
| `qbb` | `yuv420p` | tv |

**这是摄像头自己的编码设置，转码链路原样保留。**

### 现象：HomeKit 的 snapshot 会发黑

从直播界面退回主界面时，主界面的 snapshot 会变成**退出那一帧的黑化版**，等 snapshot 刷新才恢复。**qbb 没有这个问题**，因为它是 limited range。

**原因**：HomeKit 拿直播最后一帧做 snapshot 时按 limited 解。`haima` 的 full range 数据被当成 limited 展开，暗部被压死（实测暗部占比从 5% 涨到 7%，相对增加 40%）。

### 为什么不修

**能修，但只能用 CPU。** 把 `haima` / `haima-sub` 两路改成：

```
-vf zscale=rangein=full:range=limited,format=yuv420p[,scale=W:H]
```

**实测 CPU 代价：**

| 配置 | 四路合计 |
|---|---|
| 现在（纯 GPU） | **17.7%** |
| 加 range 转换 | **约 47%** |

**原因：`zscale` / `scale` 只能用 CPU，帧要从 GPU 下载回内存，转换完再传回去编码。`-hwaccel_output_format videotoolbox_vld` 也因此用不了（和 CPU 滤镜不兼容）。**

### 硬件做不了

**`scale_vt` 是唯一的 VideoToolbox 滤镜，它只有 `w` / `h` / `color_matrix` / `color_primaries` / `color_transfer`——没有 `in_range` / `out_range`。**

**这三个色彩参数是「色彩空间定义」，不是「范围映射」。** 实测加 `color_matrix=bt709` 之后输出仍然是 `yuv420p(pc)`。

**更根本的限制：这个 ffmpeg 里 VideoToolbox 只有一个像素格式 `videotoolbox_vld`，没有 full-range 变体。** 底层 `CVPixelFormat` 确实区分 `420YpCbCr8BiPlanarFullRange` 和 `...VideoRange`，但 ffmpeg 的 vt 滤镜只接了后者。

**改 SPS 里 VUI 的 `video_full_range_flag` 也没用**——那只是告诉解码器「这是什么范围」，不改变像素值，而 HomeKit 恰好就是忽略了这个标记。

### 如果必须修，可选的方向

1. **只转 HomeKit 实际用的那一路** —— 成本减半，但要先确认哪一路影响 snapshot
2. **先转一次再分发** —— 起一路 `haima-ranged` 做一次 range 转换（硬件 HEVC 编码），两路从它拉流。省掉一次下载往返，但多一次 HEVC 重编码，画质会掉
3. **改 Scrypted** —— 在它那边处理，不占本机 CPU

**当前选择：不修。snapshot 偶尔发黑比 30% 的常驻 CPU 划算。**

## 自动发现

两个程序都可以不写死 IP：按设备身份（TUTK 用 UID，涂鸦用 devId）在局域网里找摄像头当前的 IP。**只用协议自带的发现机制，不扫网段，不调用外部命令。**

```
TUTK  UDP 32761 广播 stageBroadcast 搜索包，应答里偏移 16 是 UID
涂鸦  UDP 6666/6667/7000 监听，往 7000 广播 REQ_DEVINFO（cmd 0x25）
```

**发现只负责找 IP，不负责认证**——拿到的地址后面还要走完整的握手。所以即使局域网里有人伪造广播，也只会连接失败，不会连错设备。

`--ip` / `--host` 现在是可选的：作为初始 IP 和发现失败时的兜底。**做了 DHCP 地址保留的话冷启动更快，也不依赖广播，推荐但不再是必须。**

| 参数 | 默认 | 说明 |
|---|---|---|
| `--discover` | true | 设为 false 完全回到固定 IP 的行为 |
| `--discover-timeout` | 5s（TUTK）/ 4s（涂鸦） | 单次发现的超时 |

发现只在连不上时触发。认证失败（密码或 localKey 错）不触发，免得配错参数时不停地广播。

实测：TUTK 32ms 找到，涂鸦 64ms 找到（涂鸦要先发探测，摄像头才回）。

**macOS 防火墙**：如果开着「应用程序防火墙」，涂鸦需要的被动监听会被拦截，而 grabber 由 launchd 启动，不会弹出授权提示，结果是静默收不到广播。要么在「系统设置 → 网络 → 防火墙 → 选项」里把 grabber 加进允许列表，要么每次编译后执行 `codesign -s - <二进制路径>`。TUTK 的应答是回给我们自己发出请求的那个 socket 的，不受这个影响。

## 构建

```bash
go build ./cmd/haima-grabber
go build ./cmd/qbb-grabber
```

## 运行

凭据只从环境变量读取，不提供命令行参数，避免出现在 `ps` 输出和 shell 历史里。

```bash
# 海马爸比
export HAIMA_UID=<TUTK UID>
export HAIMA_PASS=<TUTK 密码>
./haima-grabber --host <摄像头 IP> \
  --publish 'rtsp://127.0.0.1:18554/haima-src?timeout=120'

# 亲宝宝
export QBB_LOCAL_KEY=<localKey>
export QBB_PASSWORD=<设备密码>
export QBB_UID=<UID>              # 2026-12 之后的固件会校验
./qbb-grabber --ip <摄像头 IP> --dev-id <设备 ID> --clarity 8 \
  --publish 'rtsp://127.0.0.1:18554/qbb-src?timeout=120'
```

常用参数：

```
--publish         推流地址
--record-frames   同时把帧录到文件（排障用）
--stats-interval  统计打印间隔，默认 60 秒，排查时调成 10s
--clarity         qbb 专用，2=720p 4=1080p 8=4K
```

统计行每项是「本周期新增(累计)」：

```
stats: sessions=+0(1) video_aus=+300(1010) audio=+938(3737) aud_dropped=+0(0)
       sei_dropped=+0(0) fu_incomplete=+0(0) unknown=+0(0) no_vcl=+0(0)
       audio_dropped=+0(0) publish_opens=+0(1) queue_dropped=+0(0)
```

## go2rtc 配置

两个 `-src` 是空源，go2rtc 只有在源被声明过的情况下才接受推流。

```yaml
log:
  level: warn

# 只监听本机。这个 API 可以添加 exec: 源，等于本机任意命令执行。
api:
  listen: "127.0.0.1:1984"

rtsp:
  listen: ":18554"

# 指定 ffmpeg 路径，不依赖 PATH（launchd 启动的进程没有 Homebrew 目录）
ffmpeg:
  bin: /opt/homebrew/bin/ffmpeg

streams:
  # 两台 grabber 的推流目标
  haima-src:
  qbb-src:

  # 主流保持摄像头原始分辨率，只有 sub 流缩放
  haima: "exec:/opt/homebrew/bin/ffmpeg -nostdin -loglevel error -probesize 500000 -analyzeduration 500000 -hwaccel videotoolbox -hwaccel_output_format videotoolbox_vld -rtsp_transport tcp -i rtsp://127.0.0.1:18554/haima-src -c:v h264_videotoolbox -profile:v high -b:v 5M -maxrate 8M -bufsize 2M -force_key_frames expr:gte(t,n_forced*2) -g 50 -realtime 1 -prio_speed 1 -c:a aac -b:a 64k -ar 16000 -ac 1 -fflags +genpts -f mpegts -"

  haima-sub: "exec:/opt/homebrew/bin/ffmpeg -nostdin -loglevel error -probesize 500000 -analyzeduration 500000 -hwaccel videotoolbox -hwaccel_output_format videotoolbox_vld -rtsp_transport tcp -i rtsp://127.0.0.1:18554/haima-src -vf scale_vt=w=1280:h=720 -c:v h264_videotoolbox -profile:v high -b:v 1M -maxrate 1500k -bufsize 2M -force_key_frames expr:gte(t,n_forced*2) -g 50 -realtime 1 -prio_speed 1 -c:a aac -b:a 48k -ar 16000 -ac 1 -fflags +genpts -f mpegts -"

  qbb: "exec:/opt/homebrew/bin/ffmpeg -nostdin -loglevel error -probesize 500000 -analyzeduration 500000 -hwaccel videotoolbox -hwaccel_output_format videotoolbox_vld -rtsp_transport tcp -i rtsp://127.0.0.1:18554/qbb-src -c:v h264_videotoolbox -profile:v high -b:v 12M -maxrate 16M -bufsize 4M -force_key_frames expr:gte(t,n_forced*2) -g 50 -realtime 1 -prio_speed 1 -c:a aac -b:a 64k -ar 16000 -ac 1 -fflags +genpts -f mpegts -"

  qbb-sub: "exec:/opt/homebrew/bin/ffmpeg -nostdin -loglevel error -probesize 500000 -analyzeduration 500000 -hwaccel videotoolbox -hwaccel_output_format videotoolbox_vld -rtsp_transport tcp -i rtsp://127.0.0.1:18554/qbb-src -vf scale_vt=w=1280:h=720 -c:v h264_videotoolbox -profile:v high -b:v 1M -maxrate 1500k -bufsize 2M -force_key_frames expr:gte(t,n_forced*2) -g 50 -realtime 1 -prio_speed 1 -c:a aac -b:a 48k -ar 16000 -ac 1 -fflags +genpts -f mpegts -"
```

配置里有几处不能省：

- `-hwaccel_output_format videotoolbox_vld` 让解码后的帧留在 GPU 上。写成 `videotoolbox` 会报 `Unrecognised hwaccel output format`，输出 0 字节，CPU 也显示 0%——看起来像省了 CPU，其实是根本没工作。和 `-vf scale_vt` 配合，转码全程不下载回内存，1440p 那路从 6.9% 降到 3.4%。
- `-force_key_frames expr:gte(t,n_forced*2)` 按时间强制关键帧，`-g 50` 只作为上限。不能按帧数取——帧率会变。
- `-c:a aac`：MPEG-TS 装不了 PCMA 和 L16，不显式指定的话 ffmpeg 会悄悄转成 mp2，下游没声音。
- `api` 只监听 127.0.0.1。

## 已知现象

客户端从 GOP 中间接入会花屏约 2 秒。推流是单向的：grabber 只有一条到
go2rtc 的连接，看不到下游有几个客户端、什么时候接入，所以无法按客户端做
缓冲。go2rtc 收到新客户端时会请求关键帧，但那只对它自己拉流的源有效，对
推流过来的源不起作用（mediamtx 和普通网络摄像头也一样）。关键帧间隔 2 秒，
所以最坏情况是刚连上花 2 秒，之后解码器自己恢复。对花屏敏感的客户端可以
在客户端侧处理，比如 Scrypted 的预缓冲会从关键帧开始。

摄像头的输出帧率随光照变化。同一台设备实测过 20.0、16.5、12.5 fps 三个值，
间隔在 50ms 和 80ms 之间跳。所以验收标准是「下游帧间隔和同一时段的录制逐帧
一致」，不看绝对帧率。

## 协议笔记

### TUTK（海马爸比）

```
ARP 表      按 MAC 查当前 IP
UDP 动态端口  TUTK 会话
  IOTC 握手，session_ver 26 / SDK 3.4.1.0
  avClientStart，account 填 admin
  START 序列：IOCTRL 255 / 511 / 768
```

- account 必须是 `admin`，用 UID 当账号只能拿到 640x360
- 必须发 START 序列，不发只能收到控制帧
- 每帧末尾的 FRAMEINFO 是 24 字节，不是上游小米分支的 32。按 32 切会把每帧
  最后 8 字节视频数据当帧尾丢掉，软件解码能容忍（画面右下角几个 CTU 花掉），
  VideoToolbox 会直接拒绝整帧并报 `hardware accelerator failed to decode picture`
- 音频是 G.711 A-law，16 kHz 单声道

### 涂鸦 LAN（亲宝宝）

```
TCP 6668     涂鸦 3.5 帧格式，AES-GCM 加密
             302 信令（path=lan）、ICE/STUN、KCP over UDP
```

- GCM 的 IV 是设备 UUID 前 12 个字符的大写 ASCII
- KCP conv 0 是控制通道，1 和 2 是媒体通道；消息长度字段已经不含 20 字节 HMAC
- 视频时间戳有两种子头格式，长格式在 `[8:12]`、短格式在 `[0:4]`，都是大端毫秒。
  长格式 `[4:12]` 不能当成一个 LE64 读
- 一帧 4K 画面会切成 2 个 slice，帧边界要按 H.265 的
  `first_slice_segment_in_pic_flag` 判断，不能靠时间戳变化
- 音频是 16 位小端 PCM，每帧 512 字节（256 采样 = 16ms）。RTP 的 L16 要求大端，
  推流前要两两交换字节
- `VideoFrame.FPS` 字段不可信，不要用它做任何换算

## 工具

```
tools/capinfo   统计录制文件的帧数、关键帧数、设备时间戳间隔、帧号连续性
tools/replay    按录制文件的真实节奏回放并推流，没有摄像头时用它验证链路
tools/e2e       replay → go2rtc → ffmpeg 拉流 → 逐帧对比时间轴
tools/qbbdump   连涂鸦摄像头，把每条媒体消息的头部信息打到 QBB_MEDIA_DUMP
```

## 验收标准

`tools/e2e/run.sh` 会自动检查这几项：

1. 录制文件里帧号连续（`tools/capinfo` 打印）
2. 下游的帧间隔逐帧等于录制里的设备时间戳间隔，误差 ≤1ms 的比例 ≥99%
3. 下游累计时长和录制一致，相对误差 <1%

不要求固定的帧率。要注意 e2e 必须录满整段（默认就是），只录一部分的话帧数比
会被误读成丢帧。

音画同步不能用「找最近的音频帧」来测——音频 50ms 一帧，最近的一帧必然在
25ms 以内，这是数据结构决定的，音频整体偏移 300ms 算出来也差不多。要用同一个
物理事件：

1. 在镜头前拍手，录 30 秒 MKV（`-c copy`，不要转码）
2. 逐帧找出「双手合拢」那一帧，记下 PTS
3. 在这段时间的音轨上找幅度峰值，记下 PTS
4. 两者相减，绝对值应小于 100ms
5. 换 3 个不同的时间点各做一次

```bash
ffmpeg -rtsp_transport tcp -i rtsp://127.0.0.1:18554/qbb-src -c copy -t 30 clap.mkv
ffmpeg -i clap.mkv -vf "select='between(t,12,14)',showinfo" -f null -
ffmpeg -i clap.mkv -af "atrim=12:14,astats=metadata=1:reset=1,ametadata=print" -f null -
```

## 提交前检查

```bash
scripts/check.sh
```

它跑 gofmt、go vet、`go test -race -count=2 -timeout 120s`、darwin 和 linux 的
编译，另外拦两类问题：被 `.gitignore` 忽略的 `.go` 文件（`qbb-grabber` 这种
不带前导斜杠的规则会把整个 `cmd/qbb-grabber/` 目录吃掉，git 不会有任何提示），
以及超过 1MB 的文件和意外的可执行位。

## 依赖

`tutk/` 来自 [Mi-Bee-Studio/MiBeeNvr](https://github.com/Mi-Bee-Studio/MiBeeNvr)
的 `internal/tutk`，`slogx/` 是它的日志依赖。

`third_party/tuyalan/` 来自 thekoma/aventproxy 的
`avent-webrtc-bridge/pkg/lan`，MIT。在它之上做过读缓冲加大、读取失败计数、
candidate 帧可选独立 IV、KCP 消息长度处理等修改，见该目录下的 `NOTICE`。

## License

MIT
