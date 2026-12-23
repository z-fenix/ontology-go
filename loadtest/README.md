# 压测

四类场景：动作执行吞吐、带权限的查询延迟、深分页、索引延迟。脚本用 [k6](https://k6.io)（v0.45 及以上），种子数据和索引探针是仓库里的 Go 程序 `cmd/seed`，不引入额外依赖。

| 场景 | 脚本 | 测什么 |
|---|---|---|
| 动作（无写回） | `k6/actions.js`，`ACTION=assignWorkOrderLocal` | 参数解析、提交条件、权限检查、规则、单个 PostgreSQL 事务 |
| 动作（模拟写回） | `k6/actions.js`，`ACTION=assignWorkOrderMock` | 预留执行、Temporal 工作流、webhook 发到 mock-mro、提交 |
| 查询 | `k6/query.js` | get / search / aggregate，工程师只能看自己基地的工单 |
| 深分页 | `k6/paging.js` | 工程师按优先级逐页读完自己能看的工单，分开统计第一页、中间页和深页的延迟，并检查相邻页没有重复对象 |
| 索引延迟 | `seed indexer-probe` | 源表写入一行，到查询服务能读到它的时间 |
| 增量同步吞吐 | `seed incremental-bench` | 按轮次向已预热表写入混合更新/新增行，直接计量 `indexer` 增量同步每轮延迟（p50/p95/max）与吞吐（rows/s） |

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
- `loadtest/data/seed.json`，k6 脚本从这里挑用户和对象。工单很多时只均匀抽取 `--sample` 个（默认 5 万）写进去，否则 k6 读不动；`make loadtest-reopen` 也只恢复这些工单。

## 运行

```
make loadtest-actions                       # RATE=20/s，持续 1 分钟
make loadtest-actions K6_ARGS="-e RATE=100 -e DURATION=2m"
make loadtest-reopen && make run-indexer    # 动作会把工单改成 IN_PROGRESS；再跑之前恢复成 OPEN
make loadtest-actions-writeback
make loadtest-query
make loadtest-query K6_ARGS="-e RATE_SEARCH=50 -e PAGE_SIZE=100"
make loadtest-paging                        # 2 个工程师各读 200 页，每页 1000 个
make run-query                              # 换成不做权限检查的查询服务（单独终端）
make loadtest-indexer PROBE_ARGS="--count 50 --p95 3s"   # 需要 make run-indexer-loop
make loadtest-incremental-sync BENCH_ARGS="--rounds 10 --batch 10000 --max-round-p95 10s --json-out loadtest/results/incremental-sync.json"
```

- 每次动作迭代用一个不同的工单，所以种子工单数要不少于"速率 × 时长"，用完后脚本只计数不再发请求（指标 `action_seed_exhausted`）。
- `loadtest-reopen` 只改源表，跑完索引器才生效。距上次全量同步超过 1 小时，索引器会重新做一次全量；数据很多时用 `ONTO_INDEXER_FULL_INTERVAL=240h` 让它只做增量。
- 比较两种权限过滤策略：分别用 `ONTO_QUERY_PUSHDOWN=on`（默认）和 `off` 启动 `make run-query-fga`，各跑一次 `make loadtest-query`。响应里的 `visibility` 字段按值计数到 `query_visibility` 指标。
- 不装 k6 时用 Docker 运行（写入结果需要当前用户的权限）：
  `docker run --rm --network host -u $(id -u):$(id -g) -v $PWD/loadtest:/loadtest grafana/k6:2.4.0 run --summary-export /loadtest/results/query.json /loadtest/k6/query.js`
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
| `P95_FIRST_MS` / `P95_DEEP_MS` | 300 / 300 | 深分页：第一页与第 `DEEP_FROM`（100）页之后的 p95 |
| `DURATION` | 1m | 每个场景时长 |
| `--p95`（索引探针） | 不检查 | 索引延迟 p95 上限 |

### 索引延迟要注意

- 探针默认让 `seed` 挑一个能看到第一架飞机的经理作为查询身份。
- **用 `make run-query`（不检查权限）测的是纯索引延迟**。
- 用 `make run-query-fga` 测的是"索引 + 权限元组派生"：indexer 写入对象时也写 outbox 事件，fga-sync 每 `ONTO_FGA_SYNC_INTERVAL`（`run-fga-sync-loop` 设成 1 秒）读取一次并写元组，所以还要加上这个间隔。

## 实测结果：1000 万工单（2026-12-19）

**四项要求全部达标，阈值没有放宽。** 旧版是提交 `ddf60f4`（加索引和改分页之前）。两版用同一份数据、同样的脚本和速率，先后在同一台机器上测。

| 场景 | 速率 | 要求 p95 | 旧版 p50 / p95 / p99 | 新版 p50 / p95 / p99 | 新版失败 |
|---|---|---|---|---|---|
| 单对象 | 50/秒 | 100 | 18079 / 43135 / 45918 | 6.0 / **7.6** / 8.2 | 0 |
| 搜索（未完成的工单按优先级排序，每页 50） | 20/秒 | 300 | 29610 / 48448 / 49596 | 9.8 / **11.8** / 12.4 | 0 |
| 聚合（按状态计数并求平均优先级） | 5/秒 | 500 | 31222 / 48562 / 51119 | 62.2 / **65.5** / 67.6 | 0 |
| 动作（无写回） | 20/秒 | 500 | 12.0 / 13.8 / 15.1 | 10.4 / **11.6** / 12.3 | 0 |
| 深分页，第 100 页之后（每页 1000，2 人同时读） | — | 300 | 3160 / 3237 / 3285 | 36.4 / **41.8** / 51.4 | 0 |

单位都是毫秒；除深分页读 200 页外，时长都是 1 分钟。前三行是同时发出的混合请求。旧版在这个速率下已经过载：4397 个请求只完成 349 个，数字主要是排队时间。三种请求各降到每秒 1 个时：

| 场景 | 旧版 p50 / p95 / p99 | 新版 p50 / p95 / p99 |
|---|---|---|
| 单对象 | 11.9 / 28.6 / 38.1 | 10.6 / 11.7 / 12.1 |
| 搜索 | 3861 / 5128 / 5405 | 11.4 / 13.2 / 14.5 |
| 聚合 | 3540 / 4669 / 5008 | 62.4 / 64.5 / 66.7 |

旧版慢在搜索和聚合都要读完整张工单表，单对象读取是被它们拖慢的。

### 结果依赖的条件

| 条件（新版，默认速率，p95） | 单对象 | 搜索 | 聚合 |
|---|---|---|---|
| 默认配置 | 7.6 | 11.8 | 65.5 |
| 严格行级隔离 `ONTO_STRICT_RLS=true`（Helm 默认） | 7.6 | 11.7 | 68.8 |
| 去掉聚合用的索引，只留 `status, priority` | 8.0 | 12.4 | 311 |

- **索引要自己声明**：结果依赖示例本体 `WorkOrder` 声明的两个索引，一个给搜索（`status`, `priority` 降序），一个给聚合（`tailNumber`, `status`, `priority`）。其他对象类型和查询条件没有对应的索引时，仍会读整张表。
- **每人能看的对象有限**：每个工程师能看约 200 架飞机、20 万个工单（总数的 2%）。能看的越多，聚合越慢。没有测能看全部工单的人，也没有测只能看极少数工单的人。
- **数据能放进内存**：工单表 2.6 GB，它的索引共 2.8 GB，整个数据库 20 GB，PostgreSQL 的 `shared_buffers` 为 4 GB。

### 在线创建索引

两个索引在 1000 万行上各用约 22 秒，大小为 646 MB 和 737 MB。以每秒 20 次执行动作的同时重建第二个索引：

| 动作 | 次数 | p50 | p95 | p99 | 最大 | 失败 |
|---|---|---|---|---|---|---|
| 创建期间（22 秒） | 439 | 11.8 | 25.7 | 47.5 | 71.4 | 0 |
| 其余时间 | 762 | 10.6 | 11.9 | 12.8 | 32.8 | 0 |

### 两版结果核对

数据不变，同时向两版发同样的请求：3 个工程师、1 个经理和 1 个没有权限的用户，各 5 种搜索、4 种聚合和 5 到 10 次单对象读取，**返回内容全部一致**。未完成的工单由新版逐页读到底（每人约 20 万个），没有重复，总数等于聚合的计数；其中第 1、2、101、201 页与旧版逐个对象比较。

### 加载数据

| 步骤 | 用时 | 说明 |
|---|---|---|
| `seed data` | 2 分 44 秒 | 写入源表 |
| `indexer --once` | 77 分 58 秒 | 约每秒 2140 行；占用内存最多 1.4 GB |
| `fga-sync --once` | 45 分 20 秒 | 1001 万条权限元组，约每秒 3680 条 |

这一步没有优化，当时机器上还有别的任务，数字偏慢。全量同步在一个事务里完成，提交之前查不到新数据。

### 环境与命令

- **机器**：12 核，26 GB 内存，NVMe 硬盘，Linux 7.3。所有服务、数据库和 k6 在同一台机器上，服务各一个副本；测量期间没有运行其他测试，后台负载约 1 到 2。
- **软件**：PostgreSQL 19.0（Docker，参数见 `postgres.compose.yaml`）、OpenFGA、Temporal、k6 2.4.0（Docker，`--network host`）。
- **数据**：50 个基地、1 万架飞机、1000 名技师、1000 万个工单、500 名工程师、100 名经理。工单几乎都是未完成状态（`OPEN`），所以搜索的状态条件几乎不起筛选作用。

```
export ONTO_PG_PORT=25432 ONTO_FGA_PORT=28090 ONTO_TEMPORAL_PORT=27233 ONTO_MOCK_MRO_PORT=21080
docker compose -p ontology-scale-loadtest -f docker-compose.dev.yaml -f loadtest/postgres.compose.yaml \
  up -d --wait postgres openfga temporal mock-mro
# 按“准备”一节执行迁移、初始化 OpenFGA、启动 OMS 并发布本体，连接地址指向上面的端口，再加载数据：
go run ./cmd/seed data --work-orders 10000000 --aircraft 10000 --bases 50 --technicians 1000 --engineers 500
go run ./cmd/indexer --once
go run ./cmd/fga-sync --once
```

两版都打开真实权限检查（同 `make run-query-fga` 和 `make run-action-fga`）。每版依次：先 `VACUUM (ANALYZE)` 并预热 20 秒，再依次跑 `query.js`（`-e RATE_GET=1 -e RATE_SEARCH=1 -e RATE_AGG=1`）、`query.js`、`paging.js`、`actions.js`，每个场景单独跑，等数据库空闲再开始下一个。

### 增量同步吞吐基准（`seed incremental-bench`）

在 1000 万工单专机完成首次基线同步后，可直接执行批量增量同步吞吐压测（均匀分散更新 80% 存量主键 + 20% 新增行，避免热点页偏差，并校验每轮实际落盘行数）：

```bash
make loadtest-incremental-sync \
  BENCH_ARGS="--rounds 10 --batch 10000 --update-ratio 0.8 --max-round-p95 10s --json-out loadtest/results/incremental-sync.json"
```

在单机开发库（5,000 行基线、每轮 400 更新 + 100 新增共 5 轮、本地容器 PostgreSQL 19）已完成脚本端到端冒烟验证：每轮准确同步 500 行（`p50=529.1ms`、`p95=578.3ms`、`avg=960.8 rows/s`）；完整 1000 万对象规模数据待专机环境按上述命令补跑记录。

### 没有测的

- 带写回的动作、源表变化到可查询的延迟、全文和语义检索，以及多副本；
- 长时间运行，以及数据放不进内存的情况；
- `decimal` 属性排序的深分页：开启严格行级隔离时用不上索引，翻得越深越慢。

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
