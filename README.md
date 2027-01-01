# ontology

自托管的本体平台：用 YAML 定义对象、关系和动作，编译校验后发布；各服务据此提供数据同步、权限、查询、动作、自动化、智能体和界面。

## 快速开始

```bash
go mod tidy                      # 拉取依赖并生成 go.sum
make fmt                         # gofmt
make test                        # 运行全部测试
make validate-example            # 构建并校验 examples/ontology
./bin/ontoctl validate examples/ontology --format json
./bin/ontoctl export examples/ontology
```

## 目录

```
cmd/                    服务：oms、action-service、query-service、indexer、fga-sync、automate-service、agent-service、
                        iam-service、mcp-server、graphql-gateway、workbench-service；命令行：ontoctl、onto-agent、seed、recovery
internal/spec/          元模型、YAML 加载与编译校验（compile*.go）、规则码表（rules.go）、版本对比与迁移
internal/               各服务的实现：oms、action、query、indexer、authz、search、automate、mcp、graphqlgw、iam、agent 等
pkg/functionsdk/        Go 函数运行时 SDK
runtimes/               TypeScript 和 Python 函数运行时
schemas/                本体文件的 JSON Schema
migrations/             平台数据库的迁移
api/openapi/            OMS、IAM、动作和查询服务的 OpenAPI 3.1.0 文档
deploy/                 Helm chart、OpenFGA 模型、开发环境脚本、观测配置
web/                    通用控制台 console 和三个示例前端
examples/               三个示例本体，以及各语言 SDK 的用法示例
```

## 示例

| 目录 | 本体 | 源库（连接器） | 内容 |
|---|---|---|---|
| `examples/ontology` | `mro` | `mro_db` | 航空维修：时序遥测、推演沙箱、经 webhook 写回外部维修系统 |
| `examples/supply-chain` | `supply_chain` | `erp_db` | 供应链：虚拟表、地理检索、两级审批、写回 ERP 数据库表 |
| `examples/enterprise-agent` | `enterprise_agent` | `workbench_db` | 智能体交付工作台：财务核对、问卷、知识审批发布并写回知识门户 |

- 每个示例都有动作、自动化、视图、写回目标和评测集。`seed.sql` 创建并填充**源表**，要在连接器指向的数据库里执行，再由索引器同步成对象。
- `make dev-full-up` 启动整套服务，并自动发布三个示例、建立源库和完成首次同步。外部维修系统由 mock-mro 代替。
- 三个示例都有端到端用例，见“端到端测试”。

## 已实现的规则

规则码表以 `internal/spec/rules.go` 为准：SARIF 输出用它生成规则元数据，测试保证代码里用到的每个规则码都在码表里，且下表与码表一致。

