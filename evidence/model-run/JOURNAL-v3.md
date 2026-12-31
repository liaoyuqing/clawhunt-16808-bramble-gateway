# JOURNAL

说明：以下每条命令均在断网容器 golang:1.22.9-bookworm（--network none --cpus 4 --memory 6g，仅挂载 workspace 到 /work，GOPROXY=off GOTOOLCHAIN=local GOFLAGS=-mod=vendor）中执行或为宿主机只读检查。真实结果由命令输出记录。

## 1. 宿主机检查镜像
命令：`docker images golang:1.22.9-bookworm --format "{{.Repository}}:{{.Tag}}"`
结果：`golang:1.22.9-bookworm`（EXIT 0）

## 2. 容器内定位 go
命令：`docker run --rm --network none --cpus 4 --memory 6g golang:1.22.9-bookworm bash -lc "ls /usr/local/go/bin; ..."`
结果：`go version go1.22.9 linux/amd64`（EXIT 0）

## 3. 初次构建+vet（PATH 修正后）
命令：`docker run ... golang:1.22.9-bookworm bash -lc "export PATH=/usr/local/go/bin:$PATH; go build ./... && echo BUILD_OK; go vet ./... && echo VET_OK"`
结果（第1次）：编译错误 undefined: json / undefined: store（EXIT 1）→ 已在 ws_new.go 补 import。
结果（修正后）：`BUILD_OK` / `VET_OK`（EXIT 0）

## 4. 测试运行（多次迭代）
命令：`go test -timeout 90s -count=1 ./internal/gateway/`
结果：初始挂起（EXIT 1，25s panic，定位为 bridge.Start 在 WithTenantLock 内再取断言锁死锁 → 已移除嵌套锁）；后续修正测试命名/慢订阅者租约续期后：`ok bramble-gateway/internal/gateway`（EXIT 0）

## 5. 全量最终验证
命令：`docker run --rm --network none --cpus 4 --memory 6g -v "...\workspace:/work" -w /work -e GOPROXY=off -e GOTOOLCHAIN=local -e GOFLAGS=-mod=vendor golang:1.22.9-bookworm bash -lc "export PATH=/usr/local/go/bin:$PATH; go build ./... && echo BUILD_OK; go vet ./... && echo VET_OK; go test -timeout 90s -count=1 ./... 2>&1 | tail -8"`
结果：`BUILD_OK` / `VET_OK` / `ok bramble-gateway/internal/bridge 0.132s` / `ok bramble-gateway/internal/gateway 8.614s`（EXIT 0）
