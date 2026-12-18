package spec

// DiagRule describes one diagnostic code (used for SARIF output and documentation).
type DiagRule struct {
	Code        string
	Severity    Severity
	Title       string
	Description string
}

// DiagRules lists every diagnostic code ontoctl and OMS can report, in display order.
var DiagRules = []DiagRule{
	{Code: "G000", Severity: SevError, Title: "读取或解析失败", Description: "文件无法读取，或 YAML 语法错误。"},
	{Code: "G001", Severity: SevError, Title: "缺少或重复的 ontology 定义", Description: "必须恰好有一个 `ontology` 定义。"},
	{Code: "G002", Severity: SevError, Title: "apiName 重复", Description: "同一 kind 下 apiName 必须唯一；属性名在对象类型内唯一。"},
	{Code: "G003", Severity: SevError, Title: "命名不符合规范", Description: "对象类型、值类型用 `^[A-Z][A-Za-z0-9]{1,63}$`；属性、链接、动作用 `^[a-z][A-Za-z0-9]{1,63}$`；本体用 `^[a-z][a-z0-9_]{1,63}$`。"},
	{Code: "G004", Severity: SevError, Title: "保留的属性名", Description: "以 `_` 开头的名字留给系统列。"},
	{Code: "G005", Severity: SevError, Title: "结构错误或未知字段", Description: "字段类型不对，或出现了未知字段（拼写错误不会被静默忽略）。"},
	{Code: "G006", Severity: SevError, Title: "顶层 kind 不唯一", Description: "每个文件只能有一个顶层 kind 键。"},
	{Code: "G007", Severity: SevError, Title: "未知的顶层 kind", Description: "顶层键必须是 ontology、codeRule、codeRules、valueTypes、sharedProperties、objectType、objectTypes、interfaceType、interfaceTypes、linkTypes、actionType、actionTypes、functionType、functionTypes、automationType、automationTypes、webhooks、migrations 之一。"},
	{Code: "VT001", Severity: SevError, Title: "值类型的 baseType 非法", Description: "baseType 必须是标量类型。"},
	{Code: "VT002", Severity: SevError, Title: "约束与类型不匹配", Description: "regex 和长度只用于 string，min/max 只用于数值和时间类型，enum 只用于 string 和 integer。"},
	{Code: "VT003", Severity: SevError, Title: "正则表达式无法编译", Description: "regex 必须能被 Go RE2 编译。"},
	{Code: "OT001", Severity: SevError, Title: "主键非法", Description: "primaryKey 必须是已声明的 string、uuid、integer 或 long 属性，且 required。"},
	{Code: "OT002", Severity: SevError, Title: "titleProperty 非法", Description: "titleProperty 必须是已声明的属性。"},
	{Code: "OT003", Severity: SevError, Title: "valueType 引用错误", Description: "属性引用的值类型必须存在，且 baseType 与属性类型一致。"},
	{Code: "OT004", Severity: SevError, Title: "属性过多", Description: "单个对象类型最多 500 个属性。"},
	{Code: "OT005", Severity: SevError, Title: "datasource 的 connector 未声明", Description: "datasource.connector 必须在 ontology.connectors 中声明。"},
	{Code: "OT006", Severity: SevError, Title: "冲突策略缺少时间戳列", Description: "MOST_RECENT_VALUE 需要 timestampColumn。"},
	{Code: "OT007", Severity: SevError, Title: "物理列名冲突", Description: "两个属性不能映射到同一个物理列。"},
	{Code: "OT008", Severity: SevError, Title: "derivedFrom 非法", Description: "derivedFrom 只能用于 vector 属性，并指向同一对象类型的 string 或 attachment 属性。"},
	{Code: "OT009", Severity: SevWarning, Title: "对象类型没有 datasource", Description: "这种对象只能由动作创建。"},
	{Code: "OT010", Severity: SevError, Title: "authz 模板引用了未知属性", Description: "authz.tuples 的模板只能引用已声明的属性。"},
	{Code: "OT011", Severity: SevError, Title: "属性类型非法", Description: "无法解析属性的 type。"},
	{Code: "OT012", Severity: SevError, Title: "sensitivity 非法", Description: "sensitivity 必须是 PUBLIC、INTERNAL、CONFIDENTIAL、RESTRICTED 之一。"},
	{Code: "OT013", Severity: SevError, Title: "properties 为空", Description: "properties 必须是非空映射。"},
	{Code: "OT015", Severity: SevError, Title: "columnMapping 引用了未知属性", Description: "datasource.columnMapping 的键必须是已声明的属性。"},
	{Code: "OT016", Severity: SevError, Title: "pkReuse 非法", Description: "pkReuse 必须是 allow 或 forbid。"},
	{Code: "OT017", Severity: SevError, Title: "search.textFields 非法", Description: "textFields 的每一项必须是本类型已声明的字符串属性，敏感度不超过 INTERNAL，且 search.enabled 为 true。"},
	{Code: "OT018", Severity: SevError, Title: "visibleToRelation 非法", Description: "visibleToRelation 只能声明在配置了 authz 的对象类型属性上，且关系名非空。"},
	{Code: "OT019", Severity: SevError, Title: "derived 派生属性非法", Description: "derived 必须恰好指定 select、aggregate 或 expr 之一，不能作为主键或 required，引用的链接与源属性类型必须匹配且无循环依赖。"},
	{Code: "OT020", Severity: SevError, Title: "struct 字段定义非法", Description: "fields 只能声明在 type: struct 的属性或函数参数/返回值上，字段名必须符合成员命名规则、类型合法且嵌套不超过 3 层。"},
	{Code: "OT026", Severity: SevError, Title: "markings 安全标签格式非法", Description: "markings 项必须符合 CATEGORY:NAME 格式，且 CATEGORY 必须是 CLASSIFICATION、COMPARTMENT、EXPORT_CONTROL 或 ORGANIZATION。"},
	{Code: "OT027", Severity: SevError, Title: "tenantScope 非法", Description: "tenantScope 必须是 TENANT_ISOLATED（默认）或 SHARED。"},
	{Code: "LT001", Severity: SevError, Title: "链接端点的对象类型不存在", Description: "链接两端的对象类型必须存在。"},
	{Code: "LT002", Severity: SevError, Title: "导航名冲突", Description: "链接两端的 apiName 不能与端点对象的属性名或其他导航名冲突。"},
	{Code: "LT003", Severity: SevError, Title: "链接实现方式非法", Description: "foreignKey 和 joinTable 必须二选一；多对多必须用 joinTable。"},
	{Code: "LT004", Severity: SevError, Title: "外键属性非法", Description: "foreignKey.property 必须在 `on` 指定的对象上存在，类型与对端主键一致。"},
	{Code: "LT005", Severity: SevError, Title: "joinTable 的 connector 未声明", Description: "joinTable.connector 必须在 ontology.connectors 中声明。"},
	{Code: "LT006", Severity: SevError, Title: "链接边属性非法", Description: "边属性只能声明在 joinTable 多对多链接上，不支持 vector 类型，且列名不得冲突。"},
	{Code: "HC001", Severity: SevError, Title: "数据新鲜度质检配置非法", Description: "healthChecks.freshness.maxSyncLagMinutes 必须大于 0 且 severity 合法。"},
	{Code: "HC002", Severity: SevError, Title: "数据完整性质检配置非法", Description: "healthChecks.completeness 引用的属性必须是存储列，maxNullRatio 必须在 [0, 1] 之间。"},
	{Code: "HC003", Severity: SevError, Title: "引用完整性质检配置非法", Description: "healthChecks.referentialIntegrity 必须引用当前对象类型上的外键链接或外键属性。"},
	{Code: "HC004", Severity: SevError, Title: "数据唯一性质检配置非法", Description: "healthChecks.uniqueness 引用的属性必须是当前对象类型的已声明存储列。"},
	{Code: "AT001", Severity: SevError, Title: "规则和函数必须二选一", Description: "动作类型必须恰好有 rules 或 function 之一。"},
	{Code: "AT002", Severity: SevError, Title: "参数类型非法", Description: "参数类型必须是标量、objectRef<T> 或 objectRefList<T>，且 T 存在。"},
	{Code: "AT003", Severity: SevError, Title: "CEL 表达式无效", Description: "每条 submissionCriteria 都必须能编译且返回 bool。"},
	{Code: "AT004", Severity: SevError, Title: "规则或副作用非法", Description: "Set 中的属性必须存在且类型匹配；副作用必须是 webhook 或 notifyTo。"},
	{Code: "AT005", Severity: SevError, Title: "编辑目标不是对象参数", Description: "modifyObject 和 deleteObject 的 object 必须引用 objectRef 参数。"},
	{Code: "AT006", Severity: SevError, Title: "createObject 缺少必填属性", Description: "createObject 必须给主键和所有 required 属性赋值。"},
	{Code: "AT007", Severity: SevError, Title: "webhook 不存在", Description: "副作用引用的 webhook 必须已定义。"},
	{Code: "AT008", Severity: SevError, Title: "WRITEBACK webhook 过多", Description: "每个动作类型最多一个 WRITEBACK webhook。"},
	{Code: "AT009", Severity: SevError, Title: "权限配置非法", Description: "permission.on 必须引用 objectRef 参数，且该对象类型配置了 authz。"},
	{Code: "AT010", Severity: SevWarning, Title: "暴露给 Agent 的动作缺少说明", Description: "ai.exposeToAgents=true 时应填写 description。"},
	{Code: "AT011", Severity: SevError, Title: "多跳关系访问非法", Description: "多跳访问只能经过单值导航，且不超过 3 跳。"},
	{Code: "AT012", Severity: SevError, Title: "动作审批策略非法", Description: "approval.when 必须是合法的布尔 CEL 表达式，且每个审批阶段必须配置审批人组或 OpenFGA 关系。"},
	{Code: "AT013", Severity: SevError, Title: "动作参数动态表单规则非法", Description: "参数 visibleWhen 必须是合法布尔 CEL 表达式，optionsFrom 引用的目标对象类型及字段必须存在。"},
	{Code: "WH001", Severity: SevError, Title: "webhook 模板括号不配对", Description: "URL 和 body 中的 {{ }} 必须成对出现。"},
	{Code: "WH002", Severity: SevError, Title: "secretRef 前缀非法", Description: "auth.secretRef 必须以 vault:// 或 env:// 开头。"},
	{Code: "MG001", Severity: SevError, Title: "迁移与本体不一致", Description: "迁移引用的对象类型或属性不存在，或与当前版本到新版本的变化不符（发布时还会对照当前激活版本检查）。"},
	{Code: "MG002", Severity: SevWarning, Title: "迁移已经执行过", Description: "当前激活版本已经包含这个变化，可以从源文件里删掉这条迁移。"},
	{Code: "MG003", Severity: SevWarning, Title: "重命名后源列变了", Description: "重命名的属性按新名字推导源表列名；源表没改列名时需要补 columnMapping。"},
	{Code: "SCH001", Severity: SevError, Title: "不符合 JSON Schema", Description: "文件结构不符合 schemas/ 下的 JSON Schema（ontoctl validate --schema）。"},
	{Code: "IF001", Severity: SevError, Title: "接口类型重复或命名非法", Description: "interfaceType 的 apiName 必须唯一，并匹配对象类型命名规则。"},
	{Code: "IF002", Severity: SevError, Title: "接口属性非法", Description: "接口属性必须是有效属性类型（标量、array、geopoint、attachment 或 struct）；不能是 objectRef 或 vector，也不能带 derivedFrom 或 derived。"},
	{Code: "IF003", Severity: SevWarning, Title: "接口没有属性", Description: "没有属性也没有关系的接口无法用于筛选，可能是遗漏了 properties。"},
	{Code: "IF004", Severity: SevError, Title: "接口关系契约非法", Description: "interfaceType.links 的 apiName 必须唯一且符合成员命名规则，cardinality 必须是 ONE 或 MANY，target 必须是已声明的对象类型或 @<InterfaceType>。"},
	{Code: "IM001", Severity: SevError, Title: "implements 引用了未知接口", Description: "对象类型的 implements 列表中的名字必须是已声明的 interfaceType。"},
	{Code: "IM002", Severity: SevError, Title: "对象类型未满足接口契约", Description: "对象类型必须为接口的每个属性提供同名、同类型的属性（必填时也必须必填），并为接口的每个关系提供同名、同基数且目标兼容的链接。"},
	{Code: "SP001", Severity: SevError, Title: "共享属性定义非法", Description: "sharedProperties 的 apiName 必须唯一且符合属性命名规则，type 必须合法且非 vector。"},
	{Code: "SP002", Severity: SevError, Title: "sharedProperty 引用非法", Description: "属性引用的 sharedProperty 必须已定义，且若同时填写 type 或 valueType 必须与共享属性一致。"},
	{Code: "AU001", Severity: SevError, Title: "触发条件非法", Description: "trigger 必须恰好有 event、schedule、objectSet 或 timeseries 之一。"},
	{Code: "AU002", Severity: SevError, Title: "event 触发器非法", Description: "event.objectType 必须存在，event.on 必须是 CREATE、MODIFY 或 DELETE 之一，event.sources（如果填写）必须是非空的 ACTION/DATASOURCE 列表。"},
	{Code: "AU003", Severity: SevError, Title: "schedule 非法", Description: "schedule.cron 必须是合法的 5 段 cron 表达式，schedule.timezone（如果填写）必须是已知的 IANA 时区名。"},
	{Code: "AU004", Severity: SevError, Title: "action 引用了未知动作类型", Description: "automationType.action.type 必须是已声明的 actionType。"},
	{Code: "AU005", Severity: SevError, Title: "参数模板括号不配对", Description: "action.parameters 和 event.condition 中的 {{ }} 必须成对出现（真正的变量名和 CEL 语法只在 internal/automate 运行时检查）。"},
	{Code: "FT001", Severity: SevError, Title: "函数类型定义非法", Description: "functionType 的 apiName 必须唯一且符合成员命名规则，必须指定合法的 function(runtime, ref)。"},
	{Code: "FT002", Severity: SevError, Title: "函数参数类型非法", Description: "functionType 参数类型必须是有效值类型、objectRef<T/@I>、objectRefList<T/@I> 或 objectSet<T/@I>，且目标类型存在。"},
	{Code: "FT003", Severity: SevError, Title: "函数返回类型非法", Description: "functionType.output 必须存在，且类型是有效值类型、objectRef<T/@I> 或 objectRefList<T/@I>。"},
	{Code: "CR001", Severity: SevError, Title: "编码规则定义非法", Description: "codeRule 的 apiName、resetPolicy、timezone 与 segments 定义必须合法。"},
	{Code: "CR002", Severity: SevError, Title: "编码规则引用非法", Description: "属性或主键策略引用的 codeRule 必须已声明且属性类型为 string。"},
	{Code: "FT004", Severity: SevError, Title: "函数声明的 webhook 不存在", Description: "functionType 引用的每个出网 webhook 都必须在 webhooks 中定义。"},
	{Code: "FT005", Severity: SevWarning, Title: "暴露给 Agent 的函数缺少说明", Description: "functionType 的 ai.exposeToAgents=true 时应填写 description。"},
	{Code: "FT006", Severity: SevError, Title: "AIP Logic (llm) 函数配置非法", Description: "kind=llm 的 functionType 必须提供 llm.prompt.template，且不能与 function/expression 同时存在。"},
	{Code: "FT007", Severity: SevError, Title: "AIP Logic 严禁声明写操作工具", Description: "AIP Logic 是严格只读推理函数，llm.allowedTools 仅允许只读本体工具白名单，禁止调用任何写动作或沙箱修改工具。"},
	{Code: "OT028", Severity: SevError, Title: "虚拟表数据源配置非法", Description: "datasource.mode 必须为 MATERIALIZED 或 VIRTUAL；VIRTUAL 模式仅支持 postgres、mysql 或 rest 连接器。"},
	{Code: "OT029", Severity: SevError, Title: "时序属性联邦配置非法", Description: "timeseries 配置仅适用于 type=timeseries 属性，且引用的 connector 或 functionRef 必须已声明。"},
	{Code: "VW001", Severity: SevError, Title: "视图或工作台应用定义非法", Description: "objectView / workshopApp 的 apiName 必须唯一且符合成员命名规范，objectView.objectType 必须存在。"},
	{Code: "VW002", Severity: SevError, Title: "ObjectView 引用了未知本体资产", Description: "objectView 中引用的属性、关联关系、动作类型或时序属性必须在目标对象类型上真实存在。"},
	{Code: "VW003", Severity: SevError, Title: "WorkshopApp 组件绑定了未知资产或变量", Description: "workshopApp 组件引用的变量、对象类型、属性、动作或参数绑定必须已在当前应用或本体中声明。"},
	{Code: "VW004", Severity: SevError, Title: "WorkshopApp 变量或组件配置非法", Description: "workshopApp 的变量名与组件 ID 必须唯一，且组件 kind 与变量 kind 必须是支持的枚举值。"},
	{Code: "OT030", Severity: SevError, Title: "管道变换 SQL 或 Schema Drift 策略非法", Description: "datasource.transformSql 必须是单条只读 SELECT/CTE 查询且禁止 DML/DDL；schemaDriftPolicy 必须为 WARN、BLOCK 或 IGNORE。"},
	{Code: "WS001", Severity: SevError, Title: "Writeback Sink 定义非法", Description: "writebackSink 必须具有唯一的 apiName，精确指定 connector 或 webhook 之一，并提供必填目标表或主题及合法操作列表。"},
	{Code: "WS002", Severity: SevError, Title: "Writeback Sink 引用了未知本体资产", Description: "writebackSink 引用的 objectType、connector、webhook 或 columnMapping 属性必须在本体中已声明且类型受支持。"},
	{Code: "AU006", Severity: SevError, Title: "ObjectSet 集合触发器配置非法", Description: "trigger.objectSet 必须引用已存在的 objectType、合法的 mode（ADDED/REMOVED/THRESHOLD），且 THRESHOLD 模式必须提供 thresholdOp 与 thresholdValue。"},
	{Code: "AU007", Severity: SevError, Title: "时序阈值触发器配置非法", Description: "trigger.timeseries 必须引用已存在对象类型上的 timeseries 属性，并提供合法的 agg 与比较运算符 op。"},
}

// DiagRuleFor returns the rule for code, or a generic entry for codes not in DiagRules.
func DiagRuleFor(code string) DiagRule {
	for _, r := range DiagRules {
		if r.Code == code {
			return r
		}
	}
	return DiagRule{Code: code, Severity: SevError, Title: code, Description: code}
}
