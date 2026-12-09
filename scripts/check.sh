#!/bin/bash
set -euo pipefail

# 被 .gitignore 忽略的 .go 文件意味着它永远不会被提交，
# 而 git 不会有任何提示。已经因为 `haima-grabber` 这条规则漏掉过
# 整个 cmd/haima-grabber/ 目录，这里从机制上拦住。
ignored=$(git ls-files --others --ignored --exclude-standard -- '*.go' 2>/dev/null || true)
if [ -n "$ignored" ]; then
    echo "以下 .go 文件被 .gitignore 忽略，不会被提交："
    echo "$ignored"
    exit 1
fi

# 未被跟踪的 .go 文件同样是漏提交的信号（编译产物除外）。
untracked=$(git ls-files --others --exclude-standard -- '*.go' 2>/dev/null || true)
if [ -n "$untracked" ]; then
    echo "以下 .go 文件还没加入 git："
    echo "$untracked"
    exit 1
fi

# 编译产物的可执行位会跟着提交进来；大文件会把仓库撑爆。
# 只允许这两个脚本是可执行的。
execed=$(git ls-files -s | awk '$1=="100755" {print $4}' | grep -v -E '^(scripts/check\.sh|tools/e2e/run\.sh)$' || true)
if [ -n "$execed" ]; then
    echo "以下文件带可执行位，不应该提交："
    echo "$execed"
    exit 1
fi

big=$(git ls-files -s | awk '{print $4}' | while read f; do
    s=$(git cat-file -s ":$f" 2>/dev/null || echo 0)
    if [ "$s" -gt 1048576 ]; then echo "$f ($((s/1024/1024))MB)"; fi
done || true)
if [ -n "$big" ]; then
    echo "以下文件超过 1MB，不应该提交："
    echo "$big"
    exit 1
fi

test -z "$(gofmt -l .)" || { gofmt -l .; echo "gofmt 未通过"; exit 1; }
go vet ./...
go test -race -count=2 -timeout 120s ./...
GOOS=darwin go build -o /dev/null ./...
GOOS=linux  go build -o /dev/null ./...
echo "check OK"
