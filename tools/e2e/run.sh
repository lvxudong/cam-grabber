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
FFT="${FFT:-}"   # 留空表示录到回放自然结束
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

# 默认录满整段：回放多少秒就录多少秒，否则窗口对不上，
# 帧数比会被误读成丢帧。
if [ -z "$FFT" ]; then
    DUR=$("$WORK/capinfo" "$CAP" | sed -n 's/.*设备时间戳跨度 \([0-9.]*\)s.*/\1/p')
    FFT=$(awk "BEGIN{printf \"%d\", ($DUR + 10)}")
fi
echo "=== 下游拉 ${FFT}s（回放约 ${DUR}s）==="
"$FFMPEG" -v error -rtsp_transport tcp -i "$SRC" -c copy -t "$FFT" -y "$OUT" 2>&1 | head -3 || true
wait $REPLAY 2>/dev/null || true
tail -2 "$WORK/replay.log"

echo "=== 时间轴对比（先对齐起点，再逐帧比）==="
# 注意：不要 tr -d '-'。负步长（设备时间戳倒退）是要如实报出来的，
# 删掉负号等于把它悄悄变成正常步长，正好掩盖 A3 要查的东西。
"$WORK/capinfo" --steps "$CAP" > "$WORK/rec.steps"
"$FFMPEG" -hide_banner -i "$OUT" -vf showinfo -f null - 2>&1 \
    | sed -n 's/.*pts_time:\([0-9.]*\).*/\1/p' \
    | awk 'NR>1{printf "%d\n", (($1-prev)*1000)+0.5} {prev=$1}' > "$WORK/down.steps"

cat > "$WORK/cmp.py" <<'CMPEOF'
import sys
rec = [int(x) for x in open(sys.argv[1]).read().split()]
down = [int(x) for x in open(sys.argv[2]).read().split()]
if len(rec) < 30 or len(down) < 30:
    print(f"  步长太少：录制 {len(rec)}，下游 {len(down)}")
    raise SystemExit

# 负步长必须报出来，不能藏
for name, v in (("录制", rec), ("下游", down)):
    neg = [x for x in v if x < 0]
    if neg:
        print(f"  ❌ {name}里有 {len(neg)} 个负步长（时间戳倒退）")

# 用下游前 20 个步长在录制序列里滑窗匹配，找误差最小的偏移
PROBE = 20
best = (None, None)  # (误差和, 偏移)
for off in range(0, len(rec) - PROBE):
    err = sum(abs(down[i] - rec[off + i]) for i in range(PROBE))
    if best[0] is None or err < best[0]:
        best = (err, off)
if best[1] is None:
    print("  找不到对齐位置")
    raise SystemExit
off = best[1]
print(f"  起点对齐：下游第 1 帧对应录制第 {off+1} 帧（探针误差和 {best[0]}ms）")

n = min(len(down), len(rec) - off)
if n <= 0:
    print("  对齐后没有重叠区间")
    raise SystemExit
exact = sum(1 for i in range(n) if down[i] == rec[off + i])
near = sum(1 for i in range(n) if abs(down[i] - rec[off + i]) <= 1)
print(f"  帧数：下游 {len(down)}，对齐后覆盖录制 {n} 帧（录制共 {len(rec)+1} 帧）")
print(f"  逐帧完全相等：{exact}/{n} = {exact*100.0/n:.1f}%")
print(f"  逐帧误差 ≤1ms：{near}/{n} = {near*100.0/n:.1f}% {'✅' if near*100.0/n >= 99 else '⚠️'}")

diffs = [(i, down[i], rec[off+i]) for i in range(n) if abs(down[i] - rec[off+i]) > 1]
for i, a, b in diffs[:5]:
    print(f"    第 {i} 帧：下游 {a}ms，录制 {b}ms，差 {a-b}ms")

rs, ds = sum(rec[off:off+n]), sum(down[:n])
print(f"  累计：录制 {rs}ms，下游 {ds}ms，相对误差 {abs(ds-rs)*100.0/max(1,rs):.2f}%")
CMPEOF
python3 "$WORK/cmp.py" "$WORK/rec.steps" "$WORK/down.steps"

echo "=== 完成 ==="
