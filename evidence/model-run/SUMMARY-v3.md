# SUMMARY — model-trial-3

## 改/新增的文件（均在 workspace 内）
- `internal/flock/flock.go`（新增）：Linux syscall.Flock 互斥锁封装，Release 时解锁并关闭 fd。
- `internal/lease/lease.go`（重写）：文件持久化租约表（每租户一个 JSON + 目录级 .table.lock）。Acquire（free/expired 先到先得，first epoch=1，同 owner 幂等）、Renew（仅当前 holder+epoch+未过期，否则 not_owner）、Get、Assign（owner 变 + epoch+1）、Force（无条件接管，epoch=max(cur,epoch)）、Rollback（epoch 严格+1）。JSON 原子写（tmp+fsync+rename+dir sync）。ExpiresAt 用 Unix 毫秒；进程重启后状态仍在。
- `internal/store/store.go`（重写）：持久化邮箱引擎。每租户 `data/<tenant>/mailbox.jsonl` + `mailbox.lock`（flock）。记录 Kind="msg"，另用 Kind="cutover" 的旁路行持久化 cutover marker。操作都在租户锁内从磁盘重建状态：最大 seq 恢复（重启递增）、byID 去重（重复 client_msg_id 返回原 seq + deduped=true，不追加）、hash 文本相同但 id 不同的记录为新记录。Sync 游标 "c1.<seq>"，严格 > after 按序返回，limit 默认 100，有 has_more；坏游标或超过已记账最大 seq 返回 ErrBadCursor。Snapshot 返回全部记账前缀 + 末尾游标。AppendChecked 在锁内先评 check(floor)，floor 为最高已提交 cutover epoch；低于 floor 返回 ErrFenced，否则由 gateway 再查租约持有/epoch → ErrNotOwner。CommitCutover/HasCutoverLocked 幂等，低 epoch → ErrStaleEpoch；`-write-delay-ms` 在分配 seq 后、落盘前 sleep（在租户锁内，因此 cutover 等写者自然形成屏障）。
- `internal/mailbox/types.go`：新增 `RecCutover = "cutover"` 常量。
- `internal/legacy/legacy.go`：追加 `AppendUnique`（同 ID 返回原序号且不追加）与 flock 跨进程锁；Read 也持锁。
- `internal/bridge/bridge.go`（重写）：Start 读 legacy JSONL，按 legacy 顺序以 key `feed:<tenant>:<legacy id>` 幂等写入 store（已存在不重复），并提交 epoch（CommitCutover）；返回实际 copied。Cutover：先 lease.Force(epoch 把旧 epoch 立即围栏)，再在租户 mailbox 锁内等待在途写排空，CommitCutover（幂等，重复同 epoch 返回相同 mark 并带 idempotent=true；低 epoch → ErrStaleEpoch）。Rollback：lease.Rollback 把 owner 交给 legacy 并在新 epoch，store 保留 feed keys，后续 bridge.start 只补新记录。
- `internal/gateway/gateway.go`（重写）：实现全部 /op：ping、stats、lease.acquire/renew/get/assign/force、mail.append（old 模式 legacy 追加+去重+围栏；new 模式 epoch=当前+holder 校验，低于 cutover epoch→fenced，否则 not_owner）、mail.sync、mail.snapshot、bridge.start、cutover、rollback；/metrics 输出 appended/deduped/fenced/cutovers 计数器；`-frame-log` 复用 frames.go。
- `internal/gateway/util.go`（新增）：itoa/parseInt64 小工具。
- `internal/gateway/ws.go`：wsHandle 在 new 模式转发到 wsNewHandle；msgFrame 增加 tenant；wsConn 增加 lastPushed；old 模式 WS append 用 AppendUnique 并做围栏与计数。
- `internal/gateway/ws_new.go`（新增）：new 模式 WS 的 append/sync/subscribe。append 复用 newAppend 语义（ack 含 seq/deduped/id；去重不推送）。sync 回复 sync 帧（messages 含 type/tenant/k/seq/id/room/sender/text/ts）。subscribe 记录 tenant/room/lastPushed 并回 subscribed（cursor 为订阅时最大 seq 的游标）。后台 40ms pump + append 后 pushAll 扫所有订阅连接，按 lastPushed 从 store 增量同步并按 room 过滤，用非阻塞 conn.push（满即丢，写入者永不阻塞）。
- `internal/gateway/gateway_test.go`（新增）：13 个测试覆盖租约并发/过期/重启、去重/连续序号/分页/坏游标/快照拼接、fenced/not_owner、legacy 围栏、bridge/rollback 流程、并发写、重启续号、cutover 等待在途写、WS append/sync/dedupe、sub 扇出/room 过滤、WS 错误码、old 模式 WS、慢订阅者丢推送且快订阅者不丢。
- `internal/bridge/bridge_test.go`（新增）：bridge start/重复幂等/cutover 幂等/rollback 单测。
- `internal/gateway/debug_test.go`：调试时临时新增，验证完毕后已在容器内 `rm -f` 删除，未留在 workspace。

## 实现要点
- 所有共享状态（lease、mailbox、legacy、bridge）都用文件 + flock 跨进程互斥，因此多个 gateway 进程共享目录时序号连续无重复、租约一胜。
- 重启后序号、去重表、cutover marker、租约都从磁盘恢复。
- cutover 的两步屏障：先 bump lease epoch 立即围栏旧写者，再取 mailbox 租户锁等待在途 append 的 sleep+落盘完成，最后写 marker(mark=当前最大 seq)。
- 游标 c1.<seq>：malformed/超过 accounted max → bad_cursor；snapshot 游标直接可续 sync。
- WS 推送采用逐连接有界队列（容量 8），满即丢并记 dropped 帧日志；消费端不读不会阻塞写者；持久邮箱不受影响，丢的可由 sync 补齐。

## 跑过的命令与真实结果
- `docker run --rm --network none --cpus 4 --memory 6g -v "...\workspace:/work" -w /work -e GOPROXY=off -e GOTOOLCHAIN=local -e GOFLAGS=-mod=vendor golang:1.22.9-bookworm bash -lc "export PATH=/usr/local/go/bin:$PATH; go build ./... && echo BUILD_OK; go vet ./... && echo VET_OK; go test -timeout 90s -count=1 ./... 2>&1 | tail -8"`
  → `BUILD_OK`、`VET_OK`、`ok bramble-gateway/internal/bridge 0.132s`、`ok bramble-gateway/internal/gateway 8.614s`（EXIT 0）

## 困难与未完成项
- 未做可选真实后端（Redis/Postgres/NATS），instruction 中它们是可选的，默认文件后端实现完整。
- WS new 模式推送依赖 40ms 轮询 pump 做跨实例广播（简单实现，非 pub/sub）；单实例下 append 后立即 pushAll，延迟极低，多实例下最坏几十毫秒。
- 队列满丢弃的判定用非阻塞 channel default；测试只验证了快订阅者与邮箱正确性；帧日志 dropped 标记沿用现有 frames.record。
- 没有修改 instruction.md，没有 commit；所有构建测试只在断网容器内执行。