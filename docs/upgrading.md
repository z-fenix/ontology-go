# 升级说明

从 `a154a31`（2026-12-18 合并）升级到包含本轮缺陷修复的版本时，按本页操作。先执行数据库迁移，再更新服务。

## 1. 数据库迁移

| 迁移 | 内容 | 注意 |
| :--- | :--- | :--- |
| `000034` | 外部登录状态入库 | 正在进行的外部登录需要重新开始 |
| `000035` | 管道历史来源、隔离行索引 | 会全表检查 `obj_history.object_snapshot` |
| `000036` | 触发器状态、边属性编辑标记 | 动作改过的链接，其现有边属性值记为“已编辑”，不会被数据源覆盖 |
| `000037` | 场景对象的密级标记 | 无 |
| `000038` | 内置检索索引的向量方式 | 修改主键；旧版 query-service 的内置检索在更新前会失败 |

## 2. 必须修改的配置

- **Helm 密钥**：每个组件只得到它需要的键。下列键要加到 `components.<组件>.extraSecretKeys`：
  - `ONTO_SOURCE_<连接器>_DSN`：indexer、query、automate、oms；
  - webhook 用 `env://` 引用的变量：action-api、action-worker、automate、oms。
- **反向代理**：在 `ONTO_IAM_TRUSTED_PROXIES`（Helm 为 `security.trustedProxies`）填写代理网段，否则审计日志记录的是代理地址。
- **虚拟表与时序**：query-service 需要 `ONTO_SOURCE_<连接器>_DSN`；使用 `dsnRef` 时，主机要在出站白名单里。否则返回 503 `VIRTUAL_CONNECTOR_UNAVAILABLE`。PostgreSQL 时序源需要 14 以上版本。
- **时序触发器**：数据源主机要在 automate-service 的 `ONTO_WEBHOOK_ALLOWED_HOSTS` 或出站白名单里。
- **向量服务**：query-service 和 agent-service 都要配置 `ONTO_EMBEDDING_URL`。
- **多组织**：automate-service 的 `ONTO_OMS_TOKEN` 需要平台管理员身份，才能处理非默认组织。

## 3. 升级后会开始执行的内容

升级前先检查下列定义，不需要的先停用：

- 状态为 `ACTIVE` 且填写了 `scheduleCron` 的管道，按 UTC 时间开始运行。`writeMode` 或 cron 无效的管道会报错，`@every` 这类写法也不支持。
- 已启用的阈值与时序自动化开始触发。首次评估只记录现状，不触发。
- 非默认组织的自动化、管道定时和回写开始运行。
- 已“激活”的提示词版本对真实模型调用生效。
- 没有 OpenSearch 时，某个类型第一次语义或混合检索会为它的全部对象调用向量服务，产生费用。

## 4. 行为变化

**登录与令牌**

- 客户端只能使用登记过的授权方式，否则返回 400 `unauthorized_client`，刷新令牌时也检查。`onto-agent auth login --username` 不再适用于生产环境的 `ontology-cli` 客户端，请改用设备登录。
- 令牌内省和吊销需要客户端认证；`/oauth/revoke` 不再接受个人访问令牌。
- 实时订阅在令牌过期时以 `closed` 事件结束。自行开发的客户端要换新令牌，并带 `Last-Event-ID` 重连。

**权限**

- OMS 的项目写入、健康告警处理、漂移检查、密钥列表（含 `ontoctl secret list`）、隔离行与死信只对本体管理员开放，其他人得到 403。
- 动作获批后以申请人的身份和当前权限执行。使用外部身份提供方时，需要申请人回来点“执行”。
- 非默认组织在 OpenFGA 中的对象名改为 `类型:org~<组织>~<主键>`。手写的元组要重新创建；这些组织里依赖审批人关系、尚未处理的场景审批要重新提交。默认组织不变。

**AI**

- 默认使用真实模型，没有配置密钥时返回 503。默认 Claude 模型改为 `claude-sonnet-5-5`，原默认模型已退役。
- 提示词标签 `declared` 为保留字，表示本体 YAML 中的提示词。
- 用另一种向量方式生成的文档与记忆只能按关键词搜到，需要时重新上传或重新保存。
- 没有保存原件的扫描件不能再做视觉抽取或导出问卷，需要重新上传。

**本体**

- `runtime: go` 的函数在发布时被拒绝。此前它能发布，但执行时总是返回 501。
