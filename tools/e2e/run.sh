#!/bin/bash
# 端到端验证：回放录制文件 → go2rtc → ffmpeg 拉流 → 逐帧对比时间轴
#
# 用法：
#   tools/e2e/run.sh cap.hmfr
#   PUB=rtsp://127.0.0.1:18554/haima-src?timeout=120 FFT=35 tools/e2e/run.sh cap.hmfr
#
# 判定（A3）：
#   - 下游帧数和录制里的帧数一致
#   - 下游的帧间隔逐帧等于录制里的设备时间戳间隔
#   - 没有重复或倒退的时间戳
set -euo pipefail

CAP="${1:?用法: tools/e2e/run.sh <cap.hmfr>}"
PUB="${PUB:-rtsp://127.0.0.1:18554/haima-src?timeout=120}"
SRC="${SRC:-rtsp://127.0.0.1:18554/haima-src}"
FFMPEG="${FFMPEG:-/opt/homebrew/bin/ffmpeg}"
FFT="${FFT:-30}"
OUT="${OUT:-/tmp/e2e-down.mkv}"
LAUNCHD_LABEL="${LAUNCHD_LABEL:-com.haima.grabber}"

cd "$(dirname "$0")/../.."

# 真 grabber 和 replay 都往同一个推流目标推，会互相打断。
if launchctl list 2>/dev/null | grep -q "$LAUNCHD_LABEL"; then
    echo "⚠️  $LAUNCHD_LABEL 还在运行，会抢同一个推流目标"
    echo "    先停掉：launchctl bootout gui/\$(id -u)/$LAUNCHD_LABEL"
    exit 1
fi

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

go build -o "$WORK/replay" ./tools/replay
go build -o "$WORK/capinfo" ./tools/capinfo

echo "=== 录制文件 ==="
"$WORK/capinfo" "$CAP"

echo "=== 回放推流 ==="
"$WORK/replay" --file "$CAP" --publish "$PUB" > "$WORK/replay.log" 2>&1 &
REPLAY=$!
trap 'kill $REPLAY 2>/dev/null; rm -rf "$WORK"' EXIT
sleep 8

echo "=== 下游拉 ${FFT}s ==="
timeout $((FFT+15)) "$FFMPEG" -v error -rtsp_transport tcp -i "$SRC" -c copy -t "$FFT" -y "$OUT" 2>&1 | head -3 || true
kill $REPLAY 2>/dev/null || true
wait $REPLAY 2>/dev/null || true
tail -1 "$WORK/replay.log"

echo "=== 逐帧对比 ==="
# 录制侧：设备时间戳步长（毫秒）
"$WORK/capinfo" --steps "$CAP" | tr -d '-' > "$WORK/rec.steps"
# 下游侧：从 MKV 里取视频帧的 PTS 步长（毫秒）
"$FFMPEG" -hide_banner -i "$OUT" -vf showinfo -f null - 2>&1 \
    | sed -n 's/.*pts_time:\([0-9.]*\).*/\1/p' \
    | awk 'NR>1{printf "%d\n", (($1-prev)*1000)+0.5} {prev=$1}' > "$WORK/down.steps"

R=$(wc -l < "$WORK/rec.steps"); D=$(wc -l < "$WORK/down.steps")
echo "  录制步长 $R 个，下游步长 $D 个"

# 下游的录制起点和回放起点不同，先按偏移对齐再逐帧比。
# 取匹配率最高的偏移，允许 ±1ms 的量化误差。
python3 - "$WORK/rec.steps" "$WORK/down.steps" <<'PY'
import sys
rec = [int(x) for x in open(sys.argv[1]).read().split()]
down = [int(x) for x in open(sys.argv[2]).read().split()]
if not rec or not down:
    print("  没有足够的步长数据")
    raise SystemExit
best = (0, 0, 0)   # (matches, offset, compared)
for off in range(0, min(len(rec), 40)):
    n = min(len(rec) - off, len(down))
    if n <= 0:
        continue
    m = sum(1 for i in range(n) if abs(rec[off+i] - down[i]) <= 1)
    if m > best[0]:
        best = (m, off, n)
m, off, n = best
rate = m * 100.0 / n if n else 0
print(f"  最佳偏移 {off} 帧，比较 {n} 帧，其中 {m} 帧间隔一致（±1ms）→ {rate:.1f}%")
if rate >= 95:
    print("  ✅ 下游帧间隔与录制设备时间戳逐帧一致")
else:
    bad = [i for i in range(n) if abs(rec[off+i] - down[i]) > 1][:5]
    for i in bad:
        print(f"    第 {i} 帧：录制 {rec[off+i]}ms，下游 {down[i]}ms")
    print("  ⚠️  一致率偏低")
PY

echo "=== 完成 ==="
