# MRO 示例前端（Spec 7.1）

一个真实调用后端接口的航空维修 Web 应用：工单看板、指派技师、停场飞机、语义搜索。用普通的 Vite + React + TypeScript 写的，没有引入状态管理库或 UI 框架，保持依赖最少。

**这份代码从来没有跑过 `npm install`、`npm run build` 或 `npm run dev`**——沙箱里没有 Node 环境，所有 GraphQL 查询和接口契约都是对照 `internal/graphqlgw/schema.go`、`internal/query/search.go`、`examples/ontology/` 的源码手工核对写的，但没有端到端跑过。按下面步骤验证时，`npm run build`（跑 `tsc -b`）是第一道关卡。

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
cp .env.example .env.local   # 按需修改地址和身份
npm install
npm run dev                   # http://localhost:5173
```

## 功能和已知限制

| 功能 | 实现方式 | 限制 |
|---|---|---|
| 工单看板 | GraphQL `workOrderSearch`，按状态分 4 列 | 每 8 秒轮询刷新，不是推送；最多取 100 条，没做翻页 |
| 指派技师 | GraphQL `assignWorkOrder` mutation | 技师列表是前端写死的 3 个人（T-1/T-2/T-3），不是查询出来的——示例本体里 Technician 没有自己的搜索场景 |
| 停场飞机 | GraphQL `groundAircraft` mutation | 无 |
| 语义搜索 | 直接调查询服务的 `POST .../objects/WorkOrder/search/semantic`（GraphQL 网关不转发这个接口） | 默认报 `SEARCH_NOT_CONFIGURED`：示例本体的 `WorkOrder.descriptionEmbedding` 向量属性是现成的，但对象类型级别的 `search.enabled` 默认关着；需要先改 `examples/ontology/object-types/work-order.yaml` 打开 `search: { enabled: true }`，重新发布，起 OpenSearch（`make search-up`）并跑一次 indexer（`make run-indexer`），参见仓库根 README 的"OpenSearch 全文与向量检索"一节 |

没有做的事：没有登录页（身份是 `.env` 里写死的头部）、没有错误重试、没有乐观更新（提交后等轮询或手动刷新才会看到结果）、没有使用 `ontoctl sdk generate` 产出的 TypeScript SDK（那是构建产物，不入库；这里直接拼 GraphQL 查询字符串，省去了生成步骤，但也失去了 SDK 的编译期类型检查）。

## 验证命令

```
cd web/mro-app
npm install
npx tsc -b --noEmit   # 类型检查；也是 build 脚本的第一步
npm run build
npm run dev
```
