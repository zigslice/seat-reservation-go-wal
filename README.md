# seat-reservation-go-wal

A single-machine seat-reservation benchmark built with Go, Caddy Layer 4 and a custom append-only journal. Every booking attempt preserves page → candidate list → **at least 100ms** → random seat selection → independent POST.

一个单机订座与可扩展性实验：保留真实 HTTP 交互、随机选座和冲突重试，以紧凑内存索引、周期性 WAL 落盘和跨用户 HTTP/1.1 流水线探索吞吐与尾延迟。

这是实验性实现，当前提供占座、幂等重试、查询、状态页、日志恢复与压测。**取消预约、场次重置、用户认证尚未实现；不是通用数据库，也未达到 SQLite 的故障验证覆盖。**

## 上游来源

本项目源于 [MarchLiu/seat-distribution](https://github.com/MarchLiu/seat-distribution) 的订座作业，参考提交 [`b507a462d539881d69e4f6afc98ae20969ada87c`](https://github.com/MarchLiu/seat-distribution/tree/b507a462d539881d69e4f6afc98ae20969ada87c)。

- [作业说明](https://github.com/MarchLiu/seat-distribution/blob/b507a462d539881d69e4f6afc98ae20969ada87c/exercise/readme.md)：单机可扩展性问题、90% 座位配比、随机选座和 100ms 等待。
- [demo_server.py](https://github.com/MarchLiu/seat-distribution/blob/b507a462d539881d69e4f6afc98ae20969ada87c/exercise/demo_server.py)：页面、全量列表、占座、冲突和幂等协议。
- [simulate_student.py](https://github.com/MarchLiu/seat-distribution/blob/b507a462d539881d69e4f6afc98ae20969ada87c/exercise/simulate_student.py) 与 [Go 客户端](https://github.com/MarchLiu/seat-distribution/blob/b507a462d539881d69e4f6afc98ae20969ada87c/exercise/client-go/main.go)：模拟流程与性能度量参考。

本仓库将 Go 服务、客户端和实验工具提取为独立项目，不需要上游 checkout 才能构建。上游 MIT 版权声明保留在 [LICENSE](LICENSE) 和 [NOTICE](NOTICE) 中。

## 快速开始

需要：Go（允许自动下载工具链）、Python 3、Make，以及首次构建时访问 Go 依赖源的网络。默认工具链固定为 **Go 1.26.11**，Caddy **v2.11.9**，caddy-l4 **v0.1.3**。

`make test` 的竞态检测还需要 C 编译器与 CGO（例如 macOS 的 Xcode Command Line Tools，或 Linux 的 GCC/Clang）。

面向 macOS / Linux；本次发布验收在 macOS 完成，Linux 运行结果仍需复测。当前使用 Unix 文件锁，不支持原生 Windows 构建。

```sh
git clone https://github.com/zigslice/seat-reservation-go-wal.git
cd seat-reservation-go-wal

make build           # 构建客户端、独立服务和包含 Go 模块的 Caddy
make test            # 竞态测试、协议测试、恢复测试、直方图测试
make smoke           # 构建并跑 3000 用户，采集延迟、校验状态与重启恢复，然后停止
make bench           # 一键构建与完整压测，默认 100 万总用户
make bench-latency   # 一键压测 QPS / p50 / p95 / p99
```

查看状态页：

```sh
make serve SEATS=2700 PORT=19204
# 浏览器打开 http://127.0.0.1:19204/status
# Ctrl-C 停止；下次启动恢复同一个 WAL 中的座位状态。
```

如果改变座位总数，应指定一个新的日志，例如 `make serve SEATS=9000 WAL=run/session-9000.wal`。重新使用已有日志是恢复操作，不是清空座位。

## 一键压测

```sh
# 当前扩展模式，16384 活跃用户状态、256 TCP 连接，所有尝试保留 100ms。
make bench USERS=30000000
make bench-latency USERS=30000000

# 并发梯度
make bench-latency USERS=3000000 CONCURRENCY=4096
make bench-latency USERS=3000000 CONCURRENCY=8192
make bench-latency USERS=3000000 CONCURRENCY=16384

# 全量列表兼容模式：默认 3000 用户，避免大列表吞没客户端。
make bench-strict
make bench-strict STRICT_USERS=30000 STRICT_CONCURRENCY=256

# 单独选择不使用 HTTP 流水线的客户端。
make bench USERS=3000000 ENGINE=lanes CONCURRENCY=8192

# 收集双端 CPU、锁等待、阻塞与分配；带剖析的运行单独报告。
make profile PROFILE_USERS=3000000
```

默认值：`USERS=1000000`、`CONCURRENCY=16384`、`CONNECTIONS=256`、`PROCS=4`、`SAMPLE_SIZE=4`、`PORT=19202`、`TIMEOUT=10m`。`BENCH_ARGS` 可以传递 `bench.py` 的其他选项，详见 `python3 bench.py --help`。

每轮使用唯一运行目录和新的日志，座位数为总用户数的 90%；测试结束后强制同步、重启服务、重新核验统计与位图，最后停止本轮进程。它不会停止其他应用，也不会覆盖已有 WAL。

结果位于 `results/<本轮标识>/`：

- `result.json`：耗时、QPS 所需计数、成功/冲突/错误、最短等待、延迟直方图、状态哈希。
- `replay-audit.json`：重启恢复结果。
- `command.json`、`environment.json`、`fingerprints.json`：命令、工具链与构建身份。
- `client.log`、`service.log`、`resources.csv`：进度、服务日志、CPU/RSS 采样。
- `profiles/`：仅 `--profile` 时生成的逐 PID 剖析。

数据日志位于 `run/`。`bin/`、`run/`、`results/`、本地配置与剖析文件默认忽略，不上传 Git。运行产物可能包含本机路径，公开前应另行审查。查看简明报告：

```sh
make report RESULT=results/<本轮标识>/result.json
make clean  # 只删除构建输出，保留数据和实验结果
```

## 设计思路与实现

```text
Go 模拟客户端
  └─ 独立 HTTP/1.1 请求 over TCP
       └─ Caddy Layer 4 监听和连接路由
            └─ 内嵌 Go fasthttp：在原 TCP 连接上处理 HTTP
                 ├─ owner / free / position 内存索引
                 ├─ 互斥保护的占座与追加日志
                 ├─ 周期性 flush + fsync；fsync 在座位锁外执行
                 └─ 页面、完整列表、随机候选、位图与恢复核验
```

### 1. 用紧凑索引承载热点

每座位保存 `uint64 owner`、空闲池保存 `uint32 seatID`、反向索引保存 `uint32 position`。占座时用末尾元素交换删除空闲座位，O(1)。主数组约每座位 16 字节；2700 万座位约 432 MB，实际 RSS 另含运行时与缓冲。

占座检查、空闲池更新与日志追加由一把座位锁保护。规范的 `userN` 无损编码为数值 owner，其他用户名保留字符串；同一用户对同一座位重试幂等成功，匿名重试和其他用户争抢返回 409。

### 2. 把列表规模作为显式协议选择

| 模式 | 列表 | 用途 |
| --- | --- | --- |
| `strict` | `/api/v1/list?free=1`，完整 JSON 对象数组 | 与上游全量列表流程兼容 |
| `sample` | `/api/v1/list?sample=4`，四个随机候选 ID | 大规模扩展实验 |

采样从全部当前空闲座位均匀、有放回地取 K 个候选，客户端再均匀随机选一个，最终每个空闲座位的选择概率仍为 `1/F`。列表不预占座位，等待期间可能被其他用户抢走。

**候选列表是协议扩展，其成绩不能当作上游全量列表脚本的同口径排名。** 完整列表接口仍保留：小规模预序列化快照，大规模分块流式输出；长列表不承诺整个响应来自单一原子快照。

### 3. 优化传输，保留每个用户的因果顺序

`pipeline` 按连接维护用户状态，最多每连接 64 个用户。先发送各自页面请求并读完响应，再发送各自列表请求；从该波最后一个列表响应起等待至少 100ms，随后逐个随机选座、发送各自 POST、读取各自结果。

流水线发生在不同用户之间，合并的是底层 TCP 写入，不是一个“批量占座 API”。每个人仍满足：

```text
自己的页面响应 → 自己的列表响应 → 至少 100ms → 随机选座 → 自己的 POST / 响应
```

`lanes` 保留每条连接一次一个未完成 HTTP 请求的实现；`goroutines` 保留每活跃用户一个协程的实现。客户端读取 HTML，不执行页面 JavaScript，因此它是用户 HTTP 流程模拟，不是浏览器端到端压测。

### 4. 明确持久化承诺

存储是 **Go 内存状态 + 自定义二进制 WAL**，没有使用 SQLite 或 Redis。常规日志记录 16 字节，启动时校验头部、总座位数与记录并重放；支持截断不完整尾部，文件锁阻止并发打开同一日志写入。

成功响应前写入应用日志缓冲，后台目标每 100ms 批量刷新和 `fsync`。独立刷新锁维持刷新顺序，较慢的 `fsync` 位于座位锁之外。**成功响应不等于该笔已耐久落盘**，崩溃或掉电可能丢失尚未同步的数据，实际窗口也可能超过目标周期。

正常重启恢复已测；这不等于真实断电、任意损坏恢复或数据库级 ACID 验收。日志当前没有完整校验和、快照压缩、迁移和运维能力。详细布局见 [设计文档](docs/design.md)。

### 5. 让成绩能被检查

`valid=true` 要求零请求错误、零重复成功座位、成功数与服务端占用数一致、成功位图 SHA-256 一致、全部任务结束、没有超时中止、日志无 I/O 错误。脚本再核对重启恢复结果。正确性通过与性能目标达成分别判断。

状态页使用 Canvas 位图，每窗口最多 1048576 座，可查看整个座位空间；大规模实验没有删除页面或列表入口。默认仅监听本机回环地址。

## 参考实测

以下是拆分为独立仓库之前的历史实验，机器为 Apple M1 Max、10 核、32 GiB；客户端和服务端同机，后台应用未停止。原代码采用相同实现与配置；独立项目发布时另做构建、测试和小规模压测，不将包装后的版本冒充重新完成了大规模测试。

| 口径 | 总用户 / 成功订座 | 秒 | 其他结果 |
| --- | --- | --- | --- |
| 扩展模式纯吞吐 | 3000 万 / 2700 万 | 170.54 | 约 15.83 万次成功订座/秒 |
| 扩展模式纯吞吐 | 4500 万 / 4050 万 | 257.27 | 五分钟内整轮结束 |
| 开启全量延迟计量 | 3000 万 / 2700 万 | 181.72 | 44.84 万 HTTP QPS，HTTP p95 12.45ms、p99 37.22ms |

以上各轮均零错误、零重复成功、位图及正常重启恢复一致。总用户数不等于同时建立的连接数；售罄后其余用户按上游脚本的全局退出规则结束。结果不是硬件极限，也不说明严格同口径胜过其他实现。

[精选参考 JSON 和恢复结果](benchmarks/reference/README.md) · [压测与延迟口径](docs/benchmarking.md)

## Open Questions

- 成功响应应承诺哪个耐久性级别？如何对照不同落盘策略下的吞吐、p99 与故障丢失窗口？
- 取消预约和周期性重置应如何引入场次编号、预约编号和 WAL 版本迁移？
- 什么时候需要快照、日志压缩、校验和及故障注入，如何证明恢复正确？
- 同等语义与耐久性下，SQLite 批量事务、Redis 权威状态与自定义 WAL 的成本分别是多少？
- 实际用户 ID、热点座位、突发到达、TLS 和跨机器网络下，当前成绩能保留多少？
- 如果要继续提高并发，连接状态锁、客户端容量和尾延迟应如何分别验证？

问题背景、验收建议和尚未实现的边界见 [docs/open-questions.md](docs/open-questions.md)。

## 代码结构

```text
cmd/load/              三种客户端、延迟记录与真实 HTTP 时序测试
cmd/server/            独立 net/http 服务
cmd/fast-server/       独立 fasthttp 服务
internal/seats/        内存索引、WAL 与恢复
internal/service/      共用 API、流式列表与状态页
internal/latency/      可合并的纳秒直方图
internal/diagnostics/  可选 CPU / 锁等待 / 分配剖析
caddy-host/            独立 Go 模块：定制 Caddy 与 Go 处理器
bench.py               启动、压测、采样、停机、重启与核验
scripts/               前台启动与结果报告
benchmarks/reference/  经筛选的历史参考数据
```

本项目以 [MIT License](LICENSE) 发布；上游及依赖归属见 [NOTICE](NOTICE)。