| 代码 | 级别 | 含义 |
|---|---|---|
| G000 | 错误 | 读取或解析失败：文件无法读取，或 YAML 语法错误。 |
| G001 | 错误 | 缺少或重复的 ontology 定义：必须恰好有一个 `ontology` 定义。 |
| G002 | 错误 | apiName 重复：同一 kind 下 apiName 必须唯一；属性名在对象类型内唯一。 |
| G003 | 错误 | 命名不符合规范：对象类型、值类型用 `^[A-Z][A-Za-z0-9]{1,63}$`；属性、链接、动作用 `^[a-z][A-Za-z0-9]{1,63}$`；本体用 `^[a-z][a-z0-9_]{1,63}$`。 |
| G004 | 错误 | 保留的属性名：以 `_` 开头的名字留给系统列。 |
| G005 | 错误 | 结构错误或未知字段：字段类型不对，或出现了未知字段（拼写错误不会被静默忽略）。 |
| G006 | 错误 | 顶层 kind 不唯一：每个文件只能有一个顶层 kind 键。 |
| G007 | 错误 | 未知的顶层 kind：顶层键必须是 ontology、cipherChannel、cipherChannels、codeRule、codeRules、valueTypes、sharedProperties、objectType、objectTypes、interfaceType、interfaceTypes、linkTypes、actionType、actionTypes、functionType、functionTypes、skillType、skillTypes、agentType、agentTypes、automationType、automationTypes、objectView、objectViews、workshopApp、workshopApps、writebackSink、writebackSinks、eventSubscription、eventSubscriptions、webhooks、migrations 之一。 |
| VT001 | 错误 | 值类型的 baseType 非法：baseType 必须是标量类型。 |
| VT002 | 错误 | 约束与类型不匹配：regex 和长度只用于 string，min/max 只用于数值和时间类型，enum 只用于 string 和 integer。 |
| VT003 | 错误 | 正则表达式无法编译：regex 必须能被 Go RE2 编译。 |
| VT004 | 错误 | 值类型物理量纲或单位非法：valueType 的 dimension 与 unit 须成对声明在数值型 baseType（integer/long/double/decimal）上，dimension 仅支持 length/mass/temperature/pressure/speed/volume/duration，且 unit 必须属于该量纲的规范单位集合。 |
| OT001 | 错误 | 主键非法：primaryKey 必须是已声明的 string、uuid、integer 或 long 属性，且 required。 |
| OT002 | 错误 | titleProperty 非法：titleProperty 必须是已声明的属性。 |
| OT003 | 错误 | valueType 引用错误：属性引用的值类型必须存在，且 baseType 与属性类型一致。 |
| OT004 | 错误 | 属性过多：单个对象类型最多 500 个属性。 |
| OT005 | 错误 | datasource 的 connector 未声明：datasource.connector 必须在 ontology.connectors 中声明。 |
| OT006 | 错误 | 冲突策略缺少时间戳列：MOST_RECENT_VALUE 需要 timestampColumn。 |
| OT007 | 错误 | 物理列名冲突：两个属性不能映射到同一个物理列。 |
| OT008 | 错误 | derivedFrom 非法：derivedFrom 只能用于 vector 属性，并指向同一对象类型的 string 或 attachment 属性。 |
| OT009 | 警告 | 对象类型没有 datasource：这种对象只能由动作创建。 |
| OT010 | 错误 | authz 模板引用了未知属性：authz.tuples 的模板只能引用已声明的属性。 |
| OT011 | 错误 | 属性类型非法：无法解析属性的 type。 |
| OT012 | 错误 | sensitivity 非法：sensitivity 必须是 PUBLIC、INTERNAL、CONFIDENTIAL、RESTRICTED 之一。 |
| OT013 | 错误 | properties 为空：properties 必须是非空映射。 |
| OT015 | 错误 | columnMapping 引用了未知属性：datasource.columnMapping 的键必须是已声明的属性。 |
| OT016 | 错误 | pkReuse 非法：pkReuse 必须是 allow 或 forbid。 |
| OT017 | 错误 | search.textFields 非法：textFields 的每一项必须是本类型已声明的字符串属性，敏感度不超过 INTERNAL，且 search.enabled 为 true。 |
| OT018 | 错误 | visibleToRelation 非法：visibleToRelation 只能声明在配置了 authz 的对象类型属性上，且关系名非空。 |
| OT019 | 错误 | derived 派生属性非法：derived 必须恰好指定 select、aggregate 或 expr 之一，不能作为主键或 required，引用的链接与源属性类型必须匹配且无循环依赖。 |
| OT020 | 错误 | struct 字段定义非法：fields 只能声明在 type: struct 或 array<struct> 的属性或函数参数/返回值上，字段名必须符合成员命名规则、类型合法且嵌套不超过 3 层。 |
| OT026 | 错误 | markings 安全标签或多数据源配置非法：markings 项必须符合 CATEGORY:NAME 格式；多数据源对象类型必须拥有唯一的源 ID、至少一个 PRIMARY 源、不支持 VIRTUAL 模式，且共享属性必须指定不同 priority 或均采用 MOST_RECENT_VALUE。 |
| OT027 | 错误 | tenantScope 非法：tenantScope 必须是 TENANT_ISOLATED（默认）或 SHARED。 |
| LT001 | 错误 | 链接端点的对象类型不存在：链接两端的对象类型必须存在。 |
| LT002 | 错误 | 导航名冲突：链接两端的 apiName 不能与端点对象的属性名或其他导航名冲突。 |
| LT003 | 错误 | 链接实现方式非法：foreignKey、joinTable 和 viaObjectType 必须三选一；多对多链接须使用 joinTable 或 viaObjectType。 |
| LT004 | 错误 | 外键属性非法：foreignKey.property 必须在 `on` 指定的对象上存在，类型与对端主键一致。 |
| LT005 | 错误 | joinTable 的 connector 未声明：joinTable.connector 必须在 ontology.connectors 中声明。 |
| LT006 | 错误 | 链接边属性非法：边属性只能声明在 joinTable 多对多链接上，不支持 vector 类型，且列名不得冲突。 |
| LT009 | 错误 | 对象化关系（viaObjectType）配置非法：viaObjectType 必须指向已存在的物化对象类型，fromProperty 与 toProperty 必须为该对象上两个不同的存储标量属性且类型分别与两端主键一致。 |
| LT010 | 错误 | 链接边属性单元格级动态脱敏策略（maskingPolicy）非法：linkType.properties 上的 maskingPolicy 仅允许声明在 joinTable 链接的标量边属性上；combine 仅支持 ALL/ANY，maskMode 仅支持 NULL/LAST4/EMAIL/SHA256_PREFIX（其中 LAST4/EMAIL 仅限 string），rules 不可为空且表达式仅允许引用同一链接已声明的合法受控边属性与主体属性。 |
| HC001 | 错误 | 数据新鲜度质检配置非法：healthChecks.freshness.maxSyncLagMinutes 必须大于 0 且 severity 合法。 |
| HC002 | 错误 | 数据完整性质检配置非法：healthChecks.completeness 引用的属性必须是存储列，maxNullRatio 必须在 [0, 1] 之间。 |
| HC003 | 错误 | 引用完整性质检配置非法：healthChecks.referentialIntegrity 必须引用当前对象类型上的外键链接或外键属性。 |
| HC004 | 错误 | 数据唯一性质检配置非法：healthChecks.uniqueness 引用的属性必须是当前对象类型的已声明存储列。 |
| HC005 | 错误 | 高阶数据质检或级联熔断配置非法：healthChecks.volumeDrift、numericBounds/distribution、customPredicate（受控声明式 where 谓词）参数非法，或 onFailure（ALERT_ONLY / BLOCK_DOWNSTREAM）与严重级别配置冲突。 |
| HC006 | 错误 | 跨对象语义守恒不变量质检（crossObjectInvariants）非法：crossObjectInvariants 仅支持物化对象类型经本地或同库物化跨本体链接下推 SQL 校验 LINK_CARDINALITY（minCount/maxCount 非负且 min<=max）、AGGREGATE_EQUALITY（本对象与目标对象存储数值非密文列按 sum/count/min/max 聚合比对且 tolerance >= 0）或 PROPERTY_COMPARISON（跨单跳链接比对源与目标非密文兼容标量列的 ==/!=/</<=/>/>= 关系）。 |
| AT001 | 错误 | 规则和函数必须二选一：动作类型必须恰好有 rules 或 function 之一。 |
| AT002 | 错误 | 参数类型非法：参数类型必须是标量、geopoint、geoshape、struct、array<T>、attachment、mediaReference、objectRef<T/@I>、objectRefList<T/@I> 或 objectSet<T/@I>，且目标类型存在。 |
| AT003 | 错误 | CEL 表达式无效：每条 submissionCriteria 都必须能编译且返回 bool。 |
| AT004 | 错误 | 规则或副作用非法：Set 中的属性必须存在且类型匹配；副作用必须是 webhook 或 notifyTo。 |
| AT005 | 错误 | 编辑目标不是对象参数：modifyObject 和 deleteObject 的 object 必须引用 objectRef 参数。 |
| AT006 | 错误 | createObject 缺少必填属性：createObject 必须给主键和所有 required 属性赋值。 |
| AT007 | 错误 | webhook 不存在：副作用引用的 webhook 必须已定义。 |
| AT008 | 错误 | WRITEBACK webhook 过多：每个动作类型最多一个 WRITEBACK webhook。 |
| AT009 | 错误 | 权限配置非法：permission.on 必须引用 objectRef 参数，且该对象类型配置了 authz。 |
| AT010 | 警告 | 暴露给 Agent 的动作缺少说明：ai.exposeToAgents=true 时应填写 description。 |
| AT011 | 错误 | 多跳关系访问非法：多跳访问只能经过单值导航，且不超过 3 跳。 |
| AT012 | 错误 | 动作审批策略非法：approval.when 必须是合法的布尔 CEL 表达式，且每个审批阶段必须配置审批人组、OpenFGA 关系或合法的动态属性审批人（approverFromProperty）。 |
| AT013 | 错误 | 动作参数动态表单规则非法：参数 visibleWhen 必须是合法布尔 CEL 表达式，optionsFrom 引用的目标对象类型、字段及级联 filter 中的 {{param}}/{{objParam.prop}} 必须存在。 |
| AT014 | 错误 | 函数编辑权限声明非法：function.editRelations 的键必须是配置了 authz 的对象类型，值是调用者必须拥有的 OpenFGA 关系。 |
| AT015 | 错误 | 动作函数默认值预填、分组布局或参数依赖环非法：defaultFromFunction 仅允许绑定已声明的只读 FunctionType（禁止绑定写动作 ActionType）且参数与输出字段必须匹配；sections 分组 ID 须唯一且参数存在；visibleWhen、optionsFrom.filter 与 defaultFromFunction.params 之间不得存在循环依赖。 |
| AT016 | 错误 | 动作函数型提交校验器配置非法：submissionCriteria 每项必须精确声明 expr 或 function 之一；function.ref 仅允许绑定当前本体已声明的托管只读 FunctionType（禁止绑定 ActionType 或 kind=llm 非确定性函数），params 模板引用的动作参数与函数参数必须匹配，timeoutMs 若声明须落在 [100, 5000] 毫秒范围内。 |
| AT017 | 错误 | 函数的系统身份读取声明非法：function.systemReader 须写明 IAM 服务账号 principalId，并逐个列出可读的已物化对象类型和属性；不支持加密属性、向量和查询时计算的派生属性。发布时该账号须启用，且已由管理员授权给本体。 |
| AT018 | 错误 | PRE_COMMIT 同步动作 Webhook 或模板参数配置非法：单动作最多声明 1 个 mode=PRE_COMMIT 的同步 Webhook，timeoutMs 须位于 [200, 10000] 毫秒范围内，responseMapping 的 JSONPath 须以 $ 开头且键符合成员命名规范；Webhook URL/Body 模板引用的参数与对象属性以及规则中引用的 {{webhookResponse.<key>}} 必须已声明且不可读取 Cipher 密文列。 |
| AT019 | 错误 | 条件规则 when、objectSet 批量参数或跨规则引用 {{rules.<id>}} 非法：规则 id 在动作内须唯一且符合成员命名规范，when 必须是合法布尔 CEL 表达式且禁止读取 Cipher 密文列；{{rules.<id>}} 仅允许引用前序已声明的 createObject 或 createOrModifyObject 规则且目标类型与外键/链接端点兼容；modifyObject 绑定接口集合参数时赋值属性须为接口已声明的非主键非派生存储列。 |
| AT022 | 错误 | 动作复合或空间参数结构、默认值或赋值类型非法：ActionParam 的 fields 仅可声明在 struct 或 array<struct> 参数上且不超过最大嵌套深度；struct/array/geopoint/geoshape 参数的默认值与模板字段路径（{{structParam.field}} / {{geoParam.lat}}）须匹配声明结构，且整值赋值给对象属性时须满足类型与结构兼容。 |
| WH001 | 错误 | webhook 模板括号不配对：URL 和 body 中的 {{ }} 必须成对出现。 |
| WH002 | 错误 | secretRef 前缀非法：auth.secretRef 必须以 vault:// 或 env:// 开头。 |
| WH003 | 错误 | 连接器或 Webhook mTLS 证书与 OAuth2 配置非法：Connector 与 Webhook 的 tls.clientCertSecretRef 与 tls.clientKeySecretRef 必须成对出现，所有 tls.*SecretRef 及 Webhook oauth2.clientSecretRef 必须以 vault:// 或 env:// 开头且 oauth2 须提供非空 tokenUrl 与 clientId。 |
| MG001 | 错误 | 迁移与本体不一致：迁移引用的对象类型或属性不存在，或与当前版本到新版本的变化不符（发布时还会对照当前激活版本检查）。 |
| MG002 | 警告 | 迁移已经执行过：当前激活版本已经包含这个变化，可以从源文件里删掉这条迁移。 |
| MG003 | 警告 | 重命名后源列变了：重命名的属性按新名字推导源表列名；源表没改列名时需要补 columnMapping。 |
| MG004 | 错误 | 表达式属性转换迁移（transformProperty）配置非法：transformProperty 必须指向已声明的非虚拟对象类型上存在的持久化非主键、非派生、非 Cipher、非向量目标属性，且 expr 必须通过沙箱 CEL 语法校验并仅允许读取同行 object.* 非派生非密文持久化属性。 |
| MG005 | 错误 | 对象类型重命名迁移（renameObjectType）配置非法：renameObjectType 必须指定合法且不同的源/目标物化对象类型（from 与 to），源类型须在上一激活版本存在且在新版本移除，目标类型须为新版本新增物化类型且主键属性名与类型保持不变，且单次发布不得包含重复、链式或环形重命名。 |
| SCH001 | 错误 | 不符合 JSON Schema：文件结构不符合 schemas/ 下的 JSON Schema（ontoctl validate --schema）。 |
| IF001 | 错误 | 接口类型重复或命名非法：interfaceType 的 apiName 必须唯一，并匹配对象类型命名规则。 |
| IF002 | 错误 | 接口属性非法：接口属性必须是有效属性类型（标量、array、geopoint、geoshape、attachment 或 struct）；不能是 objectRef 或 vector，也不能带 derivedFrom 或 derived。 |
| IF003 | 警告 | 接口没有属性：没有属性也没有关系的接口无法用于筛选，可能是遗漏了 properties。 |
| IF004 | 错误 | 接口关系契约非法：interfaceType.links 的 apiName 必须唯一且符合成员命名规则，cardinality 必须是 ONE 或 MANY，target 必须是已声明的对象类型或 @<InterfaceType>。 |
| IF005 | 错误 | 接口继承声明非法或循环继承：interfaceType.extends 中的父接口必须已声明、不可重复、不可自继承且不得构成继承环（DAG）。 |
| IF006 | 错误 | 接口继承属性或关系契约冲突：多继承或子接口覆写时，同名属性的类型必须一致且不得放宽父接口的 required: true；同名关系的 cardinality 必须一致且目标类型须相同或协变收紧。 |
| IM001 | 错误 | implements 引用了未知接口：对象类型的 implements 列表中的名字必须是已声明的 interfaceType。 |
| IM002 | 错误 | 对象类型未满足接口契约：对象类型必须为接口的每个属性提供同名、同类型的属性（必填时也必须必填），并为接口的每个关系提供同名、同基数且目标兼容的链接。 |
| SP001 | 错误 | 共享属性定义非法：sharedProperties 的 apiName 必须唯一且符合属性命名规则，type 必须合法且非 vector。 |
| SP002 | 错误 | sharedProperty 引用非法：属性引用的 sharedProperty 必须已定义，且若同时填写 type 或 valueType 必须与共享属性一致。 |
| AU001 | 错误 | 触发条件非法：trigger 必须恰好有 event、schedule、objectSet、timeseries 或 geofence 之一。 |
| AU002 | 错误 | event 触发器非法：event.objectType 必须存在，event.on 必须是 CREATE、MODIFY 或 DELETE 之一，event.sources（如果填写）必须是非空的 ACTION/DATASOURCE 列表。 |
| AU003 | 错误 | schedule 非法：schedule.cron 必须是合法的 5 段 cron 表达式，schedule.timezone（如果填写）必须是已知的 IANA 时区名。 |
| AU004 | 错误 | action 引用了未知动作类型：automationType.action.type 必须是已声明的 actionType。 |
| AU005 | 错误 | 参数模板括号不配对：action.parameters 和 event.condition 中的 {{ }} 必须成对出现（真正的变量名和 CEL 语法只在 internal/automate 运行时检查）。 |
| FT001 | 错误 | 函数类型定义非法：functionType 的 apiName 必须唯一且符合成员命名规则，必须指定合法的 function(runtime, ref)。 |
| FT002 | 错误 | 函数参数类型非法：functionType 参数类型必须是有效值类型、objectRef<T/@I>、objectRefList<T/@I> 或 objectSet<T/@I>，且目标类型存在。 |
| FT003 | 错误 | 函数返回类型非法：functionType.output 必须存在，且类型是有效值类型、objectRef<T/@I> 或 objectRefList<T/@I>。 |
| CR001 | 错误 | 编码规则定义非法：codeRule 的 apiName、resetPolicy、timezone 与 segments 定义必须合法。 |
| CR002 | 错误 | 编码规则引用非法：属性或主键策略引用的 codeRule 必须已声明且属性类型为 string。 |
| FT004 | 错误 | 函数声明的 webhook 不存在：functionType 引用的每个出网 webhook 都必须在 webhooks 中定义。 |
| FT005 | 警告 | 暴露给 Agent 的函数缺少说明：functionType 的 ai.exposeToAgents=true 时应填写 description。 |
| FT006 | 错误 | AIP Logic (llm) 函数配置非法：kind=llm 的 functionType 必须提供 llm.prompt.template 或非空的 llm.blocks，且不能与 function/expression 同时存在。 |
| FT007 | 错误 | AIP Logic 严禁声明写操作工具：AIP Logic 是严格只读推理函数，llm.allowedTools 仅允许只读本体工具白名单，禁止调用任何写动作或沙箱修改工具。 |
| FT008 | 错误 | AIP Logic 多模态输入绑定（mediaInputs）配置非法：llm.mediaInputs 仅允许声明在 kind=llm 函数上且单函数不超过 4 项；param 必须引用当前函数已声明的 objectRef<T> 参数，property 必须为目标对象类型上已声明的 mediaReference、array<mediaReference> 或 attachment 属性且不可重复绑定，maxPages 若声明须在 1..20 范围内。 |
| FT009 | 错误 | AIP Logic 引用核验策略（citationPolicy）非法：llm.citationPolicy 仅支持 AUDIT_ONLY、STRIP_UNVERIFIED 或 BLOCK_ON_UNVERIFIED。 |
| FT010 | 错误 | 托管函数声明式契约测试（functionTests）非法：functionTest 须具有唯一成员名 apiName，绑定已声明的 functionType，补齐必填参数且不得包含未声明参数，asPrincipal 密级/标记合法，mockObjects 须指向已知对象类型且包含主键字段，mockLinks 须指向已知关系类型且仅含已声明边属性，mockLlmOutput 仅允许声明在 kind=llm 函数上，mockBlockOutputs 与 expect.blockOutputs 仅允许引用已声明的 llm.blocks 节点，expect 须明确声明 output 或 errorCode 之一（不可同时或均不声明）且 maxDurationMs 不可为负数。 |
| FT011 | 错误 | 分块式 AIP Logic 有向管线（llm.blocks）配置非法：llm.blocks 中每个块须具备唯一成员名 id 与合法 kind（query_objects、call_function、cel_compute、llm_structured 或 conditional），显式 dependsOn 与隐式 blocks.<id> 引用必须指向已声明块且构成无环有向图（DAG），query_objects 须绑定已知对象或接口类型且 limit 在 1..500，call_function 仅可调用已声明只读函数且禁止自调用或跨函数成环，cel_compute/conditional 须通过 CEL 语法检查，llm_structured 须提供 prompt.template，resultBlock（若声明）须指向已声明块。 |
| OT028 | 错误 | 虚拟表数据源配置非法：datasource.mode 必须为 MATERIALIZED 或 VIRTUAL；VIRTUAL 模式仅支持 postgres、mysql、mssql、clickhouse、rest 连接器或托管 iceberg 数据集。 |
| OT029 | 错误 | 时序属性联邦配置非法：timeseries 配置仅适用于 type=timeseries 属性，且引用的 connector 或 functionRef 必须已声明。 |
| VW001 | 错误 | 视图或工作台应用定义非法：objectView / workshopApp 的 apiName 必须唯一且符合成员命名规范，objectView.objectType 必须存在。 |
| VW002 | 错误 | ObjectView 引用了未知本体资产：objectView 中引用的属性、关联关系、动作类型或时序属性必须在目标对象类型上真实存在。 |
| VW003 | 错误 | WorkshopApp 组件绑定了未知资产或变量：workshopApp 组件引用的变量、对象类型、属性、动作或参数绑定必须已在当前应用或本体中声明，动作的对象参数必须接受所绑定对象的类型。 |
| VW004 | 错误 | WorkshopApp 变量或组件配置非法：workshopApp 的变量名与组件 ID 必须唯一，且组件 kind 与变量 kind 必须是支持的枚举值。 |
| VW005 | 错误 | WorkshopApp 多页面或访问控制配置非法：workshopApp.pages 的页面 ID 必须唯一且非空，每页至少包含一个组件，navigation 仅支持 tabs/sidebar，access.requiredMarkings 须符合 CATEGORY:NAME 格式。 |
| VW006 | 错误 | Workshop 通用图表组件配置非法：chart 组件必须声明合法的 chartType（bar/line/area/pie/donut）、已声明的 groupBy 属性以及合法的聚合指标配置。 |
| VW007 | 错误 | Workshop 声明式事件或按钮配置非法：events 与 button_group 仅支持声明式强类型动作（navigatePage/navigateApp/setVariable/openDrawer/openActionDrawer/closeDrawer/runAction/stageAction/generateDossier/refreshObjectSet/resetFilters），且引用的目标应用、页面、变量（跨应用仅限 scalar/selectedObject）、视图、报告或动作必须存在；动作的对象参数与跨应用带往的变量必须接受所绑定对象的类型；使用 stageAction 的应用必须设置 enableActionCart: true，否则暂存的动作无处查看和提交。 |
| VW008 | 错误 | 可编辑甘特图写回绑定非法：editable=true 的 gantt_timeline 必须绑定 actionType，且声明的 startParam、endParam、laneParam 必须在目标动作参数中存在。 |
| VW009 | 错误 | Workshop 派生变量绑定非法：kind=function 的派生变量仅允许绑定已声明的只读 FunctionType（禁止绑定写动作 ActionType）且不得自引用；kind=aggregation 必须绑定已声明的 objectSet 变量与合法聚合算子及属性。 |
| VW010 | 错误 | Workshop 条件显隐规则非法：组件或页面的 visibleWhen 仅支持声明式零 eval 比较算子（eq/ne/gt/gte/lt/lte/in/contains/isEmpty/isNotEmpty/truthy/falsy），且引用的基础变量必须在当前 WorkshopApp.variables 中声明。 |
| VW011 | 错误 | Workshop 实时订阅、批量动作或行内直改绑定非法：live/debounceMs 仅适用于 objectSet 变量；bulkActions 与 inlineEdit 必须绑定已声明的 ActionType 及合法对象/值参数，且行内直改禁止绑定主键或派生属性。 |
| VW012 | 错误 | Workshop Markdown 插值或对象对比控件配置非法：markdown_card 必须声明非空 markdownTemplate，禁止原始危险 HTML/脚本标签，且模板中引用的 {{var}} 须在 WorkshopApp.variables 中声明；object_diff 的 diffMode 仅支持 objects/scenario，引用的变量与 diffProperties 必须合法存在。 |
| VW013 | 错误 | Workshop 树形层级表控件配置非法：tree_table 必须绑定已声明对象类型上由自关联单值外键 LinkType 支撑的 parentProperty，且 maxDepth 须在 1..10 范围内。 |
| VW014 | 错误 | Workshop 空间态势地图或运营分诊队列配置非法：spatial_map 必须声明至少一个绑定含 geopoint / geoshape 属性 objectSet 变量的图层，且空间圈选目标变量须为含空间属性的 objectSet，图层可用 events.onRowClick 设置自己的点击事件；operational_queue 必须绑定 objectSet、时间类型 slaDueProperty 及合法受控分诊动作。 |
| VW015 | 错误 | 多态接口视图、工作台绑定或 Quiver 嵌入卡片配置非法：objectView 与 workshopApp.variables（objectSet/selectedObject）必须精确声明 objectType 或 interfaceType 之一（不可同时声明或同时缺失）；绑定 interfaceType 时引用的属性、关联关系、聚合指标字段与控件列必须在该 interfaceType 上已声明。动作的对象参数（按钮、点击事件、动作面板、批量动作、行内修改与运营队列）必须接受该接口或其上级接口；navigateApp 带往接口变量的对象须为同一接口、其下级接口或实现它的对象类型；map、semantic_search、kanban_board、gantt_timeline、editable_grid、object_list、pivot_table 与 custom 不能绑定接口变量；quiver_card 须声明 quiverCard（引用 boardId 或合法内联 cardKind），其 parameterBindings 须引用已声明变量且内联字段须存在。 |
| VW016 | 错误 | Workshop 流程挖掘瓶颈图控件配置非法：process_flow 必须绑定具备 stateMachine 或合法枚举 stateProperty 的物化对象类型 objectSet 变量，必须声明 processFlow 配置且 slaThresholdSeconds > 0，targetVariable（若声明）须为同对象类型的 objectSet 变量，且 events.onNodeClick / events.onEdgeClick 仅允许声明式事件动作。 |
| VW017 | 错误 | ObjectView 360° 多页签或富组件配置非法：objectView.tabs 的页签 ID 须合法唯一且标题非空，access.requiredMarkings 须符合 CATEGORY:NAME 格式，visibleWhen 仅允许零 eval 属性谓词，每页至少包含一项内容区块，且页签内引用的属性、关系、时序、空间地理属性、流程状态属性、媒体/附件或 Quiver 卡片配置必须合法存在。 |
| VW018 | 错误 | Workshop 嵌入子模块配置或嵌套关系非法：embedded_module 控件必须声明 embeddedModule.targetApp 指向当前本体已声明的其他 WorkshopApp（禁止自嵌套、循环嵌套或嵌套深度超过 3 层），pageId（若声明）须存在于目标应用中，inputBindings 与 outputBindings 的父子变量必须存在、类型兼容且不得写入只读派生变量。 |
| VW019 | 错误 | Workshop URL 变量双向深链配置非法：仅 scalar 或 selectedObject 类型变量允许声明 syncToUrl / urlParam；urlParam 须符合合法查询参数名格式（^[a-zA-Z][a-zA-Z0-9_-]{0,63}$），在同一 WorkshopApp 内必须唯一且不得与保留控制台查询参数（ontology、page、module、branch、scenario、scenarioId、purpose、lang、locale、ui、tab、pk、type、objectType、app、view、cartId）冲突。 |
| VW020 | 错误 | Workshop 多情景并发决策矩阵（scenario_matrix）配置非法：scenario_matrix 控件必须声明 scenarioMatrix 配置，绑定已声明的 objectSet 变量（objectSetVariable 或 inputVariable），maxScenarios（若声明）须落在 2..6，metrics 不可为空且每项须具唯一 id、非空 label、合法聚合算子 op、已声明目标属性 field（非 count 必填）、非负 weight、合法 direction（maximize/minimize/neutral）及合法约束算子 constraintOp（eq/ne/gt/gte/lt/lte 且配对 constraintValue）。 |
| VW021 | 错误 | Workshop 沙箱自定义插件组件（customIframe）配置非法：custom 控件声明 customIframe 时必须提供合法的 iframeUrl（仅允许 https://、http://localhost、http://127.0.0.1 或站内相对路径 /，严禁 javascript:/data:/file:/blob: 等危险协议），height（若声明）须在 120..2400 像素范围内，inputVariables 与 writableVariables 必须已在当前 WorkshopApp.variables 中声明（且 writableVariables 不可写入只读派生变量），allowedActions 须引用当前本体已声明的 ActionType，且开启 allowStageAction 时当前应用必须设置 enableActionCart: true。 |
| OT030 | 错误 | 管道变换 SQL 或 Schema Drift 策略非法：datasource.transformSql 必须是单条只读 SELECT/CTE 查询且禁止 DML/DDL；schemaDriftPolicy 必须为 WARN、BLOCK 或 IGNORE。 |
| OT031 | 错误 | 索引声明非法：indexes 的每一项须有 1 到 8 个不重复的字段，且是本类型已声明、可排序的存储属性（不能是派生、向量、数组、结构或地理类型）；direction 为 asc 或 desc；不能有两个相同的索引；VIRTUAL 数据源的类型不能声明索引。 |
| OT032 | 警告 | 索引字段可能过长：PostgreSQL 会拒绝索引项超过约 2700 字节的行，写入时才报错。建议给索引里的 string 字段设置 maxLength 或 enum，各字段合计不超过 600 个字符。主键、唯一属性和外键除外，它们本来就有索引。 |
| OT033 | 错误 | 数据源同步方式配置非法：datasource.syncMode 必须为 polling、logical_replication、mysql_binlog 或 incremental_files；logical_replication 仅支持物化（非 VIRTUAL）的 postgres 连接器，mysql_binlog 仅支持物化（非 VIRTUAL）的 mysql 连接器，二者均不可与 transformSql 同时使用，incremental_files 仅支持 s3_parquet 和 sftp 连接器，replicationSlot/publication 须为合法小写 PostgreSQL 标识符。 |
| OT034 | 错误 | 语义生命周期状态非法：对象类型或属性的 status 必须为 EXPERIMENTAL、ACTIVE 或 DEPRECATED。 |
| OT035 | 错误 | 对象 TTL 自动归档策略非法：retention 仅支持物化对象类型，ttlDays 须大于 0，archiveDataset 必须为合法非空数据集标识，mode 仅支持 SOFT_DELETE 或 HARD_DELETE。 |
| OT036 | 错误 | 连接器安全配置非法：sftp 连接器必须提供 hostKeyFingerprint（防中间人攻击），webhook_push 连接器必须提供合法的 hmacSecretRef（vault:// 或 env://）。 |
| OT037 | 错误 | 属性渲染元数据或条件格式规则非法：renderHints 的 format、precision、currencyCode 与 conditionalFormatting 算子/语义色阶必须合法且与属性数据类型兼容。 |
| OT038 | 错误 | 对象密级继承或行级写策略配置非法：markingInheritance 的 defaultMarkings 须符合 CATEGORY:NAME 格式且 inheritFromLinks 须指向当前对象类型关联的已声明链接；writePolicy 须声明至少一条合法 ABAC 谓词规则且 operations 仅支持 CREATE/MODIFY/DELETE。 |
| OT039 | 错误 | 主数据实体消解配置非法：entityResolution 仅支持物化对象类型，threshold 须在 (0, 1] 范围内，启用时 matchFields 不可为空且仅允许引用已声明的持久化标量属性与合法匹配器（exact/trigram/levenshtein/jaro_winkler）。 |
| OT040 | 错误 | 对象状态机配置非法：stateMachine 仅支持物化对象类型，property 须为已声明的持久化 string 属性，所有状态须落在绑定枚举内，terminalStates 不得存在出边，allowedActions 须引用已声明动作，enforceOnSync 仅支持 WARN 或 BLOCK。 |
| OT041 | 错误 | 多模态引用属性约束非法：mediaConstraint 仅允许声明在 mediaReference（或 array<mediaReference>）属性上，allowedMediaSets 项须为非空合法标识且不重复，acceptMimeTypes 须为合法 MIME 类型或通配符模式，且 mediaReference 不可作为 titleProperty。 |
| OT042 | 错误 | OLAP 或托管 Iceberg 虚拟表联邦配置非法：datasource.dataset 与 datasetBranch 仅允许在 VIRTUAL 模式下声明且不可与 connector、endpoint、transformSql 或 logical_replication 混用；clickhouse 与 mssql 虚拟表必须声明 table 且禁止声明 endpoint/itemsPath。 |
| OT043 | 错误 | Cipher 列级加密通道或属性配置非法：cipherChannel 的 apiName 须合法唯一且 defaultMaskPattern 仅支持 full/last4/email；属性 cipher.channel 必须指向已声明的 cipherChannel，仅允许声明在非虚拟物化对象类型的持久化 string 属性上，不可用于 primaryKey、titleProperty、派生属性、全文检索 textFields、向量 derivedFrom、stateMachine 或 authz 元组，也不能被 restrictedView 或 writePolicy 的规则，以及动作的 submissionCriteria、visibleWhen、approval.when 和 approverFromProperty 引用。 |
| OT044 | 错误 | 函数派生属性（derived.function）配置非法：derived.function 不可与 select/aggregate/expr 共存，ref 必须绑定当前本体已声明的托管只读 FunctionType（禁止绑定 ActionType 或 kind=llm 函数），inputProperties 必须非空、无重复且全部为同一对象类型上已声明的非派生非 Cipher 非向量持久化属性，timeoutMs 若声明须落在 [100, 5000] 毫秒范围内。 |
| OT045 | 错误 | 大规模实体解析分块与合并胜出策略非法：entityResolution.blockingKeys 与 survivorship 仅支持物化对象类型的持久化非向量属性，禁止在 blockingKeys 或 matchFields 中引用 Cipher 密文列；NORMALIZED_PREFIX 要求 prefixLength 位于 1..32，TRIGRAM 仅支持 string 属性且 minSimilarity 须位于 (0, 1]；使用 SOURCE_PRIORITY 时 sourcePriority 须非空且匹配已绑定数据源或管道标识；Cipher 属性的 survivorship 仅允许 TARGET_PREFERRED、MOST_RECENT_EDIT 或 NON_NULL。 |
| OT046 | 错误 | 单元格级动态 ABAC 属性脱敏策略（maskingPolicy）非法：property.maskingPolicy 仅允许声明在非主键、非向量、非函数派生、非 Cipher、非全文/向量索引源的标量属性上；combine 仅支持 ALL/ANY，maskMode 仅支持 NULL/LAST4/EMAIL/SHA256_PREFIX（其中 LAST4/EMAIL 仅限 string），rules 不可为空且表达式仅允许引用同对象非主键、非派生、非向量、非 Cipher 的合法受控属性与主体属性。 |
| OT047 | 错误 | PBAC 合规事由绑定配置（requirePurpose / allowedPurposes）非法：objectType 或 property 的 allowedPurposes 仅允许合法且不重复的事由编码（^[a-zA-Z][a-zA-Z0-9_-]{1,63}$），声明 allowedPurposes 时禁止显式设置 requirePurpose: false；属性级 requirePurpose 不得声明在主键、vector 属性、全文检索 textFields 或向量 derivedFrom 源属性上。 |
| OT048 | 错误 | 托管 Iceberg 时序或声明式派生时序公式配置非法：timeseries 属性仅允许在 connector、functionRef、dataset 与 formula 中四选一；托管 Iceberg 数据集列名须合法；声明式 formula 须引用同对象或同接口已声明的 timeseries 属性、不得成环，且全部算子与别名引用必须合法。 |
| WS001 | 错误 | Writeback Sink 定义非法：writebackSink 必须具有唯一的 apiName，精确指定 connector 或 webhook 之一，并提供必填目标表或主题及合法操作列表。 |
| WS002 | 错误 | Writeback Sink 引用了未知本体资产：writebackSink 引用的 objectType、connector、webhook 或 columnMapping 属性必须在本体中已声明且类型受支持。 |
| WS003 | 错误 | Writeback Sink 签名密钥或外部对账配置非法：hmacSecretRef 仅支持 rest 连接器且须以 vault:// 或 env:// 开头；reconcile 仅支持 rest、postgres、mysql 或 mssql 连接器，method 须为 GET 或 POST，且 rest 写回对账必须提供以 / 开头的相对 endpoint。 |
| AU006 | 错误 | ObjectSet 集合触发器配置非法：trigger.objectSet 必须引用已存在的 objectType、合法的 mode（ADDED/REMOVED/THRESHOLD），且 THRESHOLD 模式必须提供 thresholdOp 与 thresholdValue。 |
| AU007 | 错误 | 时序阈值触发器配置非法：trigger.timeseries 必须引用已存在对象类型上的 timeseries 属性，并提供合法的 agg 与比较运算符 op。 |
| AU008 | 错误 | 自动化效应配置非法（action / effect.agentTask）：automationType 必须精确声明 action 或 effect.agentTask 之一；agentTask 必须包含非空 prompt、合法的 guardrailMode（READ_ONLY 或 APPROVAL_REQUIRED），若声明 agentType 必须指向已定义的智能体类型。 |
| AU009 | 错误 | 自动化重试策略配置非法：automationType.retryPolicy 的 maxAttempts 须在 1..10，initialBackoffSeconds 须在 1..3600，maxBackoffSeconds 不得小于 initialBackoffSeconds 且不超过 86400，backoffMultiplier 须在 1.0..10.0。 |
| AU010 | 错误 | 多步自动化效应链与防风暴窗口配置非法：automationType.effects[] 不可与顶层 action/effect 混用；每步需具备唯一 id、合法 kind（functionCall/action/notify/agentTask/generateDossier）、合法目标引用及 onError（ABORT/CONTINUE）；generateDossier 步骤须用 recipients 指明 1 至 100 个用户名（不可用模板）；muteWindowSeconds 与 digestWindowSeconds 须为非负整数且 muteScope 须为 OBJECT 或 AUTOMATION。 |
| AU011 | 错误 | 地理围栏触发器配置非法：trigger.geofence 的 objectType 与 zoneObjectType 必须为已声明的物化对象类型，geometryProperty 须为 geopoint 或 geoshape，zoneGeometryProperty 须为 geoshape，transition 须为 ENTER/EXIT/BOTH，bufferMeters 须位于 [0, 100000]，且 zoneWhere（若填写）仅可引用合法非密文属性。 |
| AU012 | 错误 | 自动化合规事由声明（purpose）非法或缺失：automationType 声明的 purpose 须符合合法事由编码格式；若自动化触发器或动作涉及声明了 requirePurpose: true 的对象类型，则必须声明静态 purpose 且须落入该对象类型的 allowedPurposes（若已限定）。 |
| AU013 | 错误 | 定时 ObjectSet 巡检自动化配置非法：trigger.schedule.objectSet 须精确声明 objectType、interfaceType 或 savedObjectSetId（sos_*）之一；executionMode 仅支持 ONCE、FOR_EACH_OBJECT 或 ATOMIC_BATCH（后两者必须声明 objectSet 且 ATOMIC_BATCH 须绑定顶层 action）；maxObjectsPerRun 须位于 1..1000。 |
| AU014 | 错误 | 平台运维事件触发器（platformEvent）配置非法：trigger.platformEvent.kinds 须声明非空无重复的合法事件类别（DATA_HEALTH_VIOLATION、SCHEMA_DRIFT_DETECTED、PIPELINE_FAILED、QUARANTINE_SPIKE、FINOPS_BUDGET_THRESHOLD），minSeverity（若填写）须合法，objectType（若填写）须已声明且 quarantineThreshold 不得为负数。 |
| AG001 | 错误 | 智能体类型基本契约非法：agentType 必须声明 systemPrompt 或 promptVersionRef，permissionMode 仅支持 plan/default/auto_safe，护栏策略与模型参数须在允许范围内。 |
| AG002 | 错误 | 智能体能力白名单引用了未知或未导出资产：agentType.capabilities 引用的本地资产须在当前本体声明；跨本体只读 objectTypes 仅允许引用已导入本体 exports 白名单中的 <alias>.<ObjectType> 或 @<alias>.<InterfaceType>，严禁在 actionTypes 中引用跨本体写动作。 |
| AG003 | 错误 | 智能体动作权限或预算配置非法：授予 agentType 的 actionTypes 必须开启 ai.exposeToAgents=true，且 maxTurns、maxCostCny、maxPromptLeakChars 不可为负数。 |
| AG004 | 警告 | 自动执行智能体护栏降级风险：agentType 启用 permissionMode=auto_safe 时若关闭直注拦截或污染降级审批，可能带来间接提示注入越权风险。 |
| AG005 | 错误 | 智能体知识库、子智能体委派或备用模型链配置非法：agentType.capabilities.knowledgeSources 须声明非空 mediaSet 与合法检索参数，subAgents 须指向已定义智能体且构成无环 DAG（禁止自委派或循环委派），model.fallbacks 不得为空或指向 replay。 |
| AG006 | 错误 | 智能体引用核验策略（citationPolicy）非法：agentType.guardrails.citationPolicy 仅支持 AUDIT_ONLY、STRIP_UNVERIFIED 或 BLOCK_ON_UNVERIFIED。 |
| SK001 | 错误 | 声明式技能类型（skillTypes）契约或绑定非法：skillType 须具有唯一成员名 apiName、非空 description 及至少一条合法 SOP step（或 body），所声明依赖的 actionTypes 与 functionTypes 必须在当前本体已声明且开启 ai.exposeToAgents=true；agentType.capabilities.skills 须引用已声明 skillType 且其依赖能力须落入该智能体的能力白名单子集内。 |
| DP001 | 错误 | 全资产废弃与日落（sunsetAt / replacedBy）契约非法：ObjectType、Property、InterfaceType、LinkType、ActionType 与 FunctionType 的 status 须为 EXPERIMENTAL、ACTIVE 或 DEPRECATED；sunsetAt 必须为合法 RFC 3339 时间戳，且 sunsetAt、deprecatedReason 与 replacedBy 仅可与 status=DEPRECATED 共存；replacedBy 若填写须指向真实存在且未废弃的同类资产且不可自引用。 |
| RV001 | 错误 | Restricted View 规则表达式非法：restrictedView 必须声明至少一条合法 ABAC 谓词表达式，且 combine 仅支持 ALL 或 ANY。 |
| RV002 | 错误 | Restricted View 引用了不支持的属性：restrictedView 表达式只能引用当前对象类型上已声明的持久化标量或数组属性。 |
| RV003 | 错误 | Restricted View 引用了未知主体属性：restrictedView 仅允许引用 actor.id、actor.orgId、actor.email、actor.department、actor.groups、actor.roles 或 actor.attributes.<key>。 |
| RV004 | 错误 | Restricted View 规则无法在平台自有表上执行：数组属性只支持 `属性 CONTAINS 值`、`值 IN 属性`，以及用 == 或 != 与 null、列表或另一个数组属性比较；这里的值也可以是同一行的另一个属性，但类型须与数组元素相同，或同为数值，且不能是时间戳。此外 CONTAINS 和 STARTS_WITH 的右边不能是属性，IN 的两边不能都是属性；相互比较的两个属性必须类型相同，或同为数值，或同为日期与时间戳。VIRTUAL 数据源的类型和 writePolicy 不受此限制。 |
| FD001 | 错误 | 跨本体联邦导出或导入契约非法：ontology.exports 列出的 valueTypes、sharedProperties、interfaceTypes 或 objectTypes 必须在当前本体存在且非自动生成日志类型；ontology.imports 的 alias 与 ontology 须合法唯一、禁止自导入或跨本体导入环，目标本体须在同组织内已发布且版本不低于 minVersion，跨本体引用必须命中上游 exports 白名单。 |
| FD002 | 错误 | 跨本体只读关联配置非法：声明 targetOntology 的跨本体 LinkType 必须指向已导入本体中列入 exports.objectTypes 的对象类型，仅允许只读 foreignKey（外键须位于本本体 from 对象且基数为 ONE，可选声明无冲突的反向 to.apiName 与 ONE/MANY 基数供上游双向只读透视），严禁跨本体 joinTable、viaObjectType、边属性、写策略或动作写编辑。 |
| FD003 | 错误 | 跨本体派生属性或跨本体接口实现契约非法：跨本体 derived 仅允许在物化非虚拟对象上通过单跳（最大跨本体跳数 1）跨本体链接使用 select 或 aggregate 引用上游导出物化对象的持久化非 Cipher、非向量属性（禁止多跳或循环跨本体派生链）；导出接口的 links 目标必须同步列入 ontology.exports 白名单，且下游跨本体接口实现必须完整满足属性与关系契约。 |
| FD004 | 错误 | 跨本体动态联邦（动作/函数）导出或引用非法：ontology.exports.actionTypes 与 functionTypes 须指向本本体已声明资产且其签名引用的对象类型、接口与值类型须同步列入 ontology.exports；消费方仅允许引用已导入本体显式导出的 <alias>.<actionApiName> 与 <alias>.<functionApiName>。 |
| ES001 | 错误 | 受控事件流订阅（eventSubscriptions）配置非法：eventSubscription 须具有唯一成员名 apiName，绑定已声明的物化对象类型与本组织内活跃的 IAM 服务主体 principalId，声明非空无重复的 events（ADDED/MODIFIED/REMOVED 子集），envelope 仅支持 native 或 cloudevents_1_0，filter 仅允许引用非向量、非函数派生、非 Cipher 的已声明属性，且 target 必须精确声明固定 URL webhook、kafka（含有效 kafka 连接器与主题）或 stream（inbound CloudEvents 1.0 SSE/Pull 流）之一。发布时该服务主体须启用，且已由管理员授权给本体。 |
| ES002 | 错误 | 事件流订阅合规事由声明（purpose）非法或缺失：eventSubscription 声明的 purpose 须符合合法事由编码格式；若目标对象类型声明了 requirePurpose: true，则事件订阅必须声明静态 purpose 且须落入该对象类型的 allowedPurposes（若已限定）。 |

