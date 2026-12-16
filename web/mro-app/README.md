# MRO 示例前端（Spec 7.1）

一个真实调用后端接口的航空维修 Web 应用：工单看板、指派技师、停场飞机、语义搜索。用普通的 Vite + React + TypeScript 写的，没有引入状态管理库或 UI 框架，保持依赖最少。

类型检查和生产构建在 CI 的 "MRO frontend" 步骤里跑（`tsc --noEmit` 加 `vite build`）。

本地完整演示请从仓库根目录运行 [`/run-ontology-go`](../../.claude/skills/run-ontology-go/SKILL.md) 的启动脚本。它会启动 Mock MRO，并只在本地发布副本中把指派写回和补偿指向该服务；不会连接 `mro.internal`。下面的步骤用于手动连接现有后端。

## 需要先启动哪些服务

```
make dev-up                 # PostgreSQL、OpenFGA、Temporal
make run-oms                # 另开终端
make publish-example         # 把 examples/ontology 发布并激活
make run-query                # 另开终端，查询服务 :8082
make run-action               # 另开终端，Action 服务 :8081（写回/副作用需要更多依赖，见 README 主文档）
make run-graphql               # 另开终端，GraphQL 网关 :8084（批次 C）
```

默认用开发期的头部认证（`ONTO_AUTH_DEV_HEADERS=true`），不是真实 OIDC；默认权限建议先用 `ONTO_AUTHZ_ALLOW_ALL=true` 跑通演示，再切到真实的 OpenFGA 模型（`make fga-init` 之后用 `make run-query-fga`/`make run-action-fga`，`.env`/`VITE_ACTOR_GROUPS` 要填对应的组，见 `deploy/openfga/dev-tuples.json`）。

## 运行前端

```
cd web/mro-app
cp .env.example .env.local   # 按需修改代理目标和身份
npm install
npm run dev                   # http://localhost:5173
```

也可以在仓库根目录用 `make web-dev`。

**为什么要代理**：Go 服务不返回 CORS 头，浏览器直接跨域调用会被拦截。所以前端默认请求同源的 `/graphql` 和 `/query/...`，由 Vite 开发服务器转发：

| 浏览器路径 | 转发到 | 配置项 |
|---|---|---|
| `/graphql` | GraphQL 网关 | `VITE_GRAPHQL_TARGET`，默认 `http://localhost:8084` |
| `/query/api/v1/...` | 查询服务（去掉 `/query` 前缀） | `VITE_QUERY_TARGET`，默认 `http://localhost:8082` |

想一键起全套本地服务（数据库、Temporal、各服务、示例数据和前端），用仓库里的 `.claude/skills/run-ontology-go/run.sh start`。

## 看板（Trello 风格）

- **四个列表**：待处理、处理中、已完成、已取消。列表可以点标题收起；计数在筛选时显示"筛选后/总数"。
- **卡片**：优先级色块标签（P1 紧急到 P5 最低）、工单号、机号、截止时间（逾期红色、24 小时内黄色）、有描述的标记、负责人头像。停场飞机的卡片左侧有红色竖条。
- **拖拽改状态**：拖动时，可以放下的列表高亮，不允许的列表变淡并提示原因。放下后立即移动卡片（乐观更新），后端拒绝时自动退回并弹出错误提示。拖动或提交期间暂停轮询，不会把卡片弹回原处。
  - 待处理 → 处理中：需要技师，所以会弹出"指派技师"，走 `assignWorkOrder`。
  - 其他流转走新增的动作类型 `updateWorkOrderStatus`：待处理 → 已取消；处理中 → 待处理 / 已完成 / 已取消；已完成 → 处理中（重开）；已取消 → 待处理。前端的规则和动作的提交条件一致，后端仍会再校验一次。
- **卡片详情**：点卡片打开，显示优先级、负责人、截止时间、描述和飞机信息；右侧有"指派技师""停场飞机"和"移动到"操作。按 Esc 关闭。
- **筛选**：按关键字（工单号、摘要、描述、机号、技师）、优先级、只看停场飞机、只看未指派。
- **其他**：顶部统计紧急工单数和停场飞机数，显示本次查询的权限策略和上次同步时间；加载时显示骨架屏；操作结果用左下角提示条反馈；支持键盘打开卡片；尊重系统的"减少动态效果"设置。

## 功能和已知限制

| 功能 | 实现方式 | 限制 |
|---|---|---|
| 看板 | GraphQL `workOrderSearch`，一次取 200 条 | 每 8 秒轮询，不是推送；没有翻页；同一列表内不能拖动排序，卡片按优先级排列（本体里没有排序字段） |
| 改状态 | GraphQL `updateWorkOrderStatus` / `assignWorkOrder` | 需要重新发布示例本体，新动作类型才会出现在网关里 |
| 指派技师 | GraphQL `technicianSearch` 列出技师（按姓名排序，最多 100 人），`assignWorkOrder` 提交 | 没有按基地或资质筛选技师 |
| 停场飞机 | GraphQL `groundAircraft` | 无 |
| 语义搜索 | 直接调查询服务的 `POST .../objects/WorkOrder/search/semantic` | 默认报 `SEARCH_NOT_CONFIGURED`，需要先打开 `WorkOrder` 的 `search.enabled`、起 OpenSearch 并跑一次 indexer，见仓库根 README |

没有做的事：登录页（身份来自 `.env` 里的开发头部）、自定义背景、卡片评论和附件、在线协作光标。

## 验证命令

```
cd web/mro-app
npm install
npx tsc --noEmit -p tsconfig.json   # 类型检查；也是 build 脚本的第一步
npm run build
npm run dev
```
