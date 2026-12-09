#!/bin/bash
# 端到端验证：回放录制文件 → go2rtc → ffmpeg 拉流 → 对比时间轴
#
# 用法：
#   tools/e2e/run.sh cap.hmfr              # 推流到默认 go2rtc
#   PUB=rtsp://127.0.0.1:18554/haima-src?timeout=120 FFT=35 tools/e2e/run.sh cap.hmfr
#
# 判定（A3）：
#   - 下游收帧数 ≈ 录制时长 × 录制帧率
#   - 下游帧间隔和录制逐帧一致（不额外丢帧）
#   - 没有重复或倒退的时间戳
set -euo pipefail

# 真 grabber 和 replay 都往同一个推流目标推，会互相打断。
if launchctl list 2>/dev/null | grep -q com.gwf.haima-grabber; then
    echo "⚠️  com.gwf.haima-grabber 还在运行，会抢同一个推流目标"
    echo "    先停掉：launchctl bootout gui/\$(id -u)/com.gwf.haima-grabber"
    exit 1
fi

CAP="${1:?用法: tools/e2e/run.sh <cap.hmfr>}"
PUB="${PUB:-rtsp://127.0.0.1:18554/haima-src?timeout=120}"
SRC="${SRC:-rtsp://127.0.0.1:18554/haima-src}"
FFMPEG="${FFMPEG:-/opt/homebrew/bin/ffmpeg}"
FFT="${FFT:-30}"
OUT="${OUT:-/tmp/e2e-down.mkv}"

cd "$(dirname "$0")/../.."
go build -o /tmp/e2e-replay ./tools/replay
go build -o /tmp/e2e-capinfo ./tools/capinfo

echo "=== 录制文件 ==="
CAPINFO=$(/tmp/e2e-capinfo "$CAP")
echo "$CAPINFO"

echo "=== 回放推流 ==="
/tmp/e2e-replay --file "$CAP" --publish "$PUB" > /tmp/e2e-replay.log 2>&1 &
REPLAY=$!
sleep 8

echo "=== 下游拉 ${FFT}s ==="
timeout $((FFT+15)) "$FFMPEG" -v error -rtsp_transport tcp -i "$SRC" -c copy -t "$FFT" -y "$OUT" 2>&1 | head -3 || true
wait $REPLAY 2>/dev/null || true
tail -1 /tmp/e2e-replay.log

echo "=== 下游时间轴 ==="
/Users/lvxudong/working/GWF/py312/bin/python3 - "$OUT" <<'PY'
import subprocess, re, sys, collections
out = subprocess.run(["/opt/homebrew/bin/ffmpeg","-hide_banner","-i",sys.argv[1],
                      "-vf","showinfo","-f","null","-"],
                     capture_output=True, text=True).stderr
tss=[float(m) for m in re.findall(r'pts_time:([0-9.]+)', out)]
if len(tss)<2:
    print("  ❌ 没有视频帧"); sys.exit(1)
d=[round(tss[i+1]-tss[i],4) for i in range(len(tss)-1)]
dup=[x for x in d if x<=0]
print(f"  帧数 {len(tss)}, 时长 {tss[-1]-tss[0]:.1f}s, 平均 {len(tss)/(tss[-1]-tss[0]):.2f} fps")
print(f"  重复/倒退时间戳: {len(dup)} 次 {'❌' if dup else '✅'}")
print(f"  间隔分布(ms): {dict(sorted(collections.Counter(round(x*1000) for x in d).items())[:6])}")
PY

echo "=== 完成 ==="