规则说明：
- 字段名写错（G005）会直接报错，不会被静默忽略。
- AT003（CEL 布尔表达式校验）依赖 `internal/expr` 通过 `spec.SetExprHooks` 注入的校验器。
- MG001 分两步检查：`ontoctl validate` 和编译时对照新版本本身（引用的对象类型、属性是否存在，字段是否齐全）；`ontoctl diff` 和 OMS 发布时再对照当前激活版本（迁移描述的变化是否真的发生）。
- SCH001 只在 `ontoctl validate --schema` 时出现。

## 与 Spec 的差异

- 结构校验以编译器的字段白名单为准；`schemas/` 下的 JSON Schema 给编辑器补全用，`ontoctl validate --schema` 会用同一批文件做一遍校验（SCH001）。
- `renameObjectType` 迁移（规则 `MG005`）支持零排他锁表原位重命名物化对象类型：新类型自动沿用 `oms.type_registry.storage_table` 物理表、`_edited_props` 人工编辑痕迹与原 `rid`，并通过 `previous_api_names` 实现时态快照与流程挖掘的零重写连续回溯。
- `Property.Column` 是**源表**中的列名；物化表的列名和 DDL 由 `internal/objstore/ddl.go` 生成。

## 对象存储（objstore）与本地开发环境

```bash
make dev-up               # 只启动依赖：PostgreSQL、OpenFGA、RustFS、Temporal（含 UI）、mock-mro；执行迁移并初始化 OpenFGA
make dev-full-up          # 启动依赖、全部服务、三个示例和前端
make ddl-example          # 打印对象表 DDL
make test                 # 单元测试（不依赖数据库）
make test-integration     # 集成测试（需先 dev-up；会删除并重建 obj schema）
make dev-down
```

| 服务 | 本地地址 |
|---|---|
| PostgreSQL | `localhost:5432`（onto/onto，库 `ontology`） |
| OpenFGA HTTP | `localhost:8090` |
| Temporal gRPC / UI | `localhost:7233` / `localhost:8233` |
| RustFS（S3 / 控制台） | `localhost:9000` / `localhost:9001` |
| mock MRO（MockServer） | `localhost:1080` |

`make test-integration` 会自动找出所有带集成测试的包。缺少下面的设置时，对应的测试会跳过；CI 全部设置，有测试被跳过就算失败：

| 环境变量 | 需要它的测试 |
|---|---|
| `ONTO_TEST_REDIS_ADDR` | Redis 限流 |
| `ONTO_TEST_MYSQL_DSN` | MySQL 数据源、写回目标和虚拟表，格式如 `root:onto@tcp(localhost:3306)/onto` |
| `ONTO_TEST_DOCKER_IMAGE` | 在真实容器里运行函数，镜像用 `docker build -f runtimes/go/Dockerfile -t ontology-runtime-go:test .` 构建 |

`internal/objstore` 的组成：
- `ddl.go`：`GenerateDDL` 和 `PlanDDL(old, new)` 生成可重复执行的建表、加列、外键索引和多对多链接表语句。没有声明 `castProperty` 迁移的列类型变化会报错。向量属性不写入 PostgreSQL。
- `codec.go`：按属性类型校验并转换值。decimal 和 date 用 text 传输；JSON 类型以 `::text::jsonb` 写入，读出后解析；timestamp 统一转成 UTC。
- `store.go`：
  - 读：`Get`、`GetMany`、`Find`（eq/in 条件，按主键分页）、`Links`（外键和多对多双向遍历）。
  - 写：`ApplyEdits(tx, edits)`。
    - CREATE 遇到主键冲突返回 `ErrAlreadyExists`。
    - MODIFY 和 DELETE 带乐观锁，版本不一致返回 `ErrStale`，对象不存在返回 `ErrNotFound`。
    - LINK 和 UNLINK：外键链接改写持有外键的那一侧对象；多对多链接 upsert 或软删除链接表中的行。
    - 同一批次多次修改同一对象时，版本号自动接续。
    - 出错返回 `*EditError`，带出错编辑的序号，事务由调用方回滚。
- 物化列名是属性 apiName 的 snake_case，`spec.Property.Column` 仍然表示**源表**列名。
- `Find` 只支持 eq/in，完整的过滤语法用 `Search`。已删除对象的主键能否再次 CREATE 由 `pkReuse` 决定，默认允许。

## 动作规则、CEL 表达式与版本对比

```bash
go mod tidy && make fmt
make test                 # 包含 spec 与 expr 的单元测试
./bin/ontoctl validate examples/ontology
./bin/ontoctl export examples/ontology > /tmp/v1.json
# 改动 examples/ontology 后，和上一版对比，破坏性变更缺迁移时退出码为 1：
./bin/ontoctl diff examples/ontology --against /tmp/v1.json --format markdown
```

组成：
- **`internal/spec/action.go`**：Action 类型、参数、规则、副作用、webhook、迁移的模型定义。`CompiledOntology` 带 `ActionTypes` / `Webhooks` / `Migrations`。
- **`internal/spec/compile_action.go`**：AT 和 WH 开头的规则。参数支持 `objectRef<T>`、`objectRefList<T>` 和标量；规则支持 createObject / modifyObject / deleteObject / addLink / updateLink / removeLink；副作用限制至多一个 WRITEBACK webhook。
- **`internal/expr`**：基于 cel-go 的表达式环境。`submissionCriteria` 必须编译为 bool，模板里的每个 `{{...}}` 都会校验。objectRef 参数作为动态 map，支持 `now()`、`uuid()` 和成员运算符 `in`。通过 `bridge.go` 的 init 注入到 spec，避免循环依赖——`spec` 不反向依赖 `expr`。`decimal` 参数和属性按十进制精确比较与计算（`decimal.go`），只有表达式里直接写的数字受 15 位有效数字限制。
- **`internal/spec/diff.go`**：`Diff(old, new)` 列出增删改，并标记破坏性变更；`MigrationCoverage` 找出缺少迁移声明的破坏性变更（对应 PUB002）。收紧 enum、删属性、改主键、改类型都算破坏性；加可选属性、加类型、加 Action 不算。
- **`ontoctl diff --against <json> | --against-server <OMS 地址> [--format text|json|markdown] [--allow-constraint-tightening]`**：有 PUB002（破坏性变更缺迁移）或 MG001（迁移有误）时退出码为 1，可直接用于 CI。

与 Spec 的差异：
- Action 参数必须写成 `{ type: ... }` 的映射，不支持 `name: string` 简写。
- webhook 定义本身只检查括号是否配对（WH001）。被动作引用时，还会检查其中的关系路径（AT011），但不检查参数名是否存在。

## 本体元数据服务（OMS）：发布状态机与元数据 API

```bash
go mod tidy && make fmt
make test                 # 含 omsclient 缓存单测
make dev-up               # PG + 迁移
make test-integration     # 含 oms 发布状态机集成测试
make run-oms              # 本地启动 OMS（读 ONTO_DB_DSN）
```

发布（ontoctl 把源文件 POST 给 OMS，服务端重新编译校验）：
```bash
curl -s -X POST localhost:8080/api/v1/ontologies/mro/versions \
  -H 'X-Actor: me@acme' -H 'X-Actor-Groups: sys_admin' \
  -d "{\"gitCommit\":\"$(git rev-parse HEAD)\",\"files\":[{\"path\":\"ontology.yaml\",\"content\":\"...\"}]}"
```

组成：
- **`internal/oms/store.go`**：版本、类型注册（RID）、按 checksum 查重、激活等持久化操作。发布时用 `SELECT ... FOR UPDATE` 锁住 ontology 行来串行化。
- **`internal/oms/service.go`**：发布状态机（Spec §5.3）——编译校验 → checksum 查重（幂等）→ 锁 + diff + 迁移检查（PUB002）→ 分配版本和 RID + 写 PENDING → 提交 → 在独立事务里应用 DDL → 激活并发 NOTIFY。破坏性变更缺迁移返回 409 PUB002；对象表或关系表已经存在时，补上缺少的列；已有同名但类型不同的列时，版本标为 FAILED 并返回 409 `COLUMN_TYPE_CONFLICT`。其他 DDL 失败把版本标为 FAILED 并返回 PUB003。回滚（activate 旧版本）前会检查 DDL 是否兼容，不兼容则拒绝。服务端始终重新编译，不信任客户端产物。
- **`internal/oms/handler.go`**：REST API——发布、版本列表/详情、激活、compiled（带 ETag 和 If-None-Match）、对象类型、Action 类型（附参数 JSON Schema），以及分支、版本对比、软件包、密钥、出站白名单、函数运行时、编码规则、血缘、健康、管道、写回和自动化的接口。完整列表见 `api/openapi/oms.yaml`。
- **`internal/oms/listener.go`**：LISTEN/NOTIFY 监听 `oms_version` 通道，断线重连。
- **`internal/omsclient`**：读侧客户端，其他服务用它从 OMS 读取编译后的本体。`Active()` 每次读取当前激活的版本，`Get(version)` 使用 LRU 缓存（默认 3 个版本）。
- **`cmd/oms`**：HTTP 服务入口，优雅关停。
- **`internal/platform/apperr`、`httpx`**：统一错误类型（带 code 和 HTTP status）和 JSON 读写辅助。

RID 规则：同一 `(ontology, kind, apiName)` 跨版本复用同一个 RID；集成测试验证了加属性后 RID 不变。

与 Spec 的差异：
- `dropProperty` 迁移只做软删除，保留物理列。

### 过滤和排序的索引

主键、外键和唯一属性自动有索引，其他常用的过滤和排序字段在对象类型里用 `indexes` 声明：

```yaml
objectType:
  apiName: WorkOrder
  # ...
  indexes:
    - fields:
        - { field: status }                      # 先写用“等于”过滤的字段
        - { field: priority, direction: desc }   # 再写排序字段，方向与查询一致
```

- **用法**：索引按“等于条件的字段在前、排序字段在后”匹配查询，上例适合“按状态过滤、按优先级从高到低排序”，翻到多深都一样快。排序方向相反的查询用不上它，需要另外声明一个。索引会拖慢写入并占磁盘，只给常用的查询声明。
- **带权限的聚合**：权限来自父对象时（例如工程师能看本基地飞机的工单），把指向父对象的外键放第一个，后面跟分组和统计用到的字段，例如 `tailNumber, status, priority`。聚合只读索引，不读表。
- **限制**：严格行级隔离开启时（Helm 默认），PostgreSQL 不用索引比较 `decimal` 值，所以按 `decimal` 排序翻得越深越慢，结果不受影响。
- **校验**：规则 OT031、OT032。`VIRTUAL` 类型不能声明，请在源库里建索引。
- **创建**：发布只登记，激活后由 OMS 在后台用 `CREATE INDEX CONCURRENTLY` 逐个创建，不阻塞读写，多个副本中只有一个在做。创建期间如果有发布或迁移要改这张表，它会让路，之后自动重来。长事务（例如首次全量同步）会让创建一直等到它结束。
- **改动与删除**：改了定义就先建新索引，就绪后再删旧的；不再被任何组织的激活版本声明的索引自动删除。
- **失败**：清掉没建完的索引，30 秒后重试，间隔逐次加倍，最长 1 小时。OMS 中途退出后，重启或其他副本会重建。
- **查看**：`ontoctl indexes mro` 或 `GET /api/v1/ontologies/{ont}/indexes`，显示状态、进度和失败原因（原因只给本体管理员看）；有失败的索引时命令退出码为 1。`ontoctl indexes mro --retry <索引名>` 立即重试。`ontoctl ddl` 会打印建索引语句。

## 动作服务（action-service）：执行、幂等与乐观锁

```bash
go mod tidy && make fmt
make test                          # 含 internal/action 引擎单测（不依赖数据库）
make dev-up && make test-integration   # 含真实 PG 的提交、审计、并发幂等测试
make run-oms                       # 终端 1：:8080
make publish-example && make run-indexer   # 先把 examples/ontology/seed.sql 导入开发库
ONTO_FUNCTION_RUNTIMES=mro_fn=http://localhost:9101 make run-action   # 终端 2：:8081（开发模式，授权放行）
./bin/mro-functions                # 终端 3：:9101，groundAircraft 的函数在这里
curl -s -X POST localhost:8081/api/v1/ontologies/mro/actions/groundAircraft/apply \
  -H 'X-Actor: alice' -H 'Idempotency-Key: k1' \
  -d '{"parameters":{"aircraft":"9V-SKA","reason":"bird strike"}}'
```

执行流程（`internal/action/engine.go`，对应 Spec §7.3）：
1. 解析 ontology 版本和动作类型
2. 幂等检查：同一个 key、相同参数时直接返回原结果，定时动作返回第一次预约的动作；参数或 `scheduledAt` 不同返回 409 `IDEMPOTENCY_KEY_REUSED`
3. 参数解析：一次收集全部问题（未知参数、缺必填、类型或约束不符），填默认值
4. 加载引用对象：不存在和无权查看都返回 `OBJECT_NOT_FOUND`，避免泄露对象是否存在
5. 动作权限：按调用者检查；Agent 按它代表的用户检查（Agent 能否使用该本体由令牌决定，见“认证”一节）；授权服务不可用时返回 503，失败关闭
6. 逐条执行前置条件（CEL），返回每条的结果
7. 仅校验模式到这里结束，不写任何数据
8. 内置规则展开为编辑，或调用已登记的函数运行时（函数只能通过受权限约束的只读视图读数据，上限 10 万个对象）；函数修改已有对象时必须带它读到的版本号，否则返回 422
9. 编辑后校验：属性存在、类型和约束、必填属性，单次最多编辑 1 万个对象
10. 动作声明了 `approval` 且命中条件时，生成审批单并返回 202 `PENDING_APPROVAL`，全部阶段通过后再提交
11. 一个事务内写入：`action_run` + 对象编辑（带乐观锁）+ `object_edit`（含编辑前快照）+ outbox 事件 + 待执行的副作用记录
12. 版本冲突时从第 4 步重读重试一次，仍冲突返回 409 `STALE_OBJECT`；并发请求用同一个 key 时，靠数据库唯一索引保证只提交一次，其余请求返回赢家的结果

接口（`handler.go`）：`/validate`、`/apply`、`/applyBatch`（每条独立事务，最多 100 条）、`GET /actionRuns`、`GET /actionRuns/{rid}`（含副作用状态）、`GET /actionRuns/{rid}/edits`、`/approvals`、`/scenarios`。完整列表见 `api/openapi/action.yaml`。

## 写回、补偿与副作用（Temporal 工作流）

```bash
go mod tidy && make fmt
make test                 # 含 webhook 执行器、工作流（Temporal 测试环境）和引擎单测
make dev-up               # 含 Temporal（:7233，UI :8233）和 mock-mro
make run-oms && make run-action   # action-service --role=all：HTTP + Temporal worker
```

带写回的动作（例如 `assignWorkOrder`）的流程：
1. 引擎完成校验、生成编辑，并用当时的对象数据渲染好所有 webhook 和通知（URL、body、补偿调用）。
2. 把执行记录存为 `WRITEBACK_PENDING`，执行计划写进 `action_run.plan`。此时对象还没有修改。
3. 启动工作流 `action-run:<rid>`，最多同步等待 `ONTO_ACTION_SYNC_WAIT`（默认 10s）；超时返回 `WRITEBACK_PENDING`，之后可通过 `GET /actionRuns/{rid}` 查结果。
4. 工作流按顺序执行：
   - 先调外部系统写回。按 webhook 的 retry 配置重试（429、5xx、网络错误会重试，其他 4xx 不重试）。最终失败时执行记录为 `FAILED`，接口返回 424 `WRITEBACK_FAILED`，ontology 不变。
   - 写回成功后提交编辑。提交是幂等的，基础设施错误会重试；业务冲突（版本冲突、对象已存在等）不重试，直接进入补偿。
   - 提交失败时调用补偿接口，执行记录为 `COMPENSATED`，接口返回 409 和原始错误码。没有定义补偿接口或补偿失败时，标记为 `WRITEBACK_INCONSISTENT` 并打错误日志，需要人工处理。
   - 提交成功后启动副作用工作流 `side-effects:<rid>`。它独立于主工作流运行，单个副作用失败只记录，不回滚编辑。
5. 不带写回的动作仍然同步提交，提交后再启动副作用工作流。

每次调用外部系统都会写入 `side_effect_run`，包括请求、响应（截断到 8 KB）、尝试次数和状态。请求头带稳定的 `Idempotency-Key: <rid>:<name>:<mode>`，已成功的副作用重试时不会再发。

Webhook 执行器（`internal/webhook`）：
- 出站默认拒绝。Webhook（含 OAuth2 取令牌）、写回、REST 连接器和模型调用只能访问两类主机：运维配置的 `ONTO_WEBHOOK_ALLOWED_HOSTS`（支持 `*.internal` 后缀通配和 `host:port`）、`ONTO_SOURCE_<连接器>_URL`（只对默认组织放行）、模型服务地址，以及控制台“出站域名白名单”里的主机。
- 虚拟表和 PostgreSQL 时序的数据库连接遵守同一规则：`ONTO_SOURCE_<连接器>_DSN`（query-service 也要配置）由运维指定，直接放行；本体 `dsnRef` 指向的主机必须在出站白名单里，且不能是平台数据库。没有可用地址时返回 503 `VIRTUAL_CONNECTOR_UNAVAILABLE`，不会改读平台数据库。
- 流水线读取外部数据源（`postgres`、`mysql`、`rest`、`s3_parquet` 连接器）遵守同一规则。连接由 `pipeline-runner` 建立，它在每次连接前（包括重定向）用 `ONTO_PIPELINE_RUNNER_TOKEN` 询问 OMS，先问主机名，再问解析到的 IP；被拒绝时返回 403 `EGRESS_DENIED`，OMS 没有答复时不连接。
  - 默认组织由运维配置的 `ONTO_SOURCE_<连接器>_DSN`、`_URL`、`_ENDPOINT` 和 `ONTO_S3_ENDPOINT` 直接放行；`_URL` 重定向到的其他主机仍要检查。
  - 需要检查的数据库地址只支持常用参数，不支持 `hostaddr`、`service`、`passfile`、Unix 套接字，以及 MySQL 的 `ssl_mode=verify_identity`；不支持时返回 400 `CONNECTOR_ADDRESS_INVALID`。
- 流水线的“PostgreSQL 只读表”（`PG_TABLE`）来源读取平台自己的数据库，只接受三个 schema：`obj` 里的表只返回本组织的行；`staging` 和 `public` 里的表不区分组织，只有默认组织能用，其他组织返回 403 `PIPELINE_TABLE_NOT_PERMITTED`，请改用自己的连接器。
- **多组织（实验性）**：`ONTO_SOURCE_<连接器>_DSN` 和 `_URL` 只给默认组织用。其他组织的虚拟表、时序（含时序触发器和自动化试运行）与回写，和索引器一样只用自己的地址：
  - 连接器的 `dsnRef` 写成 `vault://<名称>`，组织把地址存进自己的密钥，并把主机加进自己的出站白名单。REST 和 HTTP 时序连接器的密钥值为 `http(s)://<主机>[/<路径>]`。
  - REST 和 HTTP 时序连接器没有写 `dsnRef` 时使用本体里的 `baseUrl`，主机同样要在该组织的白名单或 `ONTO_WEBHOOK_ALLOWED_HOSTS` 里。共享本体可以两者都写：默认组织用 `baseUrl`，其他组织用自己的密钥。
  - 这两类连接器和流水线里的 `s3_parquet` 连接器，`authSecretRef` 也只能指向自己的密钥，`env://` 和外部 Vault 不可用，不满足时不发请求。
  - 流水线里的 `s3_parquet` 连接器要写明 `bucket`；部署的 `ONTO_S3_BUCKET` 只给默认组织用。
  - 缺少配置时，查询返回 503 并说明缺什么；回写目标暂停，原因显示在控制台。
- 建立连接时再检查实际解析到的 IP：云元数据和链路本地地址始终拒绝；内网地址只对明确列出的主机放行，控制台打开“拦截私网”后一律拒绝。经 `HTTPS_PROXY` 出站时由代理解析域名，只检查主机名。Webhook 还拒绝重定向，防止 SSRF。
- 认证方式：bearer、basic、oauth2_client_credentials（token 会缓存）、hmac_sha256。`secretRef` 支持 `env://NAME` 和 `vault://<名称>`，见“Vault 密钥”。
- 非默认组织的 `secretRef` 只能是自己密钥里的 `vault://<名称>`，适用于动作的写回与副作用、场景提交、函数声明的 webhook 和 webhook 类回写目标。`env://` 和外部 Vault 属于部署方，引用它们时不发请求，错误里写明是哪个引用。共享本体请用 `vault://<名称>`，由每个组织各存一份。
- 审计记录里只保存密钥引用，不保存密钥本身。

