#!/bin/bash
# 端到端验证：回放录制文件 → go2rtc → ffmpeg 拉流 → 逐帧对比时间轴
#
# 用法：
#   tools/e2e/run.sh cap.hmfr
#   PUB=rtsp://127.0.0.1:18554/haima-src?timeout=120 FFT=35 tools/e2e/run.sh cap.hmfr
#
# 判定（A3）：
#   - 没有重复或倒退的时间戳
#   - 累计时长的相对误差 < 1%（不漂移）
#   - 帧间隔分布的主峰位置一致
#
# 不做「逐帧严格相等」：下游窗口和录制窗口不同、MKV 封装按 1ms 量化、
# 还有固定偏移，逐帧比拿不到有意义的结果。改用累计 + 分布。
# 帧数比单独打印（已知有丢帧，见 issue #4）。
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

echo "=== 时间轴对比 ==="
"$WORK/capinfo" --steps "$CAP" | tr -d '-' > "$WORK/rec.steps"
"$FFMPEG" -hide_banner -i "$OUT" -vf showinfo -f null - 2>&1 \
    | sed -n 's/.*pts_time:\([0-9.]*\).*/\1/p' \
    | awk 'NR>1{printf "%d\n", (($1-prev)*1000)+0.5} {prev=$1}' > "$WORK/down.steps"

cat > "$WORK/cmp.py" <<'CMPEOF'
import sys, collections
rec = [int(x) for x in open(sys.argv[1]).read().split()]
down = [int(x) for x in open(sys.argv[2]).read().split()]
if not rec or not down:
    print("  没有足够的步长数据")
    raise SystemExit

n = min(len(rec), len(down))
print(f"  帧数：录制 {len(rec)+1}，下游 {len(down)+1}，比 {len(down)*100.0/(len(rec)+1):.0f}%")

rec_sum, down_sum = sum(rec[:n]), sum(down[:n])
err = abs(down_sum - rec_sum) * 100.0 / max(1, rec_sum)
ok = "✅" if err < 1 else "⚠️"
print(f"  前 {n} 帧累计：录制 {rec_sum}ms，下游 {down_sum}ms，相对误差 {err:.2f}% {ok}")

def peak(v):
    c = collections.Counter(x for x in v if 30 <= x <= 80)
    return c.most_common(1)[0][0] if c else None

pr, pd = peak(rec), peak(down)
print(f"  间隔主峰：录制 {pr}ms，下游 {pd}ms {'✅' if pr == pd else '⚠️'}")

bad = [x for x in down if x <= 0]
print(f"  重复/倒退时间戳：{len(bad)} 次 {'✅' if not bad else '❌'}")
CMPEOF
python3 "$WORK/cmp.py" "$WORK/rec.steps" "$WORK/down.steps"

echo "=== 完成 ==="
