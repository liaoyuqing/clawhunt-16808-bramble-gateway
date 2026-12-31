你是 Bramble 网关任务的试做开发者。工作目录：<trial-root>。

## 你得到的
- `model-trial-3\workspace\`：公开 starter 骨架（唯一来源是仓库 HEAD 的 environment/workspace 原样拷贝；570 文件，含 vendor）。
- `model-trial-3\instruction.md`：当前修正后的任务说明（题面）。
没有别的。**隐藏判分场景、参考解、参考补丁、任何模型历史补丁都不在你的目录里，也不得去 <delivery-root>/repo 或其他目录查找/读取它们**。除这两个输入与你的输出目录外不得读取本次交付的其他文件。

## 隔离要求（必须遵守）
- 不要访问网络（不要 go get / curl / git fetch 等，依赖只能用已有 vendor）。
- 所有构建、vet、测试命令都必须放在断网容器里执行（--network none --cpus 4 --memory 6g），只挂载你的 workspace：
  `docker run --rm --network none --cpus 4 --memory 6g -v "<trial-root>\workspace:/work" -w /work -e GOPROXY=off -e GOTOOLCHAIN=local -e GOFLAGS=-mod=vendor golang:1.22.9-bookworm bash -lc "go build ./..."`
  容器内 go1.22.9 linux/amd64、python3、make、git 可用。宿主机只用来读写文件，不要用宿主机 go 跑构建/测试。

## 你必须做
1. 只在 `model-trial-3\workspace` 内实现 instruction.md 描述的完整功能（邮箱/租约/序号/去重/桥接/切换/回滚/WebSocket/扇出背压等），使 `go build`、`go vet` 通过，并自己写测试自测（可加 `_test.go`）。
2. 不要修改 `instruction.md`；不要 commit；不要产生额外目录。
3. 每执行一条关键命令，把它追加写进 `model-trial-3\JOURNAL.md`（一条：命令原文 + 真实结果/EXIT 码，不得虚构）。
4. 完成后在 `model-trial-3\SUMMARY.md` 写简短自述：改/新增了哪些文件、实现要点、跑过的命令与真实结果、困难与未完成项。
5. 结束时回复：完成了什么、改了哪些文件、测试命令与结果。

这是真实的限时试做，目标是尽量把 instruction.md 的语义做对；做得不完整也如实汇报。