部署：`--role=api`（只跑 HTTP，负责启动工作流）、`--role=worker`（只跑 Temporal worker）、`--role=all`（本地开发用）。

没有设置 `ONTO_NOTIFY_URL` 时通知只写日志，见“通知”。中途停住的执行由清扫任务处理，见“卡住执行清扫”。

## ontoctl publish：打通发布流程

```bash
make run-oms                      # 终端 1：OMS :8080
make publish-example              # 终端 2：发布 examples/ontology
./bin/ontoctl publish examples/ontology --oms http://localhost:8080 --dry-run   # 只看变更，不建版本
```

流程：
1. 本地先编译校验（与 `ontoctl validate` 相同）。有错误直接退出，不发请求；`--skip-local-validation` 可跳过本地这一步，服务端仍会再校验。
2. 收集目录下所有 `*.yaml` / `*.yml`，路径一律为相对路径、`/` 分隔、排序后发送（总大小上限 8 MB）。
3. `POST {oms}/api/v1/ontologies/{apiName}/versions`，OMS 重新编译、diff、检查迁移、建表、激活。
4. 输出结果：
   - 新版本：`published mro version 3 (ACTIVE)`，并列出变更；新声明的索引在后台创建，用 `ontoctl indexes` 查看
   - 内容没变：`unchanged: mro version 2 already has this content`
   - `--dry-run`：只列出会发生的变更
   - 被拒绝（校验失败、MG001 迁移有误、PUB002 缺迁移、PUB003 建表失败、`COLUMN_TYPE_CONFLICT` 列类型冲突、`MIGRATION_CONFIRMATION_REQUIRED`、`MIGRATION_CHANGED`）：打印错误码和明细，退出码 1

参数与环境变量：

| 参数 | 环境变量 | 说明 |
|---|---|---|
| `--oms` | `ONTO_OMS_URL` | OMS 地址，必填 |
| `--git-commit` | `GITHUB_SHA` | 记录到版本上的提交号；`--dry-run` 时可省略 |
| — | `ONTO_API_TOKEN` / `ONTO_TOKEN` | 作为 `Authorization: Bearer` 发送；都没设置时用 `ontoctl login` 的令牌 |
| `--actor` | `ONTO_ACTOR` | 开发环境 OMS 用 `X-Actor` 识别发布者；发布还需要 `ONTO_ACTOR_GROUPS=sys_admin` |
| `--allow-constraint-tightening` | — | 不因收紧约束而拒绝 |
| `--confirm-drop-all-edits` | — | 确认对列出的对象类型执行 `dropAllEdits` 迁移 |
| `--skip-local-validation` | — | 跳过本地校验，服务端仍会校验 |
| `--format text\|json` | — | json 便于 CI 解析 |
| `--timeout` | — | 默认 2 分钟（发布要执行 DDL） |

CI 示例（GitHub Actions）：

```yaml
- run: ./bin/ontoctl validate ontology --strict
- run: ./bin/ontoctl publish ontology --oms $OMS_URL --dry-run      # PR 上只看变更
  env:
    ONTO_TOKEN: ${{ secrets.ONTO_TOKEN }}
- if: github.ref == 'refs/heads/main'
  run: ./bin/ontoctl publish ontology --oms $OMS_URL                # 合并后真正发布；GITHUB_SHA 自动带上
  env:
    ONTO_TOKEN: ${{ secrets.ONTO_TOKEN }}
```

令牌的身份必须属于 `ONTO_OMS_OWNER_GROUPS`，`--dry-run` 也一样。

## 其他服务与命令

| 服务 | 默认端口 | 作用 |
|---|---|---|
| `iam-service` | 8087 | 用户、组织、角色、登录与令牌（OIDC 提供方），见 [docs/iam-architecture.md](docs/iam-architecture.md) |
| `agent-service` | 8086 | 智能体会话、工具调用与审批、AI 函数、工作流、提示词和评测 |
| `workbench-service` | 8085 | 智能体工作台的文件处理：财务工作簿、问卷解析与导出 |

`onto-agent` 是智能体的命令行客户端，`-p "<问题>"` 执行一次后退出，不带 `-p` 进入交互界面。

| 命令 | 作用 |
|---|---|
| `ontoctl eval run` | 运行 `evals/` 里的评测集，通过率不足时退出码为 1 |
| `ontoctl package export / inspect / import` | 把本体打包成 `.ontopkg.tar.gz`，校验后安装到另一个环境 |
| `ontoctl runtime register / list / delete` | 在 OMS 上登记函数运行时 |
| `ontoctl secret` | 管理内置密钥（`vault://`）和出站白名单 |

## CI（GitHub Actions）

`.github/workflows/ci.yml` 在 push 到 main 和每个 PR 上运行四个 job，发布版本时也先运行它们：
- **unit**：gofmt、构建、`go vet`（含 integration tag）、`go test -race`；校验三个示例本体并上传 SARIF；检查 TypeScript、Python、Java、Go SDK，OpenAPI 文档和函数运行时；示例前端和控制台的类型检查、测试与构建。覆盖率作为 artifact 上传。
- **deploy**（unit 通过后）：Helm lint；构建全部镜像和离线安装包，在没有外网的 k3s 里照[离线安装](docs/offline-installation.md)装一遍。不发布。
- **restore**（unit 通过后）：毁掉一个平台的数据库和附件，再从备份恢复。
- **integration**（unit 通过后）：启动 PostgreSQL 19 + PostGIS + pgvector、Redis 和 OpenFGA，执行全部迁移后跑带 `integration` 标签的测试，包括三个示例的端到端用例，以及从上一个正式版本升级到当前版本的 `TestUpgrade`。各包共用一个数据库，所以用 `-p 1` 串行执行。

Temporal 工作流的单元测试用 SDK 自带的测试环境；端到端测试会启动 Temporal 开发服务器。

## 认证（OIDC JWT）与属性脱敏

所有 API 服务都通过 `internal/auth` 认证调用方，只依赖 Go 标准库：

- 通过 `{issuer}/.well-known/openid-configuration` 找到 JWKS。签名密钥会缓存，遇到未知的 `kid` 时自动重新拉取，以支持密钥轮换。
- 只接受 RS256/384/512 和 ES256/384；`none` 和 HMAC 一律拒绝。校验 `iss`、`aud`、`exp`（必填）和 `nbf`，允许 60 秒时钟偏差。
- issuer 和公钥地址必须是 https，本机地址除外；开发环境可以设置 `ONTO_OIDC_ALLOW_HTTP=true` 放开。唯一的例外：`ONTO_OIDC_JWKS_URL` 与 `ONTO_IAM_URL` 主机和端口相同时可以是 http，用于集群内直接访问内置 IAM（Helm 就是这样配置的）。这条连接本来就用于核验个人令牌和吊销记录，请只在可信的集群网络里这样部署。
- 身份映射：`sub` 是用户；带 RFC 8693 `act.sub` 的委托 token 视为 AI 代理，代表 `sub` 对应的用户执行，只能用于 `allowed_ontologies` claim 列出的本体（没有这个 claim 就都不能用，使用外部身份提供方时要配置它）；`actor_kind=SERVICE` 视为服务账号。用户组从 `groups` claim 读取，可配置。

| 环境变量 | 用于 | 说明 |
|---|---|---|
| `ONTO_OIDC_ISSUER` / `ONTO_OIDC_AUDIENCE` | 所有 API 服务 | 生产环境必填；audience 可以用逗号分隔多个 |
| `ONTO_OIDC_JWKS_URL` | 所有 API 服务 | 直接指定 JWKS 地址，不经过发现文档 |
| `ONTO_OIDC_REQUIRE_ORG` | 所有 API 服务 | 令牌必须带组织；设置了 `ONTO_IAM_URL` 时默认开启 |
| `ONTO_IAM_URL` / `ONTO_IAM_SERVICE_TOKEN` | 所有 API 服务 | 接入内置 IAM：令牌吊销、实时密级、个人令牌和 scope；设了前者就必须设后者 |
| `ONTO_OIDC_GROUPS_CLAIM` / `ONTO_OIDC_KIND_CLAIM` | 所有 API 服务 | 默认 `groups` / `actor_kind` |
| `ONTO_AUTH_DEV_HEADERS=true` | 所有 API 服务 | 开发模式：信任 `X-Actor` 等请求头，`make run-oms` / `run-action` 已默认开启 |
| `ONTO_OMS_OWNER_GROUPS` | OMS | 本体管理员组：发布和激活版本，管理项目、管道、写回、健康告警和凭据，并可查看隔离行与死信；为空时只有 `sys_admin`、`platform_admin` |
| `ONTO_IAM_TRUSTED_PROXIES` | IAM | 可信反向代理的地址或 CIDR，逗号分隔。只采信这些代理写入的 `X-Forwarded-For`；默认为空，审计日志记录直接连接方的地址 |
| `ONTO_OMS_TOKEN` / `ONTO_OMS_ACTOR` | 读取 OMS 的服务 | 读取元数据时用的服务 token，或开发模式下的身份 |

OMS 的所有 `/api/v1` 接口都要求登录，未登录返回 401；发布和激活版本还要求属于 owner 组，否则返回 403。

**属性脱敏**（`internal/authz/redact.go`）：`ParseClearances("grp-finance=CONFIDENTIAL,...")` 把用户组映射到可读的最高敏感级别，所有已登录用户默认都能读 INTERNAL；`Redact` 把超过该级别的属性置为 null，并返回被隐藏的属性名列表（对外以 `__redacted` 字段返回）。查询服务的返回结果和动作函数读到的对象都会脱敏。接入内置 IAM 时，用户的密级以 IAM 为准。

从旧版本升级前先看[升级说明](docs/upgrading.md)。

**升级注意：** 在部署时设置 `ONTO_OIDC_*` 或 `ONTO_AUTH_DEV_HEADERS=true` 之前，所有 API 服务都会拒绝启动。这是有意的：不允许在没有认证配置的情况下误上线。

## 数据同步管道（Indexer）

```bash
make dev-up                 # 迁移 000003 新建 indexer.sync_state
make run-oms                # 终端 1
make publish-example        # 发布示例模型（建出 obj.* 表）
make run-indexer            # 同步一轮，输出 JSON 统计
./bin/indexer               # 常驻：每 30 秒同步一次
```

把源系统表里的数据合并进对象表（`obj.*`），每种对象类型按配置的冲突策略合并：

| 策略 | 合并规则 |
|---|---|
| `APPLY_USER_EDITS`（默认） | 用户改过的属性一直保留用户的值，源数据只更新其余属性 |
| `MOST_RECENT_VALUE` | 逐个属性比较：源数据行比该属性最后一次编辑新时用源数据的值，该属性不再算“已编辑”；否则同上 |

两种策略共同的规则：
- 用户通过 Action 删除的对象不会因为源数据还在而复活；源系统删除的对象软删除，源数据行重新出现时恢复。
- 只由 Action 创建、源系统里没有的对象，不会被同步删除。
- 值没有变化时不写库，版本号不变；值变了版本号 +1，正在执行的 Action 会因乐观锁冲突而重读。

同步方式：
- **增量**：对象类型配了 `timestampColumn` 时，按 (时间戳, 主键) 游标分页读取变化的行。一批的数据全部提交后游标才前移，进程中途崩溃也不会丢数据；这一批会重读一遍，已写入的行不会产生新版本或重复事件。
- **并发写入**：每批默认分成 4 个事务同时写，同一对象的行总在同一个事务里；连续多批读不完时自动加到 8 个，追上后恢复；一批不到 200 行时只用 1 个事务。用 `ONTO_INDEXER_WRITE_CONCURRENCY` 和 `ONTO_INDEXER_MAX_WRITE_CONCURRENCY` 调整，实际并发不会超过对象库连接池的大小。设为 1 时，数据和游标在同一个事务里提交。Debezium 和 WAL 实时同步不分事务。
- **全量快照**：没有时间戳列的类型每轮都做全量；有时间戳列的类型每 `ONTO_INDEXER_FULL_INTERVAL`（默认 1 小时）做一次，用来发现源系统里被硬删除的行。快照每 5,000 行（`ONTO_INDEXER_FULL_BATCH_SIZE`）提交一次，中断后接着上次的位置读；全部读完后，才在最后一个事务里标记被删除的对象。
- **按文件增量**：S3 Parquet 和 SFTP 数据源可以设置 `syncMode: incremental_files`，每轮只读取新增或变化的文件，逐个文件提交。首次同步是全量快照，之后每 `ONTO_INDEXER_FULL_INTERVAL` 做一次；从文件里消失的行和被移走的文件，要到下一次全量快照才会删除对应的对象。
  - 设置 `fullReconcileEveryRuns: N` 后，该数据源每 N 轮做一次全量快照，不再按时间间隔；不设置或设为 0 时仍按时间间隔。N 越大，已删除的行保留得越久。
  - 一个文件的数据全部提交后才记为已读，中断后会重读这个文件，不会跳过。`columnMapping` 或属性变化后，所有文件会重读一遍。
  - 同一对象出现在多个文件里时，时间戳较新的行有效；没有 `timestampColumn` 时，SFTP 按文件修改时间，S3 以最后读取的文件为准。
  - 全量快照会把全部文件的数据读入内存，请按数据量配置 `indexer` 的内存。
- **防误删保护**：全量快照要删除超过一半的对象（至少 10 个时才检查）会被拒绝，避免源查询出错时清空数据；确认源数据没问题后用 `--force` 执行。
- **多对多关系**：每轮全量同步关联表。用户通过 Action 建立或解除的关系不会被源数据覆盖。`joinTable.columnMapping` 列出的边属性一起同步，Action 改过的边属性保留修改值；没有列出的边属性不同步。每对链接在关联表里应只有一行。
- **Debezium**：Kafka 连接器读取 Debezium 的 JSON 变更事件（新增、更新、删除、快照读取），走同一套合并逻辑。位点与数据在同一事务提交，只越过已读到的记录，或代理确认为空的区间；未结束的事务要等它提交后才读。

配置：`ONTO_DB_DSN`（对象库）、`ONTO_SOURCE_<CONNECTOR>_DSN`（每个 connector 一个源库，如 `ONTO_SOURCE_MRO_DB_DSN`）、`ONTO_ONTOLOGIES`（逗号分隔；不设时为 `ONTO_ONTOLOGY`，默认 `mro`）、`ONTO_OMS_URL` / `ONTO_OMS_TOKEN`、`ONTO_INDEXER_INTERVAL`（默认 30s）、`ONTO_INDEXER_FULL_INTERVAL`（默认 1h）、`ONTO_INDEXER_WRITE_CONCURRENCY`（默认 4）、`ONTO_INDEXER_MAX_WRITE_CONCURRENCY`（默认是前者的两倍）、`ONTO_LEASE_TTL`（默认 30s，见下文）。

**多副本**（fga-sync 相同）：可以运行任意多个副本，每个组织的每个本体同一时刻只由一个副本处理，其余等待接管。多个副本用于容灾，不会加快同步。
- **正常停止**：立即释放，其他副本几秒内接管。
- **崩溃或失联**：`ONTO_LEASE_TTL` 到期后接管。它没写完的事务先回滚；整台机器断开时，PostgreSQL 约半分钟后发现并回滚。
- **旧副本恢复后**：每次写入前都要确认自己没有被接替，已被接替的写不进去，所以不会重复写，也不会用旧数据覆盖新数据。
- **`--once`**：等正在工作的副本做完这一轮，插队执行，之后由副本继续。全量同步进行中时要等它结束。
- **全量同步中途接管**：已做的部分回滚，接管的副本从头开始。
- **监控**：指标 `onto_work_lease_held` 在工作的副本上为 1。某个本体在所有副本上都是 0，说明没有副本在处理。

**多组织（实验性）**：索引器为每个启用的组织同步它自有或共享的本体，新增或停用组织约 30 秒内生效。
- 默认组织使用部署配置的 `ONTO_SOURCE_<CONNECTOR>_DSN`。其他组织只用自己的地址：连接器的 `dsnRef` 写成 `vault://<名称>`，组织把地址存进自己的密钥（控制台或 `ontoctl secret`），并把主机加进自己的出站白名单。`env://` 和外部 Vault 属于部署方，不用于其他组织。
- 地址格式：PostgreSQL、MySQL 和 Kafka 与 `ONTO_SOURCE_<CONNECTOR>_DSN` 相同；S3 为 `https://<访问密钥>:<私有密钥>@<主机>/<桶>?region=<区域>`，特殊字符要做 URL 编码，桶和区域可省略，此时用连接器里的值。
- 没有配置地址的类型跳过，原因显示在运行状态里。更换密钥或白名单后，下一轮生效。
- `tenantScope: SHARED` 的类型所有组织都能看到，只由拥有该本体的组织同步。
- 索引器需要 `ONTO_SECRETS_MASTER_KEY`，`ONTO_OMS_TOKEN` 的身份必须是 `default` 组织的平台管理员。
- `--org <组织>` 只处理一个组织。`--force` 只对默认组织或 `--org` 指定的组织生效。

限制：
- 源可以是 PostgreSQL、MySQL、S3 上的 Parquet 文件和 Kafka（Debezium）。
- 派生向量不从源读取，在写入检索索引时由向量服务生成。
- 同步不检查必填属性：源数据缺必填值时照样写入。

## 对象查询服务（query-service）

```bash
make run-oms && make publish-example && make run-indexer   # 先有数据
make run-query                                              # :8082
curl -s -X POST localhost:8082/api/v1/ontologies/mro/objects/WorkOrder/search \
  -H 'X-Actor: alice' -d '{
    "where": {"and": [
      {"eq": {"field": "status", "value": "OPEN"}},
      {"link": {"path": "aircraft", "where": {"eq": {"field": "baseAirport", "value": "SIN"}}}}
    ]},
    "orderBy": [{"field": "priority", "direction": "desc"}],
    "pageSize": 20}'
```

| 接口 | 说明 |
|---|---|
| `GET /objects/{type}/{pk}` | 单个对象 |
| `GET /objects/{type}/{pk}/links/{link}` | 沿关系导航（外键双向、多对多） |
| `POST /objects/{type}/search` | 过滤 + 排序 + 分页 |
| `POST /objects/{type}/aggregate` | 分组聚合：`count`、`sum`、`avg`、`min`、`max` |
| `POST /objects/{type}/search/text`、`/search/semantic`、`/search/hybrid` | 全文、语义、混合检索 |
| `GET /objects/{type}/{pk}/history`、`/timeseries/{prop}/points` | 历史版本、时序点 |
| `POST /objects/context` | 按 token 预算打包对象及其关联对象 |
| `/interfaces`、`/objectSets`、`/attachments`、`/media-sets`、`/functions/{function}/execute` | 接口、对象集、附件、文档集、只读函数 |

均位于 `/api/v1/ontologies/{ont}` 之下；`?ontologyVersion=` 可固定版本，响应头 `X-Ontology-Version` 返回实际使用的版本。完整列表见 `api/openapi/query.yaml`。

**过滤语法**：`and`、`or`、`not`、`eq`（值为 null 时等价于 isNull）、`gt`、`gte`、`lt`、`lte`、`in`、`contains`（字符串不区分大小写；数组判断是否包含某元素）、`startsWith`、`isNull`、`withinDistance` 和 `withinBoundingBox`（geopoint）、`link`（存在至少一个关联对象满足子条件，最多嵌套 3 层）。`struct` 的字段用点号路径。每个条件只能有一个运算符；字段名和值的类型都会按模型校验，所有值都用参数绑定，不拼接 SQL。

**权限与脱敏：**
- 配了 `authz` 的对象类型逐个检查 `viewer` 关系；看不到的对象和不存在的对象返回同样的 404。AI 代理按它代表的用户检查，没有代表用户的代理看不到受保护对象；授权服务不可用时返回 503。过滤条件沿关系或派生属性读到的对象同样受限：看不到的关联对象不参与匹配。
- 超出调用方级别的属性返回 null，并列在 `__redacted` 里（`ONTO_CLEARANCE_GROUPS=组=级别,...`，所有登录用户默认能看 INTERNAL）。
- 不允许用超出级别的属性做过滤、排序或聚合，返回 403 `FIELD_NOT_PERMITTED`，否则可以通过“哪些对象匹配”推断出被隐藏的值。

**实时订阅**：`POST /objectSets/watch` 每隔几秒复核调用者的权限。令牌过期或被吊销时发送 `closed` 事件并断开，客户端应换新令牌并带 `Last-Event-ID` 重连。

**时序**：聚合对整个时间范围计算（PostgreSQL 数据源需要 14 及以上版本）；结果超过上限（默认 500，最多 5000）时保留最新的点，并返回 `truncated: true`。

**虚拟表**：可以沿关系在虚拟表对象与本地对象之间导航。涉及虚拟表的关系过滤、派生属性、接口查询和对象集返回 501 `VIRTUAL_TABLE_UNSUPPORTED`。

**分页**：分页令牌记录扫描位置，并绑定查询条件和 ontology 版本，换了条件或版本后旧令牌返回 400。被权限过滤掉的对象不会让后续页错位；一次请求最多扫描 1 万个候选对象，超过时返回已找到的结果和继续扫描的令牌。

**限制：**
- 权限无法下推到 SQL 时（`visibility` 为 `per_object`）逐个对象检查，聚合最多统计 1 万个匹配对象，超出返回 422。见“查询权限下推”。
- 只按偏移量分页，翻页过程中数据有增删时可能重复或漏掉个别对象。

## CEL 多跳关系访问（AT011）

Action 的前置条件、规则模板和 webhook 模板可以沿单值关系访问关联对象，例如：

```yaml
submissionCriteria:
  - expr: 'workOrder.aircraft.status == "ACTIVE"'
    message: 飞机已停场，不能指派
rules:
  - modifyObject: { object: "{{workOrder}}", set: { summary: "{{workOrder.aircraft.model}} 检查" } }
```

- **编译期**（`spec/paths.go`，规则 AT011）：检查路径里的每一跳都是存在的关系，只能沿单值关系走（不能走 `aircraft.workOrders` 这种一对多），最多 3 跳；写错会给出拼写建议。
- **运行时**（`action/links.go`）：只加载表达式真正用到的关联对象，逐跳检查 `viewer` 权限。关联为空、对象不存在、或调用方看不到时，该字段为 null——对它做比较会求值失败，前置条件按“不通过”处理，不会泄露看不到的对象是否存在。

## OpenFGA 权限关系同步（fga-sync）

按对象类型 `authz.tuples` 模板（如 `base:{{baseAirport}}`）从对象数据推导关系元组，并保持 OpenFGA 与之一致：

