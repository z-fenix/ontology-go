# 函数运行时（TypeScript / Python）

动作类型可以用 `function: { runtime: <运行时名>, ref: <名称> }` 实现。函数跑在独立的运行时服务里，Action Service 通过 HTTP 调用。运行时名可以是 `typescript`、`python`，也可以是自定义的名字，例如 `mro_fn`。Go 函数用 `pkg/functionsdk` 写成一个函数服务，再用自定义名字注册；`runtime: go` 没有对应的服务，编译时报错。

| 运行时 | 目录 | 依赖 | 启动示例 |
|---|---|---|---|
| Python | `runtimes/python` | 仅标准库，Python 3.9+ | `python3 runtimes/python/example_functions.py`（端口 9100） |
| TypeScript | `runtimes/typescript` | 无，Node 22.6+ | `node --experimental-strip-types runtimes/typescript/example_functions.ts`（端口 9200） |

## Action Service 配置

| 环境变量 | 说明 |
|---|---|
| `ONTO_FUNCTION_RUNTIMES` | `python=http://localhost:9100,typescript=http://localhost:9200` |
| `ONTO_FUNCTION_CALLBACK_URL` | 这个 Action Service 进程在运行时看来的地址，如 `http://action-service:8081`；配置了运行时就必须设。有多个副本时见[下文](#多个副本时的回调地址) |
| `ONTO_FUNCTION_RUNTIME_TOKEN` | 可选；设了之后 Action Service 调用运行时会带 `Authorization: Bearer <token>`，运行时用同名环境变量校验 |
| `ONTO_FUNCTION_TIMEOUT` | 单次调用超时，默认 `10s` |
| `ONTO_FUNCTION_CALLBACK_ADDR` | 可选；读回调单独监听的地址，如 `:8091`。不设时读回调和 API 共用端口。Helm 部署默认启用，便于网络策略只放行函数运行时 |
| `ONTO_FUNCTION_MAX_CONCURRENCY` | 每个运行时同时在途的调用数上限，`0` 为不限（默认） |
| `ONTO_FUNCTION_CIRCUIT_FAIL_THRESHOLD` | 连续几次基础设施性失败（网络错误、超时、5xx）后短路该运行时，默认 `5`。业务拒绝（422）不计入 |
| `ONTO_FUNCTION_CIRCUIT_OPEN_FOR` | 短路后等待多久再放行下一次试探调用，默认 `30s` |

熔断器总是开着（没有开关），行为变化：升级后，一个连续故障的运行时不会再让每个调用者各自等满 `ONTO_FUNCTION_TIMEOUT` 才失败，短路期间直接快速返回 `FUNCTION_RUNTIME_UNAVAILABLE`。

### 多个副本时的回调地址

函数读对象、调用对象 API 和 webhook 时，请求发回给调用它的服务。每次调用的令牌只保存在发起调用的那个进程里，其他副本收到请求会返回 `404 INVOCATION_NOT_FOUND`。因此有多个副本时，回调地址必须是**各副本自己的地址**，不能是 Service 或负载均衡的地址。`action-service`、`query-service` 和 `automate-service` 都读 `ONTO_FUNCTION_CALLBACK_URL` 和 `ONTO_FUNCTION_CALLBACK_ADDR`，每个进程的值不同，不要写进共用的配置文件；OMS 用自己的变量，见[契约测试](#契约测试)。

Helm chart 已经这样设置：每个 Pod 用自己的 IP，端口是 `action-api` 8091、`query` 8092、`oms` 8093、`automate` 8094（`components.<name>.callbackPort`）。自己写 Kubernetes 清单时：

```yaml
env:
  - name: POD_IP # 要写在引用它的变量前面
    valueFrom: { fieldRef: { fieldPath: status.podIP } }
  - name: ONTO_FUNCTION_CALLBACK_ADDR
    value: ":8091"
  - name: ONTO_FUNCTION_CALLBACK_URL
    value: "http://$(POD_IP):8091"
```

Pod 的地址是 IPv6 时写法相同，服务会补上 URL 需要的方括号。没有端口的 IPv6 地址要自己写方括号。

## 调用协议

Action Service 对每次调用发 `POST <运行时>/functions/<ref>`：

```json
{
  "ref": "groundAircraft",
  "actor": { "id": "alice", "kind": "USER" },
  "params": { "reason": "bird strike" },
  "objects": { "aircraft": { "type": "Aircraft", "pk": "B-1234", "version": 2, "props": { "status": "ACTIVE" } } },
  "lists": {},
  "reader": { "url": "http://action-service:8081/internal/function-reads/<一次性令牌>" }
}
```

- 返回 `200 {"edits": [...]}`。每条编辑是 `{op, type, pk, changes?, expectedVersion?, linkType?, target?}`，`op` 取 CREATE / MODIFY / CREATE_OR_MODIFY / DELETE / LINK / UPDATE_LINK / UNLINK。
- **修改已有对象必须带版本号**，即函数收到或读到该对象时的 `version`。缺少时返回 `422 EDIT_VALIDATION_FAILED`，整个动作不提交。对象在此期间被别人改过时，平台重新读取对象并再调用一次函数，仍然冲突则返回 `409 STALE_OBJECT`。
  - MODIFY 和 DELETE 用 `expectedVersion`。
  - LINK 和 UNLINK 改的是外键所在的对象：外键在 `type`/`pk` 一端时用 `expectedVersion`，在 `target` 一端时用 `target.expectedVersion`。不确定时两端都带。用连接表的关系不需要版本号。
  - CREATE_OR_MODIFY 可以不带，由平台在函数返回后查出当前版本，所以只适合不依赖旧值的写入。带了版本号而对象已被删除时，按版本冲突处理，不会重新创建。
  - 同一次调用里，前面的编辑已经创建或修改过的对象不需要再带。
  - TypeScript 和 Python 的 `edit.*` 会从传入的对象自动取版本号；Go 需要自己填，如 `ExpectedVersion: functionsdk.Ptr(obj.Version)`。
- `decimal` 参数是 JSON 数字，对象的 `decimal` 属性是文本，两者都保留每一位数字。TypeScript 的 `JSON.parse` 和 Python 的 `json.loads` 会把 JSON 数字读成浮点数，只能保证 15 位有效数字；更大的金额请放在对象属性里，或用 Go（`functionsdk` 给出 `json.Number`）。计算金额请用十进制库，返回时用文本，如 `"changes": {"balance": "80.00"}`，平台会原样存储。
- 业务规则拒绝返回 `422 {"errorCode": "...", "message": "..."}`，错误码原样返回给调用者。
- 其他非 200 状态都按 `FUNCTION_FAILED` 处理。

函数需要读更多对象、遍历关系图或执行服务端聚合时，调用 `reader.url` 下的五个接口：
- `POST /get`，请求体 `{type, pk}`。
- `POST /find`，请求体 `{type, eq?, in?, limit?}`，返回 `{data, hasMore}`。
  - 带 `limit`（1 到 10000）时最多返回这么多个对象。`hasMore` 为 `true` 表示还有别的对象符合条件，或平台无法排除这种可能。TypeScript 读结果的 `hasMore`，Python 读 `has_more`，Go 用 `FindUpTo`。
  - 不带 `limit` 时返回全部符合条件的对象，超过 10000 个则返回 `422 TOO_MANY_OBJECTS`，不会只给一部分。**求和、查重和批量修改请不带 `limit`**（Go 的 `Find` 传 `0`）。
  - 个数只计调用者看得到的对象。函数无从得知有对象因权限不可见。
- `POST /search`，请求体 `{type, where?, orderBy?, pageSize?, pageToken?}`，返回 `{data, nextPageToken?}`，支持完整 `Where` 过滤树、多列排序与游标分页。
- `POST /search-around`，请求体 `{type, pk?, where?, link?, edgeWhere?, hops?, targetWhere?, orderBy?, pageSize?, pageToken?}`，返回 `{data, nextPageToken?}`，支持 1–3 跳关系遍历与关系边属性 `edgeWhere` 过滤（同时执行边属性脱敏与防侧信道校验）。
- `POST /aggregate`，请求体 `{type?, objectSet?, where?, groupBy?, metrics, limit?}`，返回 `{groups, truncated?}`，将 `count`/`countDistinct`/`sum`/`avg`/`min`/`max`/`groupBy` 下推至服务端计算，避免将大结果集拉入函数内存。

| 能力 | Go (`pkg/functionsdk`) | TypeScript (`runtimes/typescript`) | Python (`runtimes/python`) |
|---|---|---|---|
| 条件搜索 | `req.Reader.Search(ctx, functionsdk.SearchRequest{...})` | `ctx.search("WorkOrder", { where, orderBy, pageSize })` | `ctx.search("WorkOrder", where=..., order_by=..., page_size=...)` |
| 图遍历（含 `edgeWhere`） | `req.Reader.SearchAround(ctx, functionsdk.SearchAroundRequest{...})` | `ctx.searchAround({ type, pk, link, edgeWhere })` | `ctx.search_around("Aircraft", pk=..., link=..., edge_where=...)` |
| 服务端聚合 | `req.Reader.Aggregate(ctx, functionsdk.AggregateRequest{...})` | `ctx.aggregate({ type, where, groupBy, metrics })` | `ctx.aggregate(type_=..., where=..., group_by=..., metrics=...)` |

这些接口与 Go 函数走同样的安全裁剪规则：完整执行调用者的 OpenFGA、RestrictedView、Markings、PBAC 合规事由（`X-Onto-Purpose`）与单元格级脱敏策略，共用每次调用 10 万个对象的读取上限。读回调令牌在调用结束后立即失效。

### 以服务账号读取

有些校验需要调用者看不到的数据，例如发票号是否已被别的单位录入。动作类型可以声明让函数以一个 IAM 服务账号读取指定的属性：

```yaml
actionType:
  apiName: registerInvoice
  function:
    runtime: finance_fn
    ref: registerInvoice
    systemReader:
      principalId: svc-invoice-check        # 服务账号的 ID 或用户名
      objectTypes:
        Invoice: [invoiceNo, unitId, status] # 只能读这些属性，不支持“全部”
```

使用前由管理员把账号授权给本体，否则发布返回 `422 AT017`：

```bash
curl -X POST "$IAM_URL/api/v1/iam/service-principal-grants" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d '{"ontology": "finance", "principalId": "svc-invoice-check", "description": "发票查重"}'
```

函数用单独的接口读取，原来的 `get`、`find` 不变，仍按调用者的权限：

| | 读一个对象 | 简单查询 | 完整搜索 / 图遍历 / 服务端聚合 |
|---|---|---|---|
| Go | `req.SystemReader.Get(ctx, "Invoice", pk)` | `req.SystemReader.Find(ctx, "Invoice", map[string]any{"invoiceNo": no})` | `req.SystemReader.Search` / `SearchAround` / `Aggregate` |
| TypeScript | `ctx.systemReader.get("Invoice", pk)` | `ctx.systemReader.find("Invoice", { eq: { invoiceNo: no } })` | `ctx.systemReader.search` / `searchAround` / `aggregate` |
| Python | `ctx.system_reader.get("Invoice", pk)` | `ctx.system_reader.find("Invoice", eq={"invoiceNo": no})` | `ctx.system_reader.search` / `search_around` / `aggregate` |

自行实现协议的服务向 `reader.systemUrl` 下的 `POST /get`、`/find`、`/search`、`/search-around` 和 `/aggregate` 发请求，格式与上面相同（其中 `/find` 不接受 `limit`）。动作类型没有声明时，请求里没有 `systemUrl`。所有遍历涉及的源/目标对象类型及属性均须在 `function.systemReader.objectTypes` 中显式声明。

- **以账号自己的权限为上限。** 对象按 OpenFGA 里 `user:<用户名>` 的 `viewer` 关系、密级、标记和行级规则检查。权限在每次函数调用时查询，停用账号或撤销授权后，下一次调用就读不到。
- **读不全就失败。** 有对象或声明的属性对该账号不可见、符合条件的对象超过 10000 个，或读取出错时，整个动作失败，即使函数忽略了这个错误。对象不存在不算失败。
- **查询条件**只能用声明过的属性和主键。
- **每次读取都写入 `audit.read_log`**，渠道是 `function_system_read`，操作者是服务账号，`metadata` 里有实际调用者、动作和函数。写不进审计就不返回数据。
- **只对主干上生效的版本有效。** 在分支上执行、请求指定了函数版本，或指定的旧本体版本允许读取的更多时，返回 `403 SYSTEM_READ_NOT_PUBLISHED`。
- **函数读到的内容可能被调用者看到。** 平台不检查函数把什么写进编辑、拒绝信息和 webhook 请求。请只声明必需的属性，并评审函数代码。例如拒绝时只说“发票号已存在”，不要说是哪个单位录入的。
- **写权限不变。** 函数修改的对象仍须调用者看得见并有权修改。
- **不能防并发。** 查完“没有重复”之后，别人仍可能同时新建一条。查重请让主键由发票号决定，余额类校验请同时修改同一个账户对象。
- 只读函数和提交校验函数不支持 `systemReader`。

**运行时只计算编辑，不直接写库。** 返回的编辑由 Action Service 做类型转换和约束校验，再和规则产生的编辑一样，在一个事务里提交。

### 契约测试

`functionTests` 由 OMS 执行。它用同一套协议、同一个令牌调用函数所在分支的运行时，并与真实调用保持以下确定性语义：

- **可声明 `asPrincipal`**：默认以 `{"id": "function-contract-test", "kind": "USER"}` 执行；需要测试权限裁剪时，可在用例中声明 `asPrincipal: { id, kind, groups, roles, markings, clearance, purpose, email, department, attributes }`，契约测试回调服务器会对 `mockObjects` 与 `mockLinks` 完整执行 Markings、密级、RestrictedView、PBAC 事由与单元格级 `maskingPolicy` 裁剪及防侧信道校验。
- **全量只读图与聚合回调**：函数仅可访问测试用例的 `mockObjects`（行内支持 `__markings`）与 `mockLinks`（含边属性 `properties` 及 `markings`），不会读取或修改生产库。`reader` 的 `/get`、`/find`、`/search`、`/search-around`（含 1–3 跳与 `edgeWhere`）、`/aggregate` 以及对象 API（`/objects/{type}/{pk}`、`/objects/{type}/search`、`/objects/{type}/aggregate`、`/objectSets/search`、`/objectSets/aggregate`）均完整可用。未写出的属性为 `null`。
- **零外部费用与 `kind: llm` 回放**：契约测试不会调用外部 webhook（返回 `501 WEBHOOK_UNAVAILABLE`）或真实 LLM API；针对 `kind: llm` 函数可声明 `mockLlmOutput`（或匹配 `llm.replayFixtures`）以确定性零费用模式校验入参、提示模板变量绑定、输出 JSON Schema 约束与 `expect` 断言。分支保护的契约测试门禁为 WARN 或 BLOCK 时，每次打开提案都会执行测试。
- 有灰度发布时，固定调用分支绑定的版本或当前生效的版本。

运行时要能访问 OMS。OMS 不读 `ONTO_FUNCTION_CALLBACK_*`，用自己的变量：

| 环境变量 | 说明 |
|---|---|
| `ONTO_OMS_FUNCTION_CALLBACK_URL` | 这个 OMS 进程在运行时看来的地址。默认是 `ONTO_OMS_INTERNAL_URL`。OMS 有多个副本时，必须是各副本自己的地址，不能是负载均衡的地址：只有执行测试的副本能回答函数的读取 |
| `ONTO_OMS_FUNCTION_CALLBACK_ADDR` | 可选；读回调单独监听的地址，如 `:8093`。不设时和 API 共用端口 |

Helm 部署默认启用单独的端口，并使用 Pod 的 IP，见[多个副本时的回调地址](#多个副本时的回调地址)。

## 运行时内部的单次调用隔离

两个运行时都支持限制单次调用的资源，配置方式略有不同（Python 用进程环境变量，TypeScript 既可以用环境变量也可以传 `serve()` 的选项）：

| 环境变量 | Python | TypeScript | 说明 |
|---|---|---|---|
| `ONTO_RUNTIME_MAX_CONCURRENCY` | ✓ | ✓（`ONTO_RUNTIME_MAX_CONCURRENCY`） | 这个运行时进程同时处理的调用数上限，`0`/不设为不限。超限返回 `503` |
| `ONTO_RUNTIME_CALL_TIMEOUT` / `ONTO_RUNTIME_CALL_TIMEOUT_MS` | 秒 | 毫秒 | 单次调用的壁钟超时，超时返回 `504`。非隔离模式下，超时只是放弃等待结果——Python 线程和 TS 的异步调用都没有安全的"强制终止"手段，调用本身还在后台跑完，只是其结果被丢弃 |
| `ONTO_RUNTIME_ISOLATE_PROCESS`（Python）/ `ONTO_RUNTIME_ISOLATE_WORKER`（TS） | `true`/`false` | `true`/`false` | 开启后每次调用在独立的子进程（Python，`multiprocessing` fork）或独立的 `Worker`（TypeScript，`worker_threads`）里执行，超时会真正终止它，不留后台残留 |
| `ONTO_RUNTIME_MAX_CPU_SECONDS` / `ONTO_RUNTIME_MAX_MEMORY_MB`（仅 Python 隔离模式） | ✓ | — | 用 `resource.setrlimit` 限制子进程的 CPU 时间和地址空间；超限会被操作系统杀掉，调用以 `500` 或超时收尾 |
| `ONTO_RUNTIME_MAX_OLD_GENERATION_MB` / `ONTO_RUNTIME_MAX_STACK_MB`（仅 TS 隔离模式） | — | ✓ | 作为 Worker 的 `resourceLimits` 传入 |

TypeScript 的 Worker 隔离有一个前提：发起调用的入口文件（调用 `register()` 的那个文件）会被 Worker 重新 `import` 一遍，来获得同一批注册函数（Worker 和主线程不共享内存）。这意味着入口文件顶层代码**不能**无条件调用 `serve()`，否则 Worker 里也会尝试绑定同一个端口而崩溃——参照 `example_functions.ts` 用 `isMainThread` 做的判断。默认入口文件取 `process.argv[1]`，也可以通过 `serve({isolation:{entryFile: ...}})` 显式指定。

## 安全

- `/internal/function-reads/` 路径只靠随机令牌保护，只应暴露在运行时所在的内部网络。用 `ONTO_FUNCTION_CALLBACK_ADDR`（OMS 用 `ONTO_OMS_FUNCTION_CALLBACK_ADDR`）把它放到单独端口后，可以用网络策略限制来源（Helm chart 的 `networkPolicy.enabled`）。
- 运行时服务本身也不应对外暴露；建议设置 `ONTO_FUNCTION_RUNTIME_TOKEN`。
- Helm 和本地 compose 都给运行时容器加了只读根文件系统、非 root 用户、去掉全部 Linux capability、默认 seccomp profile，以及 CPU/内存限制；出方向网络策略只放行对 `action-api`、`query`、`automate`、`oms` 回调端口和 DNS 的访问。
- 由平台托管在 Kubernetes 上的函数（`functionHosting.kubernetes`）只能访问这四个组件的回调端口，不能访问外网、集群内的其他服务和 DNS。访问其他系统要用声明的 webhook。因为不能解析域名，`ONTO_FUNCTION_CALLBACK_URL` 要用 IP 地址，chart 的默认设置就是如此。

## 测试

```
python3 runtimes/python/test_runtime.py
node --experimental-strip-types --test runtimes/typescript/runtime.test.ts
```

## 镜像

`runtimes/python/Dockerfile` 和 `runtimes/typescript/Dockerfile` 构建运行示例函数的镜像。自己的函数可以基于这两个镜像，把模块复制到 `/app` 并覆盖 `CMD`（见 Dockerfile 开头的注释）。Helm chart 里用 `runtimes.python.enabled` / `runtimes.typescript.enabled` 部署。
