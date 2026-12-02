# 压测

三类场景：动作执行吞吐、带权限的查询延迟、索引延迟。脚本用 [k6](https://k6.io)（v0.45 及以上），种子数据和索引探针是仓库里的 Go 程序 `cmd/seed`，不引入额外依赖。

| 场景 | 脚本 | 测什么 |
|---|---|---|
| 动作（无写回） | `k6/actions.js`，`ACTION=assignWorkOrderLocal` | 参数解析、提交条件、权限检查、规则、单个 PostgreSQL 事务 |
| 动作（模拟写回） | `k6/actions.js`，`ACTION=assignWorkOrderMock` | 预留执行、Temporal 工作流、webhook 发到 mock-mro、提交 |
| 查询 | `k6/query.js` | get / search / aggregate，工程师只能看自己基地的工单 |
| 索引延迟 | `seed indexer-probe` | 源表写入一行，到查询服务能读到它的时间 |

两个压测专用动作在 `ontology-overlay/` 里，是 `assignWorkOrder` 的副本：一个去掉了副作用，一个把写回改发到本地的 mock-mro（`mock-mro/expectations.json` 让它对 assign 和 unassign 都返回 200）。`make loadtest-ontology` 把示例本体和这些文件合到 `loadtest/.ontology` 再发布，示例本体本身不变。

## 准备

```
make dev-up                    # PostgreSQL、OpenFGA、Temporal、mock-mro
make run-oms                   # 终端 1
make loadtest-ontology         # 发布带压测动作的本体
make loadtest-seed SEED_ARGS="--work-orders 20000 --aircraft 200 --bases 10"
make run-indexer               # 把源表同步进本体
make fga-sync-once             # 派生飞机和工单的权限元组
make run-action-fga            # 终端 2：真实权限检查
make run-query-fga             # 终端 3：真实权限检查 + 权限下推
```

`seed data` 生成：
- 基地 `Q00`、`Q01`……，飞机 `L-0000` 起，技师 `LT-T00000` 起，工单 `LT-WO-0000000` 起，全部写进源表 `public.*`；
- 用户：工程师 `lt-eng-0000` 起（每人一个基地，能看该基地飞机的工单），经理 `lt-mgr-<基地序号>-<n>`（还能指派工单）；这些用户到基地的元组直接写入 OpenFGA；
- `loadtest/data/seed.json`，k6 脚本从这里挑用户和对象。

## 运行

```
make loadtest-actions                       # RATE=20/s，持续 1 分钟
make loadtest-actions K6_ARGS="-e RATE=100 -e DURATION=2m"
make loadtest-reopen                        # 动作会把工单改成 IN_PROGRESS；再跑之前恢复成 OPEN
make loadtest-actions-writeback
make loadtest-query
make loadtest-query K6_ARGS="-e RATE_SEARCH=50 -e PAGE_SIZE=100"
make run-query                              # 换成不做权限检查的查询服务（单独终端）
make loadtest-indexer PROBE_ARGS="--count 50 --p95 3s"   # 需要 make run-indexer-loop
```

- 每次动作迭代用一个不同的工单，所以种子工单数要不少于"速率 × 时长"，用完后脚本只计数不再发请求（指标 `action_seed_exhausted`）。
- 比较两种权限过滤策略：分别用 `ONTO_QUERY_PUSHDOWN=on`（默认）和 `off` 启动 `make run-query-fga`，各跑一次 `make loadtest-query`。响应里的 `visibility` 字段按值计数到 `query_visibility` 指标。
- `K6=docker run --rm -i --network host -v $PWD/loadtest:/loadtest grafana/k6` 可以不装 k6，脚本路径相应改成 `/loadtest/k6/...`。
- 结果摘要写到 `loadtest/results/*.json`；同时开着 `make obs-up` 的话，Grafana 仪表盘能看到服务端的延迟、ListObjects 耗时和缓存命中率。

### 阈值

都可以用 `-e` 覆盖，超过阈值时 k6 以非零状态退出。

| 变量 | 默认 | 说明 |
|---|---|---|
| `RATE` | 20 | 动作请求数/秒 |
| `P95_MS` | 500（模拟写回 1500） | 动作 p95 |
| `MAX_FAIL_RATE` | 0.01 | 动作失败率上限 |
| `RATE_GET` / `RATE_SEARCH` / `RATE_AGG` | 50 / 20 / 5 | 查询请求数/秒 |
| `P95_GET_MS` / `P95_SEARCH_MS` / `P95_AGG_MS` | 100 / 300 / 500 | 查询 p95 |
| `DURATION` | 1m | 每个场景时长 |
| `--p95`（索引探针） | 不检查 | 索引延迟 p95 上限 |

### 索引延迟要注意

- 探针默认让 `seed` 挑一个能看到第一架飞机的经理作为查询身份。
- **用 `make run-query`（不检查权限）测的是纯索引延迟**。
- 用 `make run-query-fga` 测的是"索引 + 权限元组派生"：indexer 写入的对象不经过 outbox，fga-sync 只在全量对账时（`ONTO_FGA_FULL_INTERVAL`，`run-fga-sync-loop` 设成 10 秒）给它们写元组，所以这个延迟主要取决于对账间隔。这是目前的一个已知缺口：让 indexer 也写 outbox 事件后，增量同步就能覆盖。

## 结果记录模板

复制下表到你的测试记录里填写。

**环境**：提交 `______`，机器 `____ 核 / ____ GB`，PostgreSQL `__`，OpenFGA `__`，Temporal `__`；种子：`__` 基地、`__` 飞机、`__` 工单、`__` 用户。

| 场景 | 速率 | 时长 | p50 | p95 | p99 | 失败率 | 备注 |
|---|---|---|---|---|---|---|---|
| 动作（无写回） | | | | | | | |
| 动作（模拟写回） | | | | | | | 202 次数： |
| get | | | | | | | |
| search（下推） | | | | | | | visibility 分布： |
| search（逐对象，`ONTO_QUERY_PUSHDOWN=off`） | | | | | | | |
| aggregate（下推） | | | | | | | |
| aggregate（逐对象） | | | | | | | |
| 索引延迟（无权限） | — | — | | | | 超时： | |
| 索引延迟（含权限派生） | — | — | | | | 超时： | |

服务端指标（Prometheus）：`onto_fga_list_objects_duration_seconds` p95 `__`，`onto_fga_list_cache_total` 命中率 `__`，`onto_query_pushdown_fallbacks_total` `__`，`onto_db_query_duration_seconds` p95 `__`。