- `authz.derived_tuple` 记录“由对象数据推导出的元组”，属性改变或对象删除时只删除这些元组，手工授予或其他系统维护的元组不受影响。
- **增量**：读取 action-service 和 indexer 写入的 `ObjectEdited` outbox 事件，处理到哪里记录在 `authz.sync_cursor`；失败时游标不前进，下一轮重试。
- **全量**：定期（默认 10 分钟）或 `fga-sync --once` 全量对账，修复遗漏。
- **对象名**：默认组织是 `类型:主键`，其他组织是 `类型:org~<组织>~<主键>`，所以不同组织的同名主键不会共享授权。模板里的 `group:` 和 `role:` 同样如此，指对象所属组织的组和角色。`base:`、`user:`、`kb_space:` 由各组织共用。fga-sync 对每个启用的组织分别推导元组，各有自己的游标。
- **中途崩溃**：要写入和删除的元组先在 `authz.derived_tuple` 里记为未确认，OpenFGA 完成后再确认。未确认的由下一轮（或接管的副本）重新处理，即使对象已经又变了，也不会留下多余的权限。写入和删除都是幂等的（`on_duplicate`/`on_missing: ignore`）；单次请求按 OpenFGA 默认上限 100 条分批。
- **多副本**：与索引器相同，见[上文](#数据同步管道indexer)。上次全量对账的时间存在数据库里，接管或重启后不必立刻重做。

配置：`ONTO_DB_DSN`、`ONTO_FGA_URL`、`ONTO_FGA_STORE_ID`、`ONTO_FGA_MODEL_ID`、`ONTO_OMS_URL`/`ONTO_OMS_TOKEN`、`ONTO_FGA_SYNC_INTERVAL`（5s）、`ONTO_FGA_FULL_INTERVAL`（10m）、`ONTO_LEASE_TTL`（30s）。迁移 000004 新建 `authz` schema。

`on_duplicate`/`on_missing` 需要 OpenFGA 1.8 及以上。

## OpenFGA 授权模型与初始化

模型文件放在 `deploy/openfga/`：

| 文件 | 用途 |
|---|---|
| `model.json` | 授权模型（OpenFGA API 接受的 JSON 格式），`ontoctl fga init` 默认上传它 |
| `model.fga` | 同一模型的 DSL 写法，方便阅读和评审；修改时两份要同步（`fga model transform` 可以把 DSL 转成 JSON） |
| `dev-tuples.json` | 开发用的示例授权：alice 是 SIN 基地经理，bob 是 SIN 工程师，carol 是 PEK 经理 |

`examples/enterprise-agent/openfga-model.json` 在此基础上加入智能体工作台和 IAM 的类型。`make fga-init` 和整套开发环境用的是它和同目录的 `openfga-tuples.json`。

模型结构：`base`（manager ⊇ engineer）→ `aircraft`（经 `base` 关系继承：工程师可查看、经理可停场）→ `work_order`（指派的技师可查看；能看飞机的人能看工单；能停场的人能指派）。

**一致性检查** `ontoctl fga check [dir] --model deploy/openfga/model.json`（不连 OpenFGA，已加进 CI）：
- 每个对象类型的 `authz.fgaType` 在模型里存在，并且有 `viewer` 关系（查询服务和 Action 引擎都用它判断可见性）。
- 每条 `authz.tuples` 的关系存在、可以直接写入，并且接受模板里的用户类型（比如 `base:{{baseAirport}}` 要求该关系允许 `base` 类型）。
- 每个 Action 的 `permission.relation` 在对应类型上存在。

**初始化** `ontoctl fga init [dir] --fga-url ... [--store ontology] [--seed file]`：先做上面的检查；store 不存在就创建；当前最新模型和文件内容不同才上传新模型；可选写入示例授权。重复执行不会产生新 store 或新模型。标准输出是可直接 `eval` 的环境变量：

```bash
make dev-up            # 已包含 make fga-init，ID 写入 .env.fga
cat .env.fga           # export ONTO_FGA_STORE_ID=... ONTO_FGA_MODEL_ID=...
make publish-example && make run-indexer
make fga-sync-once     # 从对象数据推导 base/aircraft/assignee 关系
make run-action-fga    # Action Service 走真实 OpenFGA 授权
```

`ONTO_FGA_TOKEN` 设置后放在 `Authorization: Bearer` 头里发给 OpenFGA（OpenFGA 开启 preshared key 认证时用）。

限制：
- `model.fga` 和 `model.json` 不会自动比对是否一致，CI 检查的只是 `model.json`。
- 模型变更只追加新版本，不删除旧版本；服务用的版本由 `ONTO_FGA_MODEL_ID` 决定，改了模型要更新这个变量再重启服务。

## MCP Server（AI 代理接入）

实现 MCP 协议 **2026-07-28** 版本：无状态 Streamable HTTP，端点 `/mcp` 只接受 POST，没有 initialize 握手和会话，每个请求在 `params._meta` 里带协议版本和客户端能力。

```bash
make run-oms; make run-query; make run-action   # 后端
make run-mcp                                      # http://127.0.0.1:8083/mcp
```

**工具**（`tools/list` 按固定顺序返回，根据当前 ontology 版本自动生成）：

| 工具 | 说明 |
|---|---|
| `ontology_describe` | 对象类型、属性（含敏感级别和枚举值）、关系、可用动作；建议代理先调用 |
| `objects_get` / `objects_links` | 读对象、沿关系导航 |
| `objects_search` / `objects_aggregate` | 筛选排序分页（单页最多 100 条）、分组统计 |
| `objects_context` | 按 token 预算打包对象及其关联对象 |
| `object_sets_create` / `object_sets_search` / `object_sets_aggregate` | 对象集 |
| `interfaces_search` / `interfaces_aggregate` | 按接口查询和统计 |
| `objects_text_search` / `objects_semantic_search` / `objects_hybrid_search` | 检索；本体里有可检索的类型时才出现 |
| `scenario_*` | 推演沙箱：create、list、apply_action、diff、propose、upgrade、discard |
| `function_<apiName>` | 每个 `ai.exposeToAgents: true` 的只读函数一个工具 |
| `action_validate` | 只校验动作的参数、权限和前置条件，不写数据 |
| `action_<apiName>` | 每个 `ai.exposeToAgents: true` 的动作一个工具；参数 schema 由模型生成（类型、枚举、正则、范围），描述里带 `agentHint` 和前置条件说明 |

每个本体另有自己的端点 `/api/v1/ontologies/{ont}/mcp`。

**权限**：MCP Server 不从数据库读业务数据（设置 `ONTO_DB_DSN` 时只监听版本变更），所有调用都带着调用方的凭证（`Authorization`，开发模式下是 `X-Actor` 等）转发给 query-service 和 action-service，由它们做认证、对象权限和属性脱敏。所以代理能看到和能做的不超过它代表的用户。AI 代理用 RFC 8693 委托 token 时两边都检查：管理员要先在 IAM 给代理应用授权本体（`allowedOntologies`，控制台“OAuth 2.0 / OIDC 应用”页），未授权的本体一律拒绝；在已授权的本体里，每个对象和动作按用户本人的权限检查。

**人工确认**（`ai.requireHumanConfirmation: true`），按协议的 Multi Round-Trip Request 实现：
1. 第一次调用先跑 `validate`；校验不通过直接返回错误，不会让用户确认一个注定失败的操作。
2. 校验通过返回 `resultType: input_required`，内含 `elicitation/create` 表单（动作名称、说明、全部参数），以及签名的 `requestState`。
3. 客户端把表单展示给用户，带着用户的回答和 `requestState` 重试。`requestState` 用 HMAC 签名，绑定调用者、工具和参数，10 分钟有效；参数被改动、换了调用者或过期都会被拒绝。
4. 用户确认后才执行，幂等键由这次确认派生，客户端重试同一次确认不会执行两次；用户拒绝则返回 `DECLINED`，不做任何修改。
5. 客户端没有声明 `elicitation` 能力时，直接返回 `MissingRequiredClientCapability`（-32021）。

**协议校验**：`MCP-Protocol-Version` 头必须存在并与 body 一致；`Mcp-Method`、`Mcp-Name` 头必须与 body 一致（支持 `=?base64?...?=` 编码），否则 400 + HeaderMismatch（-32020）；不支持的版本返回 UnsupportedProtocolVersion（-32022）并列出支持的版本；校验 `Origin` 头防 DNS rebinding（白名单 `ONTO_MCP_ALLOWED_ORIGINS`，不带 Origin 的非浏览器客户端放行）；GET/DELETE 返回 405；默认只监听 127.0.0.1。

配置：`ONTO_SERVER_ADDR`（默认 `127.0.0.1:8083`）、`ONTO_QUERY_URL`、`ONTO_ACTION_URL`、`ONTO_OMS_URL`/`ONTO_OMS_TOKEN`、`ONTO_MCP_ALLOWED_ORIGINS`、`ONTO_MCP_CONFIRM_SECRET`（十六进制，至少 16 字节；未配置时需要确认的动作一律拒绝）、以及与其他服务相同的 `ONTO_OIDC_*` / `ONTO_AUTH_DEV_HEADERS`。

限制：
- 只支持 2026-07-28 版本，不兼容 2025-11-25 及更早需要 initialize 握手的客户端（这类客户端会收到 400）。
- 写回类动作耗时超过 10 秒时，工具结果是 `WRITEBACK_PENDING`，代理需要之后再查询结果。

## TypeScript SDK 生成

```bash
./bin/ontoctl sdk generate examples/ontology --out web/src/mro.ts --ontology-version 3 --header "commit $(git rev-parse --short HEAD)"
make sdk-example      # 生成示例 SDK 并用 tsc --strict 做类型检查（需要 Node）
```

生成一个**单文件、零依赖**的 TypeScript 模块：运行时只用全局 `fetch`（Node 18+ 和浏览器都有），直接放进前端或 Node 项目即可。

```ts
import { createClient, OntologyError } from "./mro";

const client = createClient({ queryUrl: "https://onto.example.com", token: () => getAccessToken() });

const page = await client.objects.WorkOrder.search({
  where: { and: [
    { eq: { field: "status", value: "OPEN" } },                       // field 只能是 WorkOrder 的属性名
    { link: { path: "aircraft", where: { eq: { field: "baseAirport", value: "SIN" } } } },
  ] },
  orderBy: [{ field: "priority", direction: "desc" }],
});
page.data[0]?.properties.status;   // "OPEN" | "IN_PROGRESS" | "DONE" | "CANCELLED" | null

for await (const wo of client.objects.WorkOrder.all({ where: { isNull: { field: "technicianId" } } })) { /* 自动翻页 */ }

await client.actions.assignWorkOrder.apply({ workOrder: "WO-1", technician: "T-1" }, { idempotencyKey: "k1" });
```

生成内容：
- 每个对象类型：`XxxProperties`（属性类型）、`XxxLink`（可导航的关系名）、`Xxx`（完整对象类型）。枚举（含值类型里的枚举）生成字面量联合类型；精确小数、日期、时间戳是字符串；数组带元素类型；所有属性都可能为 `null`（无值或被脱敏），敏感属性在注释里标明。向量属性不生成（查询服务不返回）。
- 每个动作类型：`XxxParams`，必填参数非可选，对象引用是主键字符串；注释里带动作说明和前置条件。
- `createClient()` 返回 `client.objects.<类型>`（`get` / `find` / `search` / `all` / `aggregate` / `links`）和 `client.actions.<动作>`（`validate` / `apply` / `applyBatch`）。错误统一抛 `OntologyError`，带稳定的 `errorCode`（如 `SUBMISSION_CRITERIA_FAILED`、`STALE_OBJECT`）。
- 文件头记录 ontology 名、版本、checksum；输出是确定的，可以提交进仓库并在 CI 里比对是否过期。

**CI**：每次构建都会生成示例 SDK，并用 `tsc --strict` 编译 `examples/sdk/usage.ts`。这个示例同时断言错误用法**编译不过**：属性名写错、缺少必填参数、关系名写错（`@ts-expect-error`）。

限制：
- 生成的客户端按模型生成时的类型工作；模型发布新版本后要重新生成，服务端会拒绝不兼容的调用，但不会自动提示 SDK 过期。

## 端到端测试

`internal/e2e` 有两组测试，都带 `integration` 标签，在 CI 里运行。

### 三个示例

`examples_test.go` 在空数据库上启动各服务的真实程序（内置 IAM 登录、OpenFGA 授权、行级隔离都打开），发布三个示例，从各自的源库同步数据，然后以示例用户的身份操作：

| 示例 | 流程 |
|---|---|
| 航空维修 | 按基地过滤可见对象 → 沿关系查询、统计、读遥测 → 指派工单，经 OAuth2 写回外部维修系统 → 在沙箱里停场，由审批人提交 |
| 供应链 | 按工厂和优先级过滤 → 地理检索、承运商虚拟表、中断影响评估 → 加急订单经两级审批后写入 ERP 表 → 严重预警自动升级 → 再次同步后人工修改仍保留 |
| 智能体工作台 | 按任务责任人过滤 → 指标与差异研判 → 审核核对明细 → 知识提案由他人审批后发布，并写入知识门户 |

三个示例的评测集也在 agent-service 上以固定样例运行。需要 `ONTO_TEST_FGA_URL`（OpenFGA 地址），没有设置时跳过；`make test-integration` 默认用 `make dev-up` 启动的 OpenFGA。

### 写回路径

`writeback_test.go` 用真实组件跑完整的写回流程：真实的 Action 引擎和 PostgreSQL 提交器、真实的 Temporal 服务和 worker、真实的 webhook 执行器，外部维修系统用本地 HTTP 服务模拟。

| 用例 | 场景 | 断言 |
|---|---|---|
| E07 | 写回成功 | 工单变为 IN_PROGRESS 并指派 T-1；MRO 收到一次 `/assign`，body 和 `Idempotency-Key` 正确；通知副作用执行且 `side_effect_run` 为 SUCCEEDED |
| E11 | 同一幂等键提交两次 | 返回同一个 actionRid，MRO 只被调用一次 |
| E09 | MRO 返回 500 | 按 `retry.max` 重试 3 次后返回 `WRITEBACK_FAILED`；工单版本和属性都不变；执行记录 FAILED；不发通知 |
| E10 | 写回期间工单被并发修改 | 提交时版本冲突，调用 `/unassign` 补偿；返回 `STALE_OBJECT`；执行记录 COMPENSATED；工单只保留并发修改的那次变更；不发通知 |

Temporal 的来源：
- 设置了 `ONTO_TEST_TEMPORAL`（如 `localhost:7233`）就连这个服务；`make test-integration` 默认用 `make dev-up` 起的 Temporal。
- 没设置时由 Temporal SDK 的 `testsuite.StartDevServer` 自动启动开发服务器，首次会下载 Temporal CLI（CI 里缓存下载结果）；也可以用 `TEMPORAL_CLI_PATH` 指定已有的 CLI。

示例模型里写回 webhook 的地址是 `https://mro.internal`，测试会把它改成本地模拟服务的地址并关闭认证，不影响模型文件本身。

## Action Service 运维功能

### 卡住执行清扫
worker 进程里定期扫描两类卡住的执行，默认每分钟一次，只处理 5 分钟没有更新的记录：
- **写回执行**停在 `WRITEBACK_PENDING` 或 `COMPENSATING`，比如保留执行之后、启动工作流之前进程退出了。清扫器重新派发工作流：工作流 ID 由 actionRid 派生，已在运行或已结束的工作流只会被关联上，不会重复执行。工作流已结束但结果没记下来的，补记结果。
- **已提交执行的副作用**还是 `PENDING`，比如提交后副作用工作流没启动成功。清扫器重新启动副作用工作流，已成功的副作用不会重发。

| 环境变量 | 默认 | 说明 |
|---|---|---|
| `ONTO_SWEEP_INTERVAL` | `1m` | 扫描间隔；设为 `off` 关闭 |
| `ONTO_SWEEP_OLDER_THAN` | `5m` | 记录多久没更新算卡住 |

多副本同时扫描是安全的，原因同上。

### 审计查询
| 接口 | 说明 |
|---|---|
| `GET /api/v1/ontologies/{ont}/actionRuns` | 按 `actor`、`actionType`、`status`、`objectType`+`objectPk`、`since`/`until`（RFC 3339）筛选，按创建时间倒序；`pageSize` 1–200（默认 50），用 `nextPageToken` 翻页 |
| `GET /api/v1/ontologies/{ont}/actionRuns/{rid}` | 单个执行及其副作用状态 |
| `GET /api/v1/ontologies/{ont}/actionRuns/{rid}/edits` | 该执行的对象编辑（变更和修改前的值） |

可见范围：`ONTO_AUDIT_GROUPS` 里的组成员（审计员）能看所有执行；其他人在列表里只看到自己发起的执行，Agent 代表自己发起的执行可以按 rid 查看。非审计员按别人的 `actor` 筛选返回 403，看别人的单个执行返回 404。审计员只读，不能强制撤销、跳过外部写回或擦除对象。沙箱审批组由 `ONTO_SCENARIO_APPROVER_GROUPS` 设置，没有设置时是平台管理员（`platform_admin`、`sys_admin`）。

### 限流
按"调用者 × 动作类型"做令牌桶限流，作用于 validate、apply 和 applyBatch（批量请求按条数扣令牌）。超限返回 `429 RATE_LIMITED`，带 `Retry-After` 头。

| 环境变量 | 格式 | 说明 |
|---|---|---|
| `ONTO_RATE_LIMIT` | `<每分钟>[/<突发>]`，如 `60/10` | 默认限额；不设表示不限 |
| `ONTO_RATE_LIMIT_AGENT` | 同上 | AGENT 调用者的限额 |
| `ONTO_RATE_LIMIT_ACTIONS` | `assignWorkOrder=30/5,groundAircraft=2` | 按动作类型覆盖，优先级最高 |

默认（`ONTO_RATE_LIMIT_STORE=memory`）限流状态在各副本内存里，N 个副本时实际上限最多是 N 倍。要做到跨副本精确限流，改用共享存储：

| 环境变量 | 说明 |
|---|---|
| `ONTO_RATE_LIMIT_STORE` | `memory`（默认）\| `redis` \| `postgres` |
| `ONTO_REDIS_ADDR` | `redis` 模式下必填，如 `localhost:6379` |
| `ONTO_RATE_LIMIT_FAIL_CLOSED` | 共享存储不可达时的处理：`false`（默认，放行并计入 `onto_ratelimit_store_errors_total`）或 `true`（拒绝） |

`redis` 用一段 Lua 脚本在 Redis 内原子完成"按时间补充令牌、够了就扣减"，多个副本看到同一个令牌桶；`postgres` 用本服务自己的数据库连一张 `UNLOGGED` 表（`ratelimit.bucket`，迁移 `000006`），省掉额外组件，代价是每次检查多一次短事务。两者都不需要额外部署就能本地试：`make ratelimit-up` 起一个仅本地用的 Redis（`localhost:6380`）。

### 通知
`notify` 副作用默认只写日志（`action.LogNotifier`）。设置 `ONTO_NOTIFY_URL` 后改为发送一个通用 webhook：对每条通知向该地址 POST 一次 JSON，具体转发到邮件、Slack 还是别的渠道由接收方决定。

| 环境变量 | 说明 |
|---|---|
| `ONTO_NOTIFY_URL` | 通知投递地址；不设则保持只写日志 |
| `ONTO_NOTIFY_SECRET` | 可选，`env://` 或 `vault://`；设置后用 HMAC-SHA256 签名请求 |
| `ONTO_NOTIFY_TIMEOUT` | 单次调用超时，默认 `5s` |

请求体：
```json
{"actionRid": "...", "actionType": "assignWorkOrder", "to": "lee@example.com", "template": "wo_assigned", "data": {...}, "sentAt": "2026-01-01T00:00:00Z"}
```
`Idempotency-Key` 头是 `<actionRid>:notify:<效果名>`，重试时值不变。签名时另外带两个头：
- `X-Ontology-Timestamp`：Unix 秒时间戳。
- `X-Ontology-Signature`：`sha256=<hex>`，是对 `"<timestamp>.<请求体原始字节>"` 用共享密钥做 HMAC-SHA256 的结果。

接收方验签时按同样的方式重新计算（取请求体原始字节，不要先解析再序列化，否则字节不一致），与 `X-Ontology-Signature` 去掉 `sha256=` 前缀后的十六进制比较，并检查 `X-Ontology-Timestamp` 不要太旧（防重放）。

失败重试：网络错误、`429`、`5xx` 会按副作用工作流的既有重试策略重试；其他 4xx 视为永久失败，不重试。

### Vault 密钥
`secretRef` 写成 `vault://<路径>[#<字段>]` 时，先查平台内置的密钥（用 `ontoctl secret` 或控制台写入），没有时再从外部 Vault KV v2 读取：
- `vault://mro/client#token` 取字段 `token`。没有这个字段，或它的值是 JSON `null` 时报错。
- 填写了密钥引用、但内容为空或只有空白时，动作 Webhook、连接器、通知渠道、推送接入和审计外送都会报错，不会改成不签名或不鉴权。
- `vault://mro/client` 在只有一个 `value` 字段时取该值，否则返回整个密钥的 JSON（OAuth2 客户端凭证认证正好需要这种格式）。

| 环境变量 | 说明 |
|---|---|
| `VAULT_ADDR` | 设了才启用外部 Vault |
| `VAULT_TOKEN` | 静态令牌 |
| `VAULT_ROLE_ID` / `VAULT_SECRET_ID` | AppRole 登录，优先于静态令牌；令牌在租期 90% 时续期，被吊销时自动重登一次 |
| `VAULT_KV_MOUNT` | KV v2 挂载点，默认 `secret` |
| `VAULT_NAMESPACE` | Vault Enterprise 命名空间 |

读到的密钥缓存 5 分钟。`env://` 照常可用。外部 Vault 和 `env://` 只给默认组织用。

### 函数运行时
函数动作和只读函数跑在独立的运行时服务里：`runtime: typescript`、`runtime: python`，或用 `pkg/functionsdk` 编写、以自定义名称登记的 Go 服务（三个示例都是这种）。配置和调用协议见 [runtimes/README.md](runtimes/README.md)。TypeScript 和 Python 运行时没有第三方依赖，`make test-runtimes` 运行它们的测试。

## 全文与语义检索（OpenSearch，Spec 4.2）

对象类型加 `search: { enabled: true, textFields: [属性名...] }` 后，indexer 会把它同步进 OpenSearch。向量字段不需要单独的 search 配置项——本体原本就支持的 `vector(N)` 属性配上 `derivedFrom: <字符串属性>`，就是一个会被嵌入并写入索引的向量字段（`examples/ontology` 的 `WorkOrder.descriptionEmbedding` 就是这样声明的，只是示例本体没有打开 `search.enabled`，所以目前不会真的被索引）。

### 怎么接起来
- **indexer** 按 `search.enabled` 的对象类型建索引（索引名 `onto-<ontology>-<object_type 的 snake_case>`，非默认组织为 `onto-<组织>.<ontology>-<object_type>`），游标独立于数据源同步，读的是 `obj.*` 表自己的 `_updated_at`/`_pk`，所以无论是数据源同步还是用户编辑/软删除，都会被这条游标捕捉到。
- **query-service** 有三个接口：
  | 接口 | 说明 |
  |---|---|
  | `POST .../objects/{type}/search/text` | 全文匹配 `search.textFields` |
  | `POST .../objects/{type}/search/semantic` | 用配置的 Embedder 把查询词转成向量，再做 k-NN |
  | `POST .../objects/{type}/search/hybrid` | 全文和语义结果用 RRF 融合 |

  三者都先拿 OpenSearch 返回的候选 ID，再走和 `search` 接口一样的权限策略（下推用 `_pk` 的 terms 过滤；逐对象检查就多取一些候选再过滤掉不可见的），最后用 `obj.*` 里的权威数据重新取值做脱敏——搜索结果和普通读取受一样的权限和脱敏规则，OpenSearch 里存的字段只是用来匹配，不直接作为响应内容。没有分页令牌，一次最多返回 `pageSize`/`k` 条。
- **MCP** 的 `objects_semantic_search` 工具只在本体里确实有"`search.enabled` 且带 `vector(N)+derivedFrom`"的类型时才会出现在工具列表里，没有这种类型的部署看不到这个工具（已有的 `examples/ontology` 就是这种情况）。

### 配置

| 环境变量 | 说明 |
|---|---|
| `ONTO_SEARCH_URL`（indexer、query-service） | OpenSearch 地址；不设时由 PostgreSQL 内置索引应答，见下文 |
| `ONTO_SEARCH_USERNAME` / `ONTO_SEARCH_PASSWORD` | 可选 HTTP Basic 认证 |
| `ONTO_SEARCH_INSECURE_SKIP_VERIFY` | 跳过证书校验，仅用于自签名证书的开发环境 |
| `ONTO_EMBEDDER_URL`（indexer、query-service） | OpenAI 兼容的 `/v1/embeddings` 地址；不设时索引器不向 OpenSearch 写向量 |
| `ONTO_EMBEDDER_API_KEY` / `ONTO_EMBEDDER_MODEL` / `ONTO_EMBEDDER_DIMENSIONS` | 维度必须和每个被索引的 `vector(N)` 属性的 N 一致，不一致在建索引时就会报错，不是等写入才发现 |

### 没有 OpenSearch 时
由 PostgreSQL 内置索引（pgvector）应答，过滤条件、权限和脱敏规则相同。

- 首次检索某个类型时，在后台为它的全部对象建索引，之后按变更日志增量更新，每小时全量核对一次。检索最多等 2 秒，索引还没建完时结果带 `indexIncomplete: true`。
- **费用**：首次语义或混合检索会为该类型的全部对象调用向量服务；之后只有文本变了的对象才重新计算。
- 在场景内检索时按场景外的文本匹配，所以搜不到场景里新建的对象。

本地起一个不校验安全插件的单机 OpenSearch：`make search-up`（`docker compose --profile search up -d`，端口 9200）。

### 敏感字段
敏感度高于 INTERNAL（CONFIDENTIAL、RESTRICTED）的属性永远不进索引，全文索引和普通字段都不例外；这个上限不能调松，只能调严。查询时的脱敏仍然按调用者的 clearance 做，两层互不替代。

### 客户端实现方式
`internal/search` 用标准库 `net/http` 直接拼 OpenSearch 的 REST API（建索引、`_bulk`、`_search`），没有用 `opensearch-go` 这个官方 SDK——原因和本项目其它地方（OpenFGA、Vault 客户端）一样：这几个接口的 REST 形状比某个版本的类型化 SDK 更容易在不实际运行的情况下核对清楚。

## 配置文件

所有服务都可以用一个 YAML 配置文件代替（或补充）环境变量：`--config <文件>` 或 `ONTO_CONFIG=<文件>`。示例和全部键见 [deploy/config/example.yaml](deploy/config/example.yaml)。

- **环境变量优先**：进程里已有的环境变量 > 文件里 `services.<服务名>` 段 > 文件其余部分。所以可以用文件放共享默认值，再用环境变量覆盖个别值。
- **键名映射**：嵌套键用 `_` 连接、转成大写下划线，加前缀 `ONTO_`。例如 `server.addr` → `ONTO_SERVER_ADDR`，`fga.storeId` → `ONTO_FGA_STORE_ID`。
  - 列表变成逗号分隔：`audit.groups: [a, b]` → `ONTO_AUDIT_GROUPS=a,b`。
  - `function.runtimes`、`rateLimitActions`、`clearanceGroups` 可以写成 map，变成 `k=v,k=v`。
  - `vault.*` → `VAULT_*`；`sources.<连接器>.dsn` → `ONTO_SOURCE_<连接器>_DSN`；`env.<名称>` 原样设置任意变量。
  - 空值和 null 不设置变量。
- **拼写检查**：文件里的键映射到没有任何服务读取的 `ONTO_*` 变量时，启动日志会给出警告。
- 服务名：`oms`、`action-service`、`query-service`、`indexer`、`mcp-server`、`fga-sync`、`automate-service`、`graphql-gateway`、`iam-service`、`agent-service`、`workbench-service`。
- 密码、令牌等密钥放环境变量（Kubernetes Secret），不要写进文件。

## 可观测性

| 能力 | 配置 | 说明 |
|---|---|---|
| 日志 | `ONTO_LOG_FORMAT`（`text`/`json`）、`ONTO_LOG_LEVEL` | 带 context 的日志自动加 `trace_id`、`span_id` |
| 链路追踪 | `ONTO_OTEL_ENDPOINT`（如 `localhost:4317`）、`ONTO_OTEL_PROTOCOL`（`grpc`/`http`）、`ONTO_OTEL_INSECURE`、`ONTO_OTEL_SAMPLE_RATIO` | 不设 endpoint 时不记录 span，但仍透传 W3C `traceparent` |
| 指标 | `ONTO_METRICS_ADDR` | 空：在服务端口上提供 `/metrics`；`:9090`：单独端口（同时提供 `/healthz`）；`off`：关闭。indexer、fga-sync、automate-service 和 `--role=worker` 没有 API 端口，只能用单独端口 |

**追踪覆盖的链路**：
- 入站 HTTP 请求（span 名按路由模板）和出站 HTTP 调用：OMS 客户端、MCP 到 query/action 服务、webhook 写回、Vault、OpenFGA、函数运行时。
- 每条 PostgreSQL 语句，只记 SQL 文本，不记参数。
- Temporal 工作流和活动：启用追踪时挂上 Temporal 的 OpenTelemetry 拦截器，一次 apply 请求到写回 webhook 是同一条 trace。

**主要指标**（均以 `onto_` 开头）：

| 指标 | 标签 |
|---|---|
| `http_requests_total`、`http_request_duration_seconds` | method、route（路由模板，不是原始路径）；前者另有 code |
| `http_client_requests_total`、`http_client_request_duration_seconds` | host；前者另有 method、code |
| `db_query_duration_seconds` | operation（SELECT/INSERT/…）、result |
| `action_runs_total`、`action_duration_seconds` | action_type、mode；前者另有 outcome（状态或错误码） |
| `action_effect_duration_seconds` | kind、mode（WRITEBACK/COMPENSATE/SIDE_EFFECT）、result |
| `sweeper_items_total` | kind（writeback/resolved/side_effects/error） |
| `rate_limited_total` | action_type |
| `indexer_sync_duration_seconds`、`indexer_rows_total`、`indexer_cursor_lag_seconds`、`indexer_last_success_timestamp_seconds` | org、ontology、source；耗时另有 mode、result，行数另有 op |
| `fga_check_duration_seconds` | result（allowed/denied/error） |
| `query_scanned_objects` | operation、object_type |

调用方能影响的标签值（动作类型、对象类型）最多记录 200 个，超出的归为 `other`；不存在的动作类型记为 `unknown`。

**本地观测栈**：`make obs-up` 启动 OTel Collector、Jaeger（http://localhost:16686）、Prometheus（http://localhost:9090）和 Grafana（http://localhost:3000，已预置"Ontology services"仪表盘）。服务加上 `ONTO_OTEL_ENDPOINT=localhost:4317` 即可上报追踪；indexer 和 fga-sync 分别加 `ONTO_METRICS_ADDR=:9464`、`:9465` 才能被抓取。

## 容器镜像与 Helm

- **已发布的版本**：镜像在 `ghcr.io/z-fenix/ontology*`（全量支持 `linux/amd64` 与 `linux/arm64` 双架构），chart 在 `oci://ghcr.io/z-fenix/charts/ontology`，都有签名。版本号、发布步骤与核对签名的方法见[发布](docs/releasing.md)，升级前读[升级说明](docs/upgrading.md)。
- **离线安装**：没有外网的集群按 CPU 架构下载发布页的 `ontology-offline-<版本>-<arch>.tar` 离线安装包，步骤见[离线安装](docs/offline-installation.md)。`ARCH=amd64 make offline-package`（或 `ARCH=arm64`）制作安装包，`make test-offline` 在断网的 k3s 里照文档装一遍；它会让内核加载 `br_netfilter`，可能干扰本机其他容器，所以只在 CI 或虚拟机里运行。
- `make docker-build`：按 `docker-bake.hcl` 构建当前主机架构（或通过 `PLATFORMS="linux/amd64,linux/arm64"` 构建发布级双架构）的全部 10 个镜像：包含全部纯 Go 二进制的 `ontology`（distroless、非 root）、独立 DuckDB/Iceberg 管道引擎 `ontology-pipeline-runner`、迁移、两个函数运行时、4 套前端和 PostgreSQL（官方双架构 `postgres:19` + 原生 PGDG PostGIS 3 + pgvector + pgBackRest）。只要其中一个时用 `docker buildx bake web-console` 这样的写法。
- `deploy/helm/ontology`：
  - `imageRegistry` 让全部镜像改从你的内部仓库拉取。
  - 前端镜像不含任何地址：登录服务和其他页面的地址由 chart 写入 `/config.js`，来自 `security.iamPublicUrl` 和 `ingress.hosts`。
  - 各服务各一个 Deployment 和 Service；Action Service 拆成 `action-api` 和 `action-worker` 两个 Deployment。
  - 共享配置文件放在 ConfigMap 里，集群内的服务地址自动填好；密钥通过 `secrets.existingSecret` 引用，必填 `ONTO_DB_DSN`、`ONTO_IAM_MASTER_KEY`、`ONTO_IAM_SERVICE_TOKEN`（至少 32 个随机字符），首次安装再加 `ONTO_IAM_BOOTSTRAP_ADMIN` 和 `ONTO_IAM_BOOTSTRAP_ADMIN_PASSWORD`。
  - `security.iamPublicUrl` 填浏览器能访问的 IAM https 地址；`security.ontologyOwnerGroups` 决定谁能发布本体。
  - 严格行级隔离（`security.strictRls`）默认开启。迁移会把 `onto_tenant_rls` 授予执行迁移的数据库角色；服务若用另一个角色登录，需由 DBA 执行一次 `GRANT onto_tenant_rls TO <服务角色>;`，否则服务（包括 `pipeline-runner`）拒绝启动并打印该语句。
  - 每个组件只得到 `components.<name>.secretKeys` 列出的密钥。连接器地址（`ONTO_SOURCE_<CONNECTOR>_DSN`）和 `env://` 引用的变量要加到对应组件的 `extraSecretKeys`；Secret 里没有的键会被忽略。
  - `security.trustedProxies` 填 Ingress 和前端 Pod 的网段，否则审计日志记录的是代理的地址。
  - 迁移作为 Helm hook Job 在安装和升级前执行。
  - 还包括 HPA、PodDisruptionBudget、可选的 ServiceMonitor、可选的函数运行时、探针。
  - `networkPolicy.enabled=true` 时，`action-api`（8091）、`query`（8092）、`automate`（8094）的函数读回调端口（`ONTO_FUNCTION_CALLBACK_ADDR`）和 `oms`（8093）的契约测试回调端口（`ONTO_OMS_FUNCTION_CALLBACK_ADDR`）只放行函数运行时和平台托管的函数，函数运行时也只放行这四个组件。
- `deploy/helm/dependencies`：单副本的 PostgreSQL、OpenFGA、Temporal 和对象存储，供试用和可以停机的小规模部署。
- `make helm-lint`：lint 并渲染全部模板。

外部依赖不在 `ontology` chart 里：PostgreSQL、OpenFGA、Temporal、S3 兼容存储，以及可选的 OpenSearch、OIDC、Vault、OTel Collector。

## 备份与恢复

最多丢失 5 分钟数据，4 小时内恢复。步骤见[备份与恢复](docs/backup-and-restore.md)。

- **数据库**：pgBackRest 连续归档日志并定时备份，业务库、OpenFGA 和 Temporal 一起恢复到任意时刻。
- **附件**：rclone 每 2 分钟复制到另一个对象存储（Helm 的 `backup.attachments`）。
- **恢复后核对**：`recovery check` 检查主密钥、附件和权限，`recovery rebuild` 补写缺少的权限并重建搜索索引。
- **演练**：`make backup-up` 在本机启动带备份的基础设施；`make restore-drill` 把备份恢复到临时容器并核对，不影响正在运行的平台；`make test-restore` 演练整个平台的损毁与恢复。

主密钥和备份的加密口令不在备份里，要另外保管。

## 查询权限下推

查询服务（以及 Action 函数里的对象读取）对带 `authz` 的对象类型，有三种权限过滤方式，响应里的 `visibility` 字段会标明用了哪种：

| 策略 | 条件 | 做法 |
|---|---|---|
| `none` | 对象类型没有 `authz` | 不过滤 |
| `pushdown` | 授权模型能编译成关系条件；或 OpenFGA ListObjects 返回了完整的可见集合，且不超过 `ONTO_QUERY_PUSHDOWN_MAX_IDS` | 在 SQL 里加关系条件或 `pk = ANY(...)`，分页、排序、聚合都在数据库完成，结果精确，不受 1 万扫描上限限制 |
| `per_object` | 下推关闭、ListObjects 出错、结果可能被截断或过大 | 原来的做法：逐个对象调 Check；搜索每页最多扫描 1 万个候选（`scanLimited` 标出没扫完的页），聚合最多 1 万个匹配对象 |

- **截断判断**：OpenFGA 在达到 `OPENFGA_LIST_OBJECTS_MAX_RESULTS`（默认 1000）或 `OPENFGA_LIST_OBJECTS_DEADLINE`（默认 3s）时会静默返回部分结果。所以结果数等于上限、或耗时超过超时时间的 90%，都按"可能不完整"处理并退回逐对象检查。`ONTO_FGA_LIST_MAX_RESULTS` 和 `ONTO_FGA_LIST_DEADLINE` 必须和 OpenFGA 服务端这两个设置一致。想下推更大的集合，可以调大服务端上限，或者设 `ONTO_FGA_LIST_STREAMED=true` 改用流式接口（只受超时限制）。
- **Agent**：用它代表的用户的可见集合；没有代表用户的 Agent 看不到受保护对象。
- **缓存**：可见集合按"用户 × 关系 × 类型 × 模型 ID"缓存，默认 10 秒（`ONTO_FGA_LIST_CACHE_TTL`，0 关闭）。fga-sync 每次写完元组发 PostgreSQL 通知 `fga_tuples`，查询服务和 Action 服务收到后清空缓存；其他工具直接写的元组最多晚一个 TTL 生效。请求头 `X-Onto-Consistency: HIGHER_CONSISTENCY` 跳过缓存，并让 OpenFGA 用高一致性模式。
- **分页**：翻页令牌记录上一页最后一个对象的排序值和主键，下一页从它之后继续，不用 `OFFSET`。翻页途中有对象增删也不会重复或漏掉其他对象，翻到多深耗时都一样。后续页可以使用与第一页不同的策略。令牌已加密，密钥存在表 `query.page_token_key`，所有副本共用。升级前签发的旧令牌返回 `409 PAGE_TOKEN_EXPIRED`，需要重新开始搜索。
- **按父对象授权**：搜索和聚合前先查出满足条件的父对象主键，再按外键筛选，这样能用上外键的索引。父对象超过 1 万个时改用子查询，大表上会慢很多。父类型很大时，给它决定权限的字段声明索引。
- **关闭**：`ONTO_QUERY_PUSHDOWN=off` 恢复原来的逐对象检查。

| 环境变量 | 默认 | 配置文件键 |
|---|---|---|
| `ONTO_QUERY_PUSHDOWN` | `on` | `query.pushdown` |
| `ONTO_QUERY_PUSHDOWN_MAX_IDS` | `10000` | `query.pushdownMaxIds` |
| `ONTO_FGA_LIST_MAX_RESULTS` | `1000` | `fga.listMaxResults` |
| `ONTO_FGA_LIST_DEADLINE` | `3s` | `fga.listDeadline` |
| `ONTO_FGA_LIST_STREAMED` | `false` | `fga.listStreamed` |
| `ONTO_FGA_LIST_CACHE_TTL` | `10s` | `fga.listCacheTtl` |

指标：`onto_query_visibility_total{operation,strategy}`、`onto_query_pushdown_fallbacks_total{reason}`、`onto_fga_list_objects_duration_seconds`、`onto_fga_list_objects_results`、`onto_fga_list_cache_total`。

## 压测

见 [loadtest/README.md](loadtest/README.md)：`cmd/seed` 生成种子数据并测索引延迟，k6 脚本测动作吞吐和查询延迟，`make loadtest-*` 串起整个流程。1000 万工单下的实测结果和前提条件也在那里。

## API 文档、多语言 SDK、GraphQL 与 MCP 授权

### OpenAPI
- `api/openapi/oms.yaml`、`action.yaml`、`query.yaml`：三个服务的 OpenAPI 3.1 文档，覆盖全部路由和错误模型，包括 `visibility`、`scanLimited`、审计接口、`429 RATE_LIMITED`（`Retry-After`）、`X-Onto-Consistency` 和函数读回调。
- `internal/apidocs` 的测试会遍历三个服务的 chi 路由树：路由没写进文档，或文档里有已删除的路由，都会失败。
- `ontoctl openapi generate examples/ontology --out mro.json [--format yaml] [--query-url ...] [--action-url ...]`：按本体生成有类型的 OpenAPI 文档。
  - 每个对象类型有 get、search、aggregate 接口，每个导航有独立的链接接口，返回目标类型的分页结果。
  - 过滤条件的字段名限定为该类型的属性名。
  - 每个动作类型有 validate、apply、applyBatch 接口，参数按类型声明，必填项单独列出。
- `make openapi-lint`：用 Redocly 检查以上四份文档（需要 Node 20.19+ 或 22.12+），CI 里也会跑。

### Python、Java 和 Go SDK
`ontoctl sdk generate examples/ontology --lang ts|python|java|go --out <文件>`，每种语言都生成单个文件，不依赖第三方库。

| 语言 | 运行环境 | 类型检查 | 用法示例 |
|---|---|---|---|
| TypeScript | Node 18+ / 浏览器 | `tsc --strict` | `examples/sdk/usage.ts` |
| Python | 3.9+，只用标准库 | `mypy --strict` | `examples/sdk/python/usage.py` |
| Java | 17+，`java.net.http` | `javac` | `examples/sdk/java/Usage.java` |
| Go | 只用标准库 | `go test` | `examples/sdk/go/` |

- **Python**：过滤条件通过对象集的方法构造，比如 `wo.eq("status", "OPEN")`、`wo.and_(...)`、`wo.link("aircraft", ...)`，字段名和导航名都是 `Literal` 类型。动作参数是关键字参数，必填参数不给就是类型错误。用法示例里用 `# type: ignore[...]` 加 `warn_unused_ignores`，断言字段名、参数名、链接名写错时 mypy 一定报错。
- **Java**：每个对象类型生成一个字段枚举（如 `WorkOrderField`）、一个导航枚举和一个属性 record；`Where.eq(WorkOrderField.status, "OPEN")` 只能用在 `WorkOrder` 的搜索上。动作参数是 record，必填项在构造时检查。`--java-package` 和 `--java-class` 可以指定包名和类名，文件名必须和类名一致。
- 各种 SDK 的分页结果都带 `visibility`（`none` / `pushdown` / `per_object`，按接口查询时为 `scatter`）和 `scanLimited`。
- 本地检查：`make sdk-example-python`（需要 mypy）、`make sdk-example-java`（需要 JDK 17+）。

### GraphQL 网关（`cmd/graphql-gateway`，默认端口 8084）
- **Schema 由当前激活的本体动态生成**，本体版本变化时重新生成：
  - 每个对象类型对应一个 GraphQL 类型，属性和导航都是字段。一对多的导航返回列表，可以传 `pageSize`；一对一的导航返回单个对象，看不到时为 null。
  - 每个对象类型有三个查询：`workOrder(pk)`、`workOrderSearch(where, orderBy, pageSize, pageToken)`、`workOrderAggregate(groupBy, metrics)`。`where` 用查询服务的过滤格式（JSON）。
  - 每个动作类型有一个 mutation：`assignWorkOrder(parameters: {...}, validateOnly, idempotencyKey)`。
  - 字符串枚举（如 `WorkOrderStatus`）是 GraphQL 枚举；64 位整数用 `Long` 标量。
- **权限不在网关判断**：每个解析器都带着调用者的凭证（Authorization、开发用的 X-Actor 头、`X-Onto-Consistency`）去调查询服务和 Action 服务，权限、属性密级和限流跟直接调 REST 接口完全一样。后端的错误码放在 GraphQL 错误的 `extensions.code` 里。网关自己也会认证，没有凭证的请求直接返回 401。
- **请求限制**：执行前做静态分析，深度超过 `ONTO_GRAPHQL_MAX_DEPTH`（默认 10）返回 `QUERY_TOO_DEEP`，估算代价超过 `ONTO_GRAPHQL_MAX_COMPLEXITY`（默认 5000）返回 `QUERY_TOO_COMPLEX`。代价按字段数计，列表字段下面的部分乘以 `pageSize`，fragment 会展开计算；内省查询不计入，可以用 `ONTO_GRAPHQL_INTROSPECTION=false` 关掉。
- **传输**：POST 只接受 `application/json`，防止跨站表单提交；GET 只能执行 query，mutation 返回 405。
- 本地：`make run-graphql`。

### MCP 授权（OAuth 2.1 受保护资源）与资源订阅
按 MCP 2026-07-28 版的授权规范实现：
- **受保护资源元数据（RFC 9728）**：设置 `ONTO_MCP_RESOURCE_URL`（如 `https://mcp.example.com/mcp`）后，在 `/.well-known/oauth-protected-resource/mcp` 和 `/.well-known/oauth-protected-resource` 发布元数据，包含 `resource`、`authorization_servers`（默认取 `ONTO_OIDC_ISSUER`）、`scopes_supported`、`bearer_methods_supported`。
- **401 质询**：401 响应带 `WWW-Authenticate: Bearer resource_metadata="..."`，配置了 scope 时也带 `scope`；请求带了令牌但令牌无效时加 `error="invalid_token"`。
- **令牌受众（RFC 8707）**：开启后，只接受 `aud` 是本服务资源 URI 的令牌，不再看 `ONTO_OIDC_AUDIENCE`。
- **Scope**：`ONTO_MCP_READ_SCOPES` 每个请求都要；`ONTO_MCP_WRITE_SCOPES` 只有执行动作和修改推演沙箱的工具才额外要求，`action_validate` 不需要。scope 不够返回 403，质询里写明 `error="insufficient_scope"` 和需要的 scope。
- **不透传令牌**：规范禁止把发给 MCP 服务的令牌原样转给别的服务。
  - 配置 `ONTO_MCP_TOKEN_EXCHANGE_URL`、`ONTO_MCP_CLIENT_ID`、`ONTO_MCP_CLIENT_SECRET`、`ONTO_MCP_BACKEND_AUDIENCE` 后，按 RFC 8693 把令牌换成发给后端的令牌，换到的令牌会缓存到快过期前。
  - 开启 OAuth 后，不配令牌交换服务就不启动；只有在后端本来就接受 MCP 受众时，才可以设 `ONTO_MCP_FORWARD_TOKENS=true` 直接转发。
  - 不设 `ONTO_MCP_RESOURCE_URL` 时，行为和以前一样。
- **资源**：`resources/list` 列出 `ontology://mro/schema` 和每个对象类型；`resources/templates/list` 提供 `ontology://mro/objects/{objectType}/{pk}`；`resources/read` 读取对象时用调用者的权限。
- **订阅**：2026-07-28 版去掉了 `resources/subscribe`，改用 `subscriptions/listen`，这里按新方式实现：
  - 响应是 SSE 长连接，第一条是 `notifications/subscriptions/acknowledged`，里面只列出服务端实际支持的订阅；之后推送 `tools/list_changed`、`resources/list_changed` 和 `resources/updated`。
  - 变化靠轮询发现：本体版本，以及每个被订阅对象的版本号；对象用调用者的凭证读取，看不到的对象不会泄露变化。
  - 到 `ONTO_MCP_LISTEN_MAX`（默认 30 分钟）或凭证失效时，发送正常结束的响应后关闭连接，客户端重新连接即可。

## 本体迁移、主键复用与 JSON Schema

### 迁移（migrations）
破坏性变更要在源文件里声明迁移，否则发布被拒（PUB002）。迁移写在任意 YAML 文件的 `migrations:` 下：

```yaml
migrations:
  - { type: renameProperty, objectType: WorkOrder, from: tailNo, to: tailNumber }
  - { type: castProperty, objectType: WorkOrder, property: priority }        # integer -> long 等放宽
  - { type: backfill, objectType: WorkOrder, property: shift, default: DAY } # 新增必填属性
  - { type: dropProperty, objectType: WorkOrder, property: legacyCode }
  - { type: dropObjectType, objectType: OldThing }
  - { type: dropAllEdits, objectType: WorkOrder, id: reset-2026-11 }
```

| 类型 | 发布时做什么 |
|---|---|
| `renameProperty` | 列 `ALTER TABLE ... RENAME COLUMN`（已改过就跳过）；`_edited_props` 和 `edits.object_edit` 里的旧属性名同步改成新名；索引、查询、FGA 派生元组自动按新名工作。重命名不能同时改类型，也不能改主键 |
| `castProperty` | `ALTER COLUMN ... TYPE ... USING`，只允许放宽：integer→long/double/decimal/string、精度更大的 decimal 等 |
| `backfill` | 新增必填属性时，把 `default` 写进已有对象（值为空的行），这些对象的版本号 +1 |
| `transformProperty` | 用 `expr` 从同一个对象的属性算出新值，写进已有对象，这些对象的版本号 +1；用户改过这个属性的对象跳过，例如 `{ type: transformProperty, objectType: WorkOrder, property: priorityBand, expr: 'object.priority <= 2 ? "URGENT" : "NORMAL"', id: band-2026-12 }` |
| `dropProperty` / `dropObjectType` | 列和表保留（软删除），只是不再出现在本体里 |
| `dropAllEdits` | 清除这个对象类型的全部用户编辑，回到源数据：只由动作创建的对象被删除（通过 outbox 通知 fga-sync），其他对象清掉编辑标记、版本号 +1，涉及它的多对多链接里动作写入的行被删除，并重置 indexer 状态让下一轮做全量同步。编辑历史 `edits.object_edit` 保留 |

执行方式：
- **同一事务**：DDL 和数据步骤在一个事务里执行，任何一步失败都整体回滚，版本标记为 FAILED（PUB003）。
- **对象较多时分批执行**：本组织里该类型的对象超过 10,000 个时，`backfill` 和 `transformProperty` 不在发布时执行，而是在新版本生效后由 `oms` 每批处理 5,000 个对象。用 `ontoctl migrations backfill-status --ontology <本体>` 查看进度。`oms` 停止或重启后，会从停下的位置继续；任务失败（`FAILED`）时，本体所有者可以加上 `--resume <任务编号>` 继续。
- **执行一次**：每次执行都记入 `oms.applied_migration`（谁、哪个版本、改了多少行），用 `GET /api/v1/ontologies/{ont}/migrations` 查询。迁移声明可以留在源文件里：重命名、放宽、回填按 diff 判断，激活版本里已经包含的变化会被跳过并给出 MG002 警告（提示可以删掉这条声明）；`dropAllEdits` 和 `transformProperty` 按 key 只执行一次，要再执行一次就换一个 `id`。执行过的 `transformProperty` 改了表达式时，发布返回 409 `MIGRATION_CHANGED`；分批执行失败的除外：改好表达式后重新发布，会从停下的位置继续，已经转换的对象不会再转换。
- **显式确认**：`dropAllEdits` 不可逆，必须在发布时确认：`ontoctl publish --confirm-drop-all-edits WorkOrder`，否则返回 409 `MIGRATION_CONFIRMATION_REQUIRED`。设置 `ONTO_OMS_DROP_EDITS_GROUPS` 后，只有这些组的成员能确认。对象类型是本次新增的（还没有数据）时不需要确认，记为 SKIPPED。
- **回滚限制**：跨过 `renameProperty` 或 `castProperty` 回滚到旧版本会被拒绝（ROLLBACK_INCOMPATIBLE），因为列名或类型已经变了。旧版本用到的列已被 `ontoctl storage reclaim` 删除时同样会被拒绝，错误信息会列出缺少的列；要重新使用这些属性，请发布包含它们的新版本（内容不能与旧版本完全相同，否则只会返回已有的旧版本），原来的数据不会恢复。
- `ontoctl diff --against-server` 和 `publish --dry-run` 会列出这次会执行哪些迁移。
- 重命名后源表列名默认按新属性名推导；源表没改列名时要补 `datasource.columnMapping`，否则编译给出 MG003 警告。
- 已知限制：发布时还在途中的写回执行（WRITEBACK_PENDING）按旧版本的属性名保存了计划，跨重命名提交会失败并走补偿。

### 已删除对象的主键复用（pkReuse）
对象类型可以写 `pkReuse: allow | forbid`，默认 `allow`：

| 情况 | allow（默认） | forbid |
|---|---|---|
| 用户删除后，动作用同一主键再创建 | 视为**新对象**：新 RID，属性只取这次创建给的值，版本号接着旧对象递增（避免基于旧对象准备的编辑误匹配）；旧对象的值记进这次编辑的 `before`（带 `_previousRid`） | 拒绝，409 `PK_REUSE_FORBIDDEN` |
| 用户删除后，源数据里还有这一行 | 保持删除（用户删除优先） | 同左 |
| 源数据删除后，这一行又出现 | 复活 | 同左 |

### JSON Schema 与编辑器
`schemas/` 下是各类本体文件的 JSON Schema（draft 2020-12）：`ontology-file.schema.json` 接受任意一种文件，各类文件另有自己的 schema，共用部分在 `common.schema.json`。

- **命令行**：`ontoctl validate <dir> --schema` 在编译之外再按 schema 校验，违规报 SCH001，位置指到具体的 YAML 行。CI 也这样跑。
- **VS Code**（Red Hat YAML 扩展，即 yaml-language-server）：在 `.vscode/settings.json` 里加

  ```json
  {
    "yaml.schemas": {
      "./schemas/ontology-file.schema.json": ["examples/ontology/**/*.yaml", "ontology/**/*.yaml"]
    }
  }
  ```

  或者在单个文件第一行写 `# yaml-language-server: $schema=../../schemas/ontology-file.schema.json`（路径相对于该文件）。之后就有字段补全、悬停说明和拼写检查。
- schema 只覆盖结构；引用是否存在、CEL 是否正确、类型是否匹配，仍以编译器为准。

## ontoctl：登录、对比服务器、SARIF

### `ontoctl login` / `logout` / `whoami`
```
ontoctl login --issuer https://idp.example.com/realms/ontology --client-id ontoctl
ontoctl whoami
ontoctl logout
```
- **两种流程**：`--flow device`（RFC 8628 设备授权：在任意设备上打开显示的地址并输入代码）和 `--flow browser`（授权码 + PKCE，重定向到 `http://127.0.0.1:<端口>/callback`，客户端要登记这个回调）。默认 `auto`：身份提供方支持设备流程就用它，否则用浏览器。
- **令牌存储**：存到用户配置目录下的 `ontoctl/credentials.json`（权限 0600，`ONTOCTL_CONFIG_DIR` 可改位置），按 `--profile`（或 `ONTOCTL_PROFILE`，默认 `default`）分开保存；过期时用 refresh token 自动刷新。
- **自动带令牌**：`publish`、`diff --against-server`、`fga init` 自动带上令牌；`ONTO_API_TOKEN`、`ONTO_TOKEN` 依次优先，`fga init` 优先用 `ONTO_FGA_TOKEN`（OpenFGA 预共享密钥）。
- **参数默认值**：`--issuer`、`--client-id`、`--scopes`、`--audience` 的默认值来自 `ONTO_OIDC_ISSUER`、`ONTO_CLI_CLIENT_ID`（默认 `ontoctl`）、`ONTO_CLI_SCOPES`（默认 `openid profile offline_access`；身份提供方公布了 `ontology:read`、`ontology:write` 时自动加上，内置 IAM 必须有这两个 scope）、`ONTO_CLI_AUDIENCE`。需要 `audience` 参数才能签发 API 令牌的身份提供方（如 Auth0）要设后者。
- issuer 必须是 https；只有 localhost 或设置了 `ONTO_OIDC_ALLOW_HTTP=true` 时才允许 http。

### `ontoctl diff --against-server`
```
ontoctl diff examples/ontology --against-server https://oms.example.com            # 和激活版本比
ontoctl diff examples/ontology --against-server https://oms.example.com --version 7
```
从 OMS 读取编译后的本体（`GET /compiled`），输出与 `--against file.json` 相同：变更列表、缺少迁移的破坏性变更（PUB002），以及迁移计划（会执行的迁移、MG001 错误、MG002 警告）。有 PUB002 或 MG001 时退出码为 1，可以直接做 CI 门禁。本体还没有激活版本时按首次发布处理。

### SARIF（GitHub code scanning）
`ontoctl validate <dir> --format sarif` 输出 SARIF 2.1.0：每个规则码一条规则（说明来自规则码表），每条诊断一个结果，位置是文件和行列。CI 用 `github/codeql-action/upload-sarif@v4` 上传示例本体的结果（`security-events: write`，上传失败不影响构建；需要公开仓库或开通 GitHub Advanced Security）。本地生成：`make sarif-example`。路径按命令行给的目录写，所以要在仓库根目录用相对路径运行。

## 管道运行（Pipeline Builder）

控制台里保存的管道把一条 SQL 的结果写成对象，可以手动运行，也可以定时运行。

- **写入方式**：输出节点的 `writeMode` 为 `UPSERT`（默认）或 `APPEND_ONLY`。`APPEND_ONLY` 只新建对象，已有的对象（包括已删除的）保持不变。
- **定时**：`scheduleCron` 是 5 段 cron（UTC），由 automate-service 执行，只对状态为 `ACTIVE` 的管道生效。多副本下每个时刻只执行一次；错过多次只补跑一次，最多补一小时。
- **水位与隔离**：一次运行处理水位之后的全部行，没有行数上限。水位在全部输出写完后才保存；中途失败时水位不动，下次运行会重读同样的行。`FAIL` 规则拦截时不写入任何对象，水位不动。被隔离的行计入水位，修正后从隔离区重放。没有主键的行也会被隔离。
- **水位列**：可以是来源的任意列；“对象类型”来源还可以用 `_updated_at`，只读取上次运行之后变化过的对象。数字、日期和时间按各自的类型比较。
- **水位相同的行**：后来写入、水位值与已保存的值相同的行，下次运行时会读到。
- **迟到的行**：水位值比已保存的值更小的行默认不会被读到。`watermarkLookback` 设定回看窗口：水位列是时间或日期时填时长（`90m`、`24h`、`7d`），是数字时填差值（如 `1000`）。窗口内没处理过的行会读到，处理过的不重复写；同一对象的旧版本不会覆盖已写入的新版本。比窗口更早的行仍要手动把水位改小后重跑。
- **结果里没有水位列**（例如只输出汇总数）：水位不会推进，每次运行都从同一处重新计算。用 `_updated_at` 作水位列时除外。
- **多个来源**：“对象类型”来源都读同一时刻的数据，`staging` 和 `public` 的表也是。两类混用，或来源是连接器、数据集时，读取有先后，期间写入的行可能低于新水位。水位列是时间时，请设置回看窗口，长度不短于一次运行的读取时间。
- **打开或加大回看窗口**：下一次运行会把整个窗口重读一遍。没有配数据源的对象类型，窗口内对象的用户编辑会被管道的值覆盖；窗口内不合格的行可能再次进入隔离区。
- **配有数据源的对象类型**：数据源和管道可以共同提供一个对象。任一来源还提供，对象就保留；数据源映射的属性归数据源，其余归管道，互不覆盖。数据源里没有、而由管道提供的列，索引器不读取；没有任何来源提供的列仍会让同步报错。
- **长时间运行**：变更事件在提交前才发出，运行期间不影响自动化与回写。

## 自动化规则（automate-service）

`cmd/automate-service` 执行本体里的 `automationType`：事件触发的规则消费统一的 `edits.outbox`（同时覆盖 Action 提交与 Indexer / Debezium 源数据变更），定时触发的规则按 5 段 cron 每分钟检查一次（`automate.schedule_tick` 的唯一约束保证同一时刻只执行一次，多实例也一样），阈值与时序触发的规则按固定间隔评估。触发后以 SERVICE 身份调用目标动作，每次执行记一行 `automate.run`。

| 环境变量 | 默认 | 说明 |
|---|---|---|
| `ONTO_AUTOMATE_ENABLED` | 不设 | 设在 action-service 上：`true` 表示已部署 automate-service，可以预约定时动作；否则预约被拒绝。Helm 按 `components.automate.enabled` 自动设置 |
| `ONTO_QUERY_URL` | 不设 | query-service 的地址，函数步骤要用 |
| `ONTO_AUTOMATE_POLL_INTERVAL` | `2s` | outbox 追平后的轮询间隔 |
| `ONTO_AUTOMATE_SCHEDULE_TICK` | `1m` | 定时规则与管道定时的检查间隔 |
| `ONTO_AUTOMATE_WATCH_INTERVAL` | `1m` | 阈值与时序触发器的评估间隔；触发器自己的 `pollIntervalSeconds` 优先 |
| `ONTO_WRITEBACK_INTERVAL` | `2s` | 把对象变更投递到回写目标的间隔，见下文“回写目标” |
| `ONTO_AUTOMATE_PARTITIONS` | `16` | 虚拟分区数（按 `aggregate:aggregate_id` 哈希，跨副本租约认领） |
| `ONTO_AUTOMATE_MAX_DEPTH` | `5` | 因果链最大递归深度，超限记 `FAILED`（`CYCLE_LIMIT_EXCEEDED`） |
| `ONTO_TEMPORAL_HOSTPORT` | 不设 | 设了才能触发写回动作 |
| `ONTO_AUTOMATE_SYNC_WAIT` | `5s` | 等待写回结果的时间 |

- **风暴抑制与边沿触发**：`trigger.event` 支持 `sources: [ACTION, DATASOURCE]` 过滤来源，以及 `includeInitialSync`（默认 `false`，跳过新对象类型首次全量同步）。`condition` CEL 环境提供 `object`、`previous`、`changedFields`、`source` 与 `changed("field")` 宏（如 `changed("status") && previous.status == "ACTIVE" && object.status == "GROUNDED"`）。
- **多副本与防死循环**：事件轮询基于 `automate.partition_cursor` 分区租约，支持多副本水平扩展且严格保持单对象事件顺序；通过 `X-Onto-Causal-Depth` 追踪自动化级联深度，达到 `ONTO_AUTOMATE_MAX_DEPTH` 自动熔断。
- **阈值与时序触发器**：条件从不成立变为成立时触发一次，持续成立期间不重复触发；重启或多副本不会重复或丢失。首次评估只记录现状，不触发。阈值规则的参数引用 `{{pk}}` 或 `{{object.*}}` 时，对集合内每个对象各执行一次，否则只执行一次。时序规则可用 `{{metricValue}}`；`cooldownMinutes` 内再次成立时，等冷却结束后仍成立才触发。时序规则只能读取 HTTP 连接器，主机要在出站白名单或 `ONTO_WEBHOOK_ALLOWED_HOSTS` 里。每次评估会读取该类型的全部对象，对象很多时应调大间隔。
- **按接口触发**：`trigger.event` 与 `trigger.objectSet` 可以用 `interfaceType` 代替 `objectType`，由实现该接口的全部对象类型共同触发。虚拟表（`mode: VIRTUAL`）的数据留在源系统，不参与触发，其他对象类型照常评估；规则列表的 `participatingObjectTypes` 和 `excludedObjectTypes` 写明参与和不参与的对象类型及原因。
- **模拟触发**：`POST /api/v1/ontologies/{ont}/automations/{name}/dry-run` 不执行动作，返回每个对象类型检查和符合的数量，不按调用者的权限过滤；明细最多 25 条，只列调用者能查看的对象，每个有这类对象的类型至少一条，动作参数里受限字段的值置为 null，并列在 `redactedParams`。OMS 带着调用者的身份向 query-service 核对权限，地址是 `ONTO_QUERY_URL`（默认 `http://query-service:8082`）；核对不了时返回 `503 OBJECT_ACCESS_UNAVAILABLE`，不返回结果。
- **故障与重试**：授权服务、本体服务或数据库不可用时，事件留在原位，恢复后继续，同一事件对同一规则只执行一次。动作本身失败则记为 `FAILED` 并进入死信队列。
- **审批**：动作需要审批时，自动化提交审批申请，执行记为 `PENDING_APPROVAL`，通过后以该自动化的身份执行。同一事件重复投递只产生一份申请。
- **函数步骤**：`effects` 里的 `functionCall` 以该自动化的身份 `automate:<名称>` 调用 query-service，和它的动作步骤一致。函数要读的对象和动作所需的关系需要在 OpenFGA 里授权给 `user:automate~<组织>~<名称>`（默认组织为 `default`）；它没有组、角色和标记，读不到带标记或高密级的数据。身份由内置 IAM 签发短期只读令牌，使用外部身份源的部署不能运行函数步骤（`FUNCTION_UNAVAILABLE`）。
- **定时动作**：提交动作时带上 `scheduledAt`，由 automate-service 到时执行；需要审批的，通过后也要等到计划时间，到期前可以撤回。执行时按发起人当时的权限以及对象当时的状态和版本重新检查，账号停用或失去权限时不执行并通知发起人。iam-service 暂时连不上时稍后重试，超过计划时间 24 小时记为 `FAILED`。执行中断的动作和汇总通知在 5 分钟后由其他副本接手，不会重复执行。没有启用 automate-service（`SCHEDULED_ACTIONS_DISABLED`）或内置 IAM（`SCHEDULED_ACTIONS_NEED_IAM`）时，预约被拒绝。
- **多组织**：对每个启用的组织分别运行自动化、管道定时和回写，范围是 `ONTO_ONTOLOGIES` 中该组织自有或共享的本体。非默认组织要求 `ONTO_OMS_TOKEN` 的身份是 `default` 组织的平台管理员。新增或停用组织约 30 秒内生效。
- **写回动作**：设置 `ONTO_TEMPORAL_HOSTPORT` 后，写回动作的工作流投递到和 action-service 相同的任务队列，由 action-service 的 worker 执行，所以 worker 必须在运行。自动化服务最多等 `ONTO_AUTOMATE_SYNC_WAIT`，写回还没结束就把这次执行记为 `PENDING`，最终结果看 `edits.action_run`。不设 `ONTO_TEMPORAL_HOSTPORT` 时，写回动作的执行记为 `FAILED`。本地用 `make run-automate`，需要先 `make run-action`。

## 回写目标（writebackSinks）

本体里的 `writebackSinks` 把某个对象类型的变更发到外部系统：PostgreSQL 或 MySQL 表、Kafka 主题、webhook。由 automate-service 在后台投递，可以运行多个副本，同一本体同一时刻只有一个副本在投递。

- **内容**：按变更顺序发送对象的当前状态，至少一次。数据库目标用主键 upsert；Kafka 和 webhook 带 `X-Onto-Idempotency-Key`（Kafka 为 `idempotency-key` 消息头）供接收方去重。Kafka 消息键是对象主键。
- **起点**：新的目标只发开始投递之后的变更。需要历史数据时，在控制台“补发历史”，或调用 `POST /api/v1/ontologies/{ont}/writeback/sinks/{sink}/backfill`。
- **地址**：数据库和 Kafka 用 `ONTO_SOURCE_<连接器>_DSN`，OMS（手动触发、重放）和 automate-service 都要配置。没有配置时用连接器的 `dsnRef`，这时目标主机还要在出站白名单里。非默认组织只用自己密钥里的地址（`dsnRef: vault://<名称>`），见“Webhook 执行器”下的多组织规则。webhook 的主机始终要在白名单里，URL 不能带模板。
- **不能写平台数据库**：目标库里有平台自己的表时拒绝投递。
- **出错时**：目标不可用（没有配置、连不上、没有权限、表或唯一键不存在、白名单拒绝）时该目标暂停，原因显示在控制台，每 30 秒重试，恢复后从原位置继续，不丢变更。目标拒绝单条变更（例如违反约束、HTTP 4xx）时，这一条进入死信队列，其他变更照常发送；重放时发送对象的当前状态。

## AI 模型、提示词与向量

- **默认用真实模型**：智能体会话、AI 函数、工作流、评测和文档抽取默认调用已配置的模型；没有配置密钥时返回 503。`replay`（固定样例）和脚本化模型只在明确选择时使用。没有指定 Claude 模型时用 `claude-sonnet-5-5`，可用 `ONTO_ANTHROPIC_MODEL` 修改。
- **提示词版本**：控制台里“激活”的版本对所有真实模型调用生效，“停用”后恢复使用本体 YAML 中的提示词。调用时也可以用 `promptVersion` 指定版本，`declared` 表示 YAML 中的提示词。只有智能体管理员能修改、激活和停用。
- **扫描件**：没有文字的 PDF 页面和图片会把原文件发给视觉模型。原文件没有保存时返回 422 `DOCUMENT_CONTENT_MISSING`，需要重新上传。
- **向量**：文档和智能体记忆默认用 `ONTO_EMBEDDING_URL` 指定的向量服务，query-service 和 agent-service 都要配置。`deterministic`（哈希算法）只用于离线测试，要明确选择。两种方式生成的向量不会互相比较，另一种方式生成的内容只能按关键词搜到。
- **获批后执行**：动作获批后始终以申请人的身份和当前权限执行，由内置 IAM 签发 5 分钟有效的令牌。使用外部身份提供方时，需要申请人回来点“执行”。

## 数据漏斗闭环、混合检索与多端 SDK 对齐

- **属性级时间戳合并（`_edited_props` JSONB）**：迁移 `000011` 将 `obj.*._edited_props` 升级为 `{"prop": "<RFC3339>"}` JSONB，`MOST_RECENT_VALUE` 按单属性粒度比较源表时间戳与人工编辑时间，互不误覆盖。
- **统一 `edits.outbox` 变更流**：`action-service` 与 `indexer`（含轮询同步与 Debezium CDC）统一发出携带 `source`、`initialSync`、`op`、`before`、`changedFields`、`causalDepth` 的 `ObjectEdited` 事件。
- **OpenSearch 蓝绿别名演进与 RRF 混合检索**：基于 `mapping_hash` 自动识别新增字段（原地 `_mapping` 升级并回放索引）与破坏性检索变更（新建物理索引并原子切换 `_aliases`）；全文/语义检索支持标量 `where` 下推（带脱敏权限前置校验），新增 `POST /api/v1/ontologies/{ont}/objects/{type}/search/hybrid`（BM25 + k-NN 并发召回与 RRF 融合）。
- **OpenAPI / GraphQL / MCP / 多语言 SDK 全面对齐**：TypeScript、Python、Java SDK 均支持 `textSearch` / `semanticSearch` / `hybridSearch`、`interfaces.<Interface>` 多态查询聚合以及编译期强类型的 `link.where` 目标对象字段校验；GraphQL 网关暴露 `<type>TextSearch|SemanticSearch|HybridSearch` 与 `<iface>Search|Aggregate`（含 `<Iface>Member` 联合类型内联片段）；MCP Server 补齐 `interfaces_search`、`objects_text_search`、`objects_hybrid_search`。

## 组合式图谱语义、两阶段权限下推与零拷贝动作日志

- **共享属性与 `Interfaces v2`（`UNION ALL` 全局排序与聚合）**：新增顶层 `sharedProperties` 复用属性类型、约束与敏感度（规则 `SP001`/`SP002`）；`InterfaceType` 放宽支持非标量属性与接口级 `links` 契约（`IF004`/`IM002`）。`InterfaceSearch` 与 `InterfaceAggregate` 在 PostgreSQL 内编译为参数化跨表 `UNION ALL` 查询，原生支持全局精确 `orderBy` 与跨实现类型 `groupBy` / 加权 `avg`。
- **按调用者裁剪的查询期派生属性（Security-Trimmed `derived`）**：对象类型支持只读 `derived` 属性（1–3 跳单值关系 `select`、一对多/多对多 `aggregate` 指标、行内 `expr` 算术/字符串表达式，含环检测 `OT019` 与写保护 `AT004`）。SQL 编译器自动将目标对象的行级可见性谓词织入关联子查询，并对敏感源字段继承脱敏策略。
- **两阶段 OpenFGA 作用域 SQL 下推与 `visibleToRelation` 动态解锁**：`authz.ScopeResolver` 静态分析 OpenFGA 授权模型与 `authz.tuples`（支持直接属性模板与 1 跳父对象外键关联），仅列举上层作用域实例并编译为关系型 SQL 谓词（`PropIn` / `PKIn` / `EXISTS`），突破 `ListObjects` 1 万 ID 上限；属性支持 `visibleToRelation` 动态关系解锁（`OT018`），并对过滤/排序/聚合自动执行防侧信道 SQL 作用域收窄。
- **零拷贝虚拟 `[Log]` 动作日志对象**：设置 `actionLogs: true`（本体级）或 `actionLog: true`（动作级）后，编译器自动合成只读虚拟对象类型 `<Action>Log`、公共接口 `ActionLog` 及指向被修改实体类型的多对多虚拟关系，零物理冗余表直接查询 `edits.action_run` / `edits.object_edit`，严格执行审计组与发起人可见性。
- **`ObjectSet` 集合代数与 24h TTL 句柄（迁移 `000012`）**：新增 `/api/v1/ontologies/{ont}/objectSets`（`POST` 注册 24h 临时句柄、`GET /{id}`、`POST /search`、`POST /aggregate`），支持递归 JSON AST（`base`、`ref`、`filter`、多跳与接口级 `searchAround`、`union`、`intersect`、`subtract`），并同步暴露至 OpenAPI、TypeScript/Python/Java/Go SDK（`ObjectSetExpr` + `client.objectSets` / `client.object_sets`）、GraphQL 网关（`objectSet` / `objectSetSearch` / `objectSetAggregate`）与 MCP Server（`interfaces_aggregate`、`object_sets_create` / `search` / `aggregate`）。

## Copy-on-Write 推演沙箱、只读 FunctionType、多模态属性与纯 Go 连接器

- **Copy-on-Write `Scenarios` 数据推演沙箱（迁移 `000013`）**：新增 `/api/v1/ontologies/{ont}/scenarios`（`POST` 创建、`GET` 列表/详情、`POST /{id}/propose`、`POST /{id}/commit`、`POST /{id}/upgrade`、`POST /{id}/discard`）与 `X-Onto-Scenario` 请求头。沙箱内执行 Action 拦截全部外部 `WRITEBACK` 与 `SIDE_EFFECT` 副作用，仅写入 `edits.scenario_object_overlay`、`edits.scenario_link_overlay` 与 `edits.scenario_action`；读侧在 SQL 编译期通过 `UNION ALL` Overlay 零拷贝融合基线与沙箱增量，OpenSearch 全文/语义/混合检索自动剔除沙箱已删或失配对象并补齐脏对象匹配；`Commit` 严格校验基线 `_version` 乐观锁（冲突报 `409 STALE_OBJECT`）；当激活本体版本发生变更时默认阻断（非破坏性变更报 `409 SCENARIO_VERSION_CHANGED`，破坏性变更报 `409 SCENARIO_SCHEMA_OUTDATED`），必须由人工在 API / `web/console`（或经 MCP `scenario_upgrade` Elicitation 确认）显式调用 `POST /scenarios/{id}/upgrade` 确认适配至新版本后方可继续，通过后在 Temporal 工作流中按序重放多步写回（失败逆向补偿）并原子提交至主库。
- **只读计算函数（`FunctionType`）与受控 Webhook / 内部 OSDK 代理**：新增顶层 `functionTypes` 元模型（规则 `FT001`–`FT007`，`kind: llm` 的 AI 函数只能使用只读工具；支持标量、`struct`、`geopoint`、`array`、`objectRef<T|@Iface>`、`objectRefList`、`objectSet` 入参与强类型返回）及 `POST /api/v1/ontologies/{ont}/functions/{function}/execute`。TypeScript（`registerQuery`）与 Python（`@query_function`）运行时通过单次回调令牌访问宿主声明式 Webhook 代理（未在 `webhooks:` 白名单声明一律返回 `403 WEBHOOK_NOT_DECLARED`）以及绑定当前调用者身份与 `X-Onto-Scenario` 的内部只读 OSDK 代理。
- **两阶段 S3 附件（`attachment`）与文本抽取向量化**：新增 `POST /attachments/upload`（`staging/{uploader}/{id}` 暂存与 24h 孤儿自动清扫）、`GET /attachments/{id}` 与 `GET /attachments/{id}/download`；Action 提交引用后原子绑定至 `(object_type, pk, property)`，预签名下载 URL 严格受父对象 OpenFGA `viewer` 与属性敏感度脱敏双重门禁保护。`OT008` 扩展支持 `vector(N)` 从 `attachment` 派生（内置纯文本抽取，可选 `ONTO_TEXT_EXTRACTOR_URL` 对接 PDF/OCR）。
- **强类型 `struct` 与原生 PostGIS `geopoint`（迁移 `000014`）**：`struct` 支持最多 3 层强类型 `fields` 嵌套 schema 校验（`OT020`）以及 `where` / `orderBy` / `groupBy` 点号路径下推；开发与 CI 数据库统一为基于官方双架构 `postgres:19` 并安装原生 PGDG PostGIS 3、pgvector 与 pgBackRest 的镜像（`deploy/dev/postgres.Dockerfile`），`geopoint` 列采用原生 PostGIS `GEOGRAPHY(Point, 4326)` 存储并自动创建 GiST 空间索引，支持 `ST_DWithin`（`withinDistance`）、`ST_MakeEnvelope` + `ST_Intersects`（`withinBoundingBox`）及 OpenSearch `geo_distance` / `geo_bounding_box`。
- **成熟纯 Go 生态数据源连接器与 S3 客户端**：`attachment` 与 S3 Parquet 连接器基于官方 `aws-sdk-go-v2/service/s3`（含 SigV4 预签名上传/下载与分页列举）；`indexer` 集成纯 Go 零 CGO 的 **Kafka / Redpanda Debezium CDC 消费者**（`twmb/franz-go` `kgo`/`kadm`，`READ_COMMITTED` 隔离级别与 `indexer.kafka_offset` 原子位点）、**MySQL 连接器**（`go-sql-driver/mysql` + `database/sql` 连接池）与 **S3 Apache Parquet 批同步连接器**（`parquet-go/parquet-go`）。
- **OpenAPI / SDK / GraphQL / MCP 全栈对齐**：OpenAPI、TypeScript/Python/Java/Go SDK（`client.scenarios`、`client.withScenario`、`client.attachments`、`client.functions.<fn>`、空间过滤算子与强类型 `struct`）、GraphQL 网关（`GeoPoint`、强类型 `struct` Object、`FunctionType` Query 字段及 `X-Onto-Scenario` 透传）与 MCP Server（`function_<apiName>` 只读工具与 `X-Onto-Scenario` 透传）全部对齐。

## AIP 双轨沙箱提案协同、确定性子图打包与零代码工作台（web/console）

- **确定性 Token 预算子图打包（`objects_context`）**：`query-service` 新增 `POST /api/v1/ontologies/{ont}/objects/context`，围绕 `1..32` 个锚点对象执行确定性排序 BFS 扩展（`maxHops: 0..3`、`maxTokens: 32..32768`、`maxObjects: 1..200`），严格遵循调用者 OpenFGA `viewer` 行级权限、属性 Clearance + `visibleToRelation` 脱敏、`X-Onto-Scenario` CoW 沙箱视图、已绑定 `attachment` 文本摘录（自动排除脱敏字段）与虚拟 `[Log]` 动作审计摘要，输出结构化节点/边、精确 `RID` 引用清单（`citations`）与不超预算的确定性 Markdown（零内嵌 LLM），并同步暴露至 OpenAPI、TypeScript/Python/Java/Go SDK（`objectsContext` / `objects_context`）、GraphQL 网关（`objectsContext`）与 MCP Server（`objects_context`）。
- **MCP 双轨人机协同沙箱提案工作流**：在保留单步 `action_<apiName>` `elicitation` 确认的同时，MCP Server 新增 `scenario_create`、`scenario_list`、`scenario_apply_action`、`scenario_diff`、`scenario_propose`、`scenario_upgrade` 与 `scenario_discard` 工具组（写类沙箱工具同样强制要求 OAuth `WriteScopes` 与委托双鉴权）：AI Agent 可在隔离 CoW 沙箱中连续规划、试跑并校验多步动作后，既可提交异步 `PENDING_APPROVAL` 提案交由人工在 `web/console` 审批提交，也可通过 `commitNow: true` 发起单次汇总式 MRTR `elicitation/create` 经用户确认后原子重放写回落盘；若本体版本发生演进，必须通过 `scenario_upgrade` 征得人工显式确认。
- **OMS 本体发现、版本对比与统一运行态健康接口**：OMS 新增 `GET /api/v1/ontologies`（发现本组织和共享的本体）、`GET /api/v1/ontologies/{ont}/versions/{v}/diff`（任意两版本语义 Diff 和 `PUB002` 未覆盖的破坏性变更）以及 `GET /api/v1/ontologies/{ont}/ops/status`（一站式聚合 `edits.outbox` 水位、`indexer` 数据源/全文检索/Kafka 位点延迟、`fga-sync` 游标与派生元组数、`automate` 租约分区与失败/防环熔断统计、Temporal 待完成写回/副作用以及活跃/待审批 `Scenarios`）。
- **零代码元数据驱动通用工作台（`web/console`）**：由 OMS `/ontologies`、`/compiled` 与各服务的标准 API 驱动，不硬编码实体或字段名。包括概览、工作台、分析、本体管理、模型设计、管道、软件包、对象浏览、文档集、推演沙箱、智能体、合规、IAM 和平台监控。模型只能在分支里修改，合并后才生效，不能直接改已激活的版本。`make console-dev` 启动开发服务器（默认 `:5174`），`make console-test` 运行测试，`make console-build` 构建。

## 本体分支命令行（ontoctl branch）

分支是 OMS 上的草稿：往分支发布只编译和校验，不改表结构、不切换激活版本；合并时和主干做三方比较，没有冲突才走正常的发布流程（迁移、DDL、激活）。认证方式和 `ontoctl publish` 相同（`ONTO_TOKEN` 或 `ontoctl login` 的令牌；开发环境可用 `--actor`）。

| 命令 | 作用 |
|---|---|
| `ontoctl branch create <name>` | 从主干当前激活版本创建分支 |
| `ontoctl branch list` | 列出分支（最新的在前） |
| `ontoctl branch show <name>` | 分支信息，以及相对主干当前激活版本的变更 |
| `ontoctl branch publish <name> [dir]` | 先本地校验，再把目录里的源文件发布为分支的新版本 |
| `ontoctl branch merge <name>` | 合并回主干并发布；有冲突时列出冲突文件并以退出码 1 结束，什么都不发布 |
| `ontoctl branch delete <name>` | 关闭（放弃）分支，历史版本保留在 OMS 上 |

公共参数：`--oms`（默认 `$ONTO_OMS_URL`）、`--ontology`（默认 `$ONTO_ONTOLOGY`，再默认 `mro`；`publish` 默认取本地本体的 apiName）、`--format text|json`、`--actor`、`--timeout`。

为了支持 `show` 和 `delete`，OMS 新增了两个接口：`GET /api/v1/ontologies/{ont}/branches/{branch}` 和 `DELETE /api/v1/ontologies/{ont}/branches/{branch}`（后者把 OPEN 分支标为 CLOSED，需要 `ONTO_OMS_OWNER_GROUPS` 成员身份；已合并或已关闭的分支返回 409 `BRANCH_NOT_OPEN`）。

## 企业级扩展与 v0.4.0 完整闭环

自 `v0.3.0` 之后，平台已在 `main` 完成全部门槛三与门槛四能力建设（详见 [docs/roadmap.md](docs/roadmap.md) 与 [docs/upgrading.md](docs/upgrading.md)）：

- **独立 DuckDB + Apache Iceberg v2 管道引擎（`pipeline-runner/`）**：唯一使用 CGO 的隔离进程，预置离线 DuckDB 扩展（`--network=none` 可运行），支持可视化 9 种算子、只读 SQL 沙箱、Python `@transform` 容器、数据集分支/回滚/不可变 Time-Travel 及 O(delta) 增量快照消费。
- **变更提案与全局分支（`ontoctl proposal`）**：主干保护策略（`OPTIONAL`/`PROTECTED`）、4 项合并前门禁、禁止自批、锚定评论、覆盖模型/管道/函数/编码规则/Iceberg 的全局 CoW 分支、`global-diff`、三栏冲突解决器与非主干零 DDL 读预览 + Scenario 写隔离。
- **轻量无 K8s 函数托管（`internal/fnhost`、`ontoctl fn`）**：支持 `DockerDriver`（Docker / Rootless Podman 只读非 Root 隔离沙箱）与 `ExternalDriver`，统一 Go（`pkg/functionsdk` + `runtimes/go`）、TypeScript、Python HTTP 协议，支持不可变版本、1% 精度灰度分流、熔断自动回滚与分支绑定晋升。
- **语义与动作内核**：`POST /actionRuns/{id}/undo` 动作撤销、`createOrModifyObject`、`applyBatch(atomic: true)`、永久可保存与共享对象集（`sos_*`）、多数据源融合绑定、对象化关系（`viaObjectType`）与接口多继承 DAG（`extends`）。
- **智能体平台与安全护栏（`ontoctl agent`）**：一等可版本化 `AgentType`、Temporal 持久化工作流（`agent-workflows` 队列，断电/强杀断点自愈）、独立模型评委打分（LLM-as-a-Judge）与在线抽样评测、四层提示词注入防护（直接拦截/间接 Nonce 隔离/污点写降级审批/金丝雀防泄密）。
- **多页面应用搭建与共享分析（`ontoctl quiver`）**：Workshop 多页面导航、服务端聚合通用图表、零 `eval` 声明式事件引擎、可编辑甘特图、应用/页面级服务端权限强裁剪，以及 PostgreSQL 19 租户 RLS 持久化共享 Quiver 看板。
- **全渠道通知与开发者生态（`ontoctl notify` / `sdk` / `package`）**：站内实时 SSE 收件箱、邮件 SMTP / 飞书 / 钉钉加签机器人与 5 级退避投递；按应用裁剪的最小暴露面 SDK 与零依赖 React Hooks（`react-package`）；SemVer v2 资产包依赖拓扑解析、租户仓库与升级回滚。
- **高阶分析检索、同步硬化与业务/AIP 闭环**：`countDistinct`/`percentile`/`dateHistogram`/`range` 聚合、OpenSearch/pgvector 双后端安全裁剪 Facets + 游标翻页 + `ONTO_RERANK_URL` 重排 + CoW 沙箱检索融合；5,000 行分批可续传全量同步与可选 PostgreSQL 逻辑复制实时 WAL CDC；Automate 指数退避重试、阈值 SQL 下推与 PG/MySQL 时序聚合；文档到对象自动抽取流水线、受控 Excel/CSV 批量导入向导、对象级协作评论与 `@提及`、7 层端到端全局血缘图。
- **审计自动冷归档、SCIM 2.0 与双架构交付**：`automate-service` 按租户 Cron 将 4 张不可篡改审计账本按日导出为 S3 Parquet + SHA-256 `manifest.json` 并回读验签，超法定 180 天后受控裁剪并写 `PURGE_ANCHOR`（配套第 40 条告警 `OntologyAuditColdArchiveFailed`）；`iam-service` 提供标准 RFC 7643/7644 `/scim/v2` 目录同步（离职即时吊销全部 Session/RT/PAT）；全栈 10 镜像与离线包均原生支持 `linux/amd64` + `linux/arm64`，`web/console` 全面实现纯简体中文与纯英文双语体验。

## 时态图谱与主数据合并、AIP 飞轮、五语言 OSDK 2.0 与签名资产包（v0.7.0）

在 `v0.6.0`（一线运营门户、高阶分析聚合与 CoW 图谱推演、OOXML/ASR 媒体集、双模国密与 KMS/硬件密码机信封、实时 SIEM 外推）基础上，`v0.7.0` 进一步补齐以下生产级核心闭环（详见 [docs/upgrading.md](docs/upgrading.md) 与 [docs/xinchuang.md](docs/xinchuang.md)）：

- **时态 `asOf` 历史图谱与主数据实体合并/解绑（迁移 `000075`）**：全渠道查询与图谱遍历支持 `asOf`（RFC3339）历史时间点回溯；提供两阶段主数据重复候选发现（Exact / Trigram / Vector）、可逆合并（黄金实体别名重定向与外键关系重连）与一键解绑。
- **MCP 4 版本协议兼容、人机反馈 → EvalSuite 飞轮与管道 `AIP_LOGIC`（迁移 `000076`）**：`mcp-server` 原生兼容 `2025-11-25` / `2025-06-18` / `2025-03-26` / `2024-11-05`；智能体负反馈可一键沉淀为不可变版本化评测集；数据管道新增 `AIP_LOGIC` 结构化推理节点（行级隔离 + 配额计费）。
- **动态级联动作表单与 Workshop 树表/跨应用跳转（规则 `AT021` / `VW013`）**：动作表单支持 `visibleWhen` / `disabledWhen` CEL 动态显隐与禁用、`prefillFunction` 预填与 `optionsSource` 级联联动（`/resolve-form`）；Workshop 新增 `navigateApp`、`openActionDrawer` 与 `tree_table` 层次树形表格。
- **无状态 GraphQL 网关全功能对齐与五语言最小权限 OSDK 2.0（迁移 `000077`）**：`graphql-gateway` 对齐时态查询、高阶聚合、时序公式、图谱与动作变更并支持深度/复杂度守门；TypeScript / React / Python / Java / Go 五语言 OSDK 2.0 严格按 `SDKApplication` 最小权限白名单生成，完整覆盖 `agents` 与 `mediaSets` 且零泄露未授权资产。
- **Compass 8 级文件夹树、全局 `Cmd+K` 跨资产搜索与双轨签名 `.ontopkg.tar.gz`（迁移 `000078`）**：Compass 项目空间支持最多 8 级嵌套、防成环/超深校验与祖先 CBAC Markings/密级单调并集继承；`GET /api/v1/search/catalog` 驱动顶栏 `Cmd+K` 11 类跨资产安全裁剪检索；`.ontopkg.tar.gz` 支持 `ed25519` 与国密 `sm2-sm3`（GM/T 0009）离线签名验签（`ontoctl package keygen|sign|verify`）、`ONTO_PACKAGE_VERIFY_MODE=required`（`403 PACKAGE_SIGNATURE_INVALID`）与零写入只读推广预检（`POST /api/v1/ontologies/{ont}/packages/preflight`）。

## 全量企业级语义、智能体、湖仓与治理能力（v1.3.0 – v1.4.0）

- **细粒度数据保护与跨本体联邦**：属性单元格级动态脱敏（`maskingPolicy`，规则 `OT046`）、物理量纲与单位（`VT004`）、属性写入来源溯源（`/provenance`）、跨对象类型多态混合检索，以及跨本体双向关系与一跳派生属性（`FD003`）。
- **动静合一编排与高阶分析**：`PRE_COMMIT` 同步 Webhook、条件与链式规则、持久化异步批量作业与 REST HMAC 写回对账（`WS003`）；Vertex 安全裁剪图拓扑算法与 Motif 路径匹配、Machinery 跨对象流程挖掘与风险抬升比（Lift Ratio）根因归因、Quiver `forecast`（线性 / Holt-Winters）预测、跨序列互相关与事件叠加。
- **AIP 智能体工程与文档子图抽取**：文档主从多实体子图抽取（`SUBGRAPH` + `applyBatch` `{{$batch.<stepId>}}`）、跨对象语义守恒不变量（`HC006` + `OntologyCrossObjectInvariantViolated`）、随本体版本化发布的一等 `skillTypes`（`SK001`）、联邦只读智能体（`AG002`）、多模型×多 Prompt 评测矩阵、`ask_clarification` 结构化追问与安全裁剪 MCP `resources/subscribe`。
- **ObjectView 360°、参数化水印档案与可组合 Workshop**：受控多页签对象视图（`VW017`）、参数化 `LiveReport` 单对象/批量水印 PDF/ZIP 档案导出（强制 HTTP `428` 与 `audit.read_log` 存证）、可复用 `embedded_module` 子模块（`VW018`）与暂存动作购物车。
- **湖仓增量演进与研发质量门禁**：Iceberg Copy-on-Write `MERGE` 与 `SCD_TYPE_2`（`409 ICEBERG_COMMIT_CONFLICT`）、跨管道事件驱动 DAG（`409 PIPELINE_TRIGGER_CYCLE`）、S3/SFTP 增量文件清单、HyperAuto 启发式关系推断、Schema Drift 一键草稿提案、受控软删物理列空间回收（`ontoctl storage reclaim`，HTTP `428` 存证）、托管函数契约测试第 9 门禁（`FT010` / `ontoctl fn test`）与零副作用 Automate 历史回测。
- **权限复核治理、全渠道通知、FinOps 与双向 GitOps**：组/角色/标记/Cipher 许可到期自动回收与定期权限复核战役（`403 SELF_REVIEW_FORBIDDEN` + `SHA-256`/`SM3` 哈希链存证回执）；企业微信（`WECOM`）与 `HMAC-SHA256`/`HMAC-SM3` 签名通用 `WEBHOOK` 通知渠道；租户级统一 FinOps 归因（`GET /api/v1/finops/summary` / `ontoctl finops summary`）；双向 GitOps 同步（`ontoctl branch pull`/`diff` + `.onto-branch-lock.json` + `409 BRANCH_HEAD_CONFLICT`）与跨环境 `.ontopkg` 推广语义预检（`POST /api/v1/packages/preflight-diff` / `ontoctl package preflight`）。
