# 压测、QPS 与延迟口径

## 复现而不是复用别人的数字

```sh
make smoke
make bench MODE=strict USERS=30000 CONCURRENCY=256
make bench-compare USERS=30000 CONCURRENCY=256
make bench-latency MODE=sample USERS=30000000
make profile MODE=sample USERS=3000000
```

首次构建需要网络获取固定版本的工具链与依赖。大规模实验会同时消耗客户端和服务端的 CPU、内存、磁盘；应先完成 smoke，再逐级提高总用户数。运行目录与 WAL 默认被 Git 忽略，不应直接把整个本机 results 文件夹提交公开。

## 工作负载

- 总用户 N，座位 `floor(0.9*N)`。
- 每个尝试：页面响应 → 列表响应 → 至少 100ms → 随机选座 → 独立 POST。
- 成功退出，409 重新浏览与等待，售罄触发全局结束。
- `CONCURRENCY` 表示已准入的用户状态上限，`CONNECTIONS` 表示 TCP 连接数，不等于总用户数。
- `pipeline` 每连接最多 64 个用户状态；增大并发时需同时考虑连接容量。HTTP 消息仍独立，底层 TCP 写入可以合并。
- `sample` 是扩展列表协议；`strict` 使用上游全量列表并选择 goroutines 客户端。默认 `MODE=strict`；候选扩展成绩不计入原作业全量列表排名。
- `make bench-compare USERS=30000 CONCURRENCY=256` 固定 goroutines 引擎，顺序运行 strict / sample，且均开启延迟统计。它只改变列表协议；对照后的结论仍不能将 sample 计为作业成绩。

## QPS 与 TPS

平均 HTTP QPS 为 `(status_requests + list_requests + lock_requests) / simulation_seconds`。

成功订座吞吐为 `success / simulation_seconds`。409 是正常业务冲突，计入 HTTP 请求但不计入成功订座或请求错误。启动、就绪检查与最终 audit 请求不计入上述业务请求数。

## p95 / p99

使用 `make bench-latency` 显式开启逐请求记录。默认是严格模式，可显式选择 `MODE=sample`。goroutines 引擎按活跃协程、pipeline 引擎按连接在局部直方图中累积，最后合并桶计数；没有平均连接之间的 p99，也没有每 N 条请求抽一条。计量会增加 CPU 与内存开销；本轮模式对照均开启计量，不与未计量的历史纯吞吐数字直接比较。

- `http_all`：全部业务 HTTP 响应。
- `status`、`list`、`lock_all`：接口分类。
- `lock_200`、`lock_409`：成功与冲突子集，不能与 lock_all 重复相加。
- `attempt_to_lock_response`：某次页面开始到该次 POST 响应，含等待。
- `successful_user`：获得活跃槽位到成功响应，含等待与重试，排除未准入队列。
- `success_completion_since_run_start`：统一任务起点到每个成功响应；用于说明所有排队任务被视为起点提交时，成功用户的完成时间分布。

接口计时从该 HTTP 消息开始序列化到客户端读完完整响应，包含流水线缓冲、队头等待、网络和响应读取，**不含人为 100ms**；它也不是服务端 handler 的纯处理时间。

用户流程与接口延迟不能直接混用。活跃用户 p99 约 200ms，不意味着 3000 万人同时提交时 99% 都在 200ms 得到座位。候选列表、客户端网络模式和准入模型必须与分位数一起报告。

分位数为纳秒直方图对应桶的上界，相对桶宽不超过 1/64（约 1.56%）；最大值和均值按实际值累计。新生成的 result.json 中保留稀疏桶与计数，能独立重新计算。计数必须与相应响应和成功数一致。

## 正确性与恢复

`valid=true` 表示：

1. 零请求错误、零重复成功座位。
2. 服务端占用数等于客户端成功数，成功数符合用户与座位规模。
3. 客户端成功位图和服务端占用位图 SHA-256 一致。
4. 所有用户任务结束，没有超时中止，日志无 I/O 错误。
5. 开启延迟统计时，直方图样本数与各类响应计数一致。

脚本还会正常停止服务，重新打开同一 WAL，再读取 audit 并比较结果。恢复结果单独保存在 `replay-audit.json`。这是正常重启验收，不是断电故障证明。

## 参考数据

[benchmarks/reference](../benchmarks/reference/README.md) 包含精选历史及本轮结果、延迟统计与恢复摘要，不包含本机原始环境、命令日志、数据文件或剖析二进制。这些数据用于检查测量方法，不能保证另一台机器或后续代码得到相同数字。

历史并发梯度和本轮模式对照各只测一轮，背景负载未隔离，尚无显著性检验。更高并发同时改变流水线深度，p95/p99 不一定单调；不要只根据一次结果认定最佳参数。

```sh
make report RESULT=benchmarks/reference/latency-30m.json
# 新运行也使用相同报告工具：
make report RESULT=results/<本轮标识>/result.json
```
