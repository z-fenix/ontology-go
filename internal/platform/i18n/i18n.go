// Package i18n provides Accept-Language locale negotiation and standard bilingual error localization
// across all platform HTTP services (OMS, Query, Action, IAM, Workbench, Agent).
package i18n

import (
	"net/http"
	"strings"

	"golang.org/x/text/language"
)

const (
	LocaleZH = "zh-CN"
	LocaleEN = "en-US"
)

var matcher = language.NewMatcher([]language.Tag{
	language.SimplifiedChinese, // index 0 (default when matched or ambiguous zh)
	language.AmericanEnglish,   // index 1
})

// LocaleFromRequest resolves the caller's preferred locale ("zh-CN" or "en-US").
// Returns ("", false) when neither ?lang= nor Accept-Language was provided by the caller.
func LocaleFromRequest(r *http.Request) (locale string, explicit bool) {
	if r == nil {
		return LocaleZH, false
	}
	if q := strings.TrimSpace(r.URL.Query().Get("lang")); q != "" {
		return NormalizeLocale(q), true
	}
	hdr := strings.TrimSpace(r.Header.Get("Accept-Language"))
	if hdr == "" {
		return LocaleZH, false
	}
	tags, _, err := language.ParseAcceptLanguage(hdr)
	if err != nil || len(tags) == 0 {
		return NormalizeLocale(hdr), true
	}
	_, idx, _ := matcher.Match(tags...)
	if idx == 1 {
		return LocaleEN, true
	}
	return LocaleZH, true
}

// NormalizeLocale maps common language tags ("zh", "zh-Hans", "en", "en-GB") onto "zh-CN" or "en-US".
func NormalizeLocale(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if strings.HasPrefix(s, "en") {
		return LocaleEN
	}
	return LocaleZH
}

type localizedErr struct {
	zh string
	en string
}

var errorCatalog = map[string]localizedErr{
	"UNAUTHENTICATED":                 {zh: "未登录或身份凭证已失效，请重新登录", en: "Authentication required or session expired"},
	"PERMISSION_DENIED":               {zh: "权限不足，无法执行此操作", en: "Permission denied for this operation"},
	"NOT_FOUND":                       {zh: "请求的资源不存在", en: "Requested resource not found"},
	"INVALID_BODY":                    {zh: "请求体 JSON 格式不合法", en: "Invalid JSON request body"},
	"INVALID_QUERY":                   {zh: "查询参数不合法", en: "Invalid query parameters"},
	"INVALID_VERSION":                 {zh: "本体版本号必须为有效整数", en: "Ontology version must be a valid integer"},
	"VALIDATION_FAILED":               {zh: "本体定义校验失败，请检查诊断信息", en: "Ontology validation failed"},
	"EDIT_VALIDATION_FAILED":          {zh: "对象变更校验未通过", en: "Object edit validation failed"},
	"SUBMISSION_CRITERIA_FAILED":      {zh: "动作提交前置条件未满足", en: "Action submission criteria not satisfied"},
	"OBJECT_NOT_FOUND":                {zh: "目标对象不存在或当前账号无可见权限", en: "Target object not found or not visible"},
	"ACTION_TYPE_NOT_FOUND":           {zh: "未找到指定的动作类型", en: "Action type not found"},
	"STALE_OBJECT":                    {zh: "对象已被并发修改（版本冲突），请刷新后重试", en: "Object was modified concurrently; refresh and retry"},
	"PK_REUSE_FORBIDDEN":              {zh: "该对象类型禁止复用已删除对象的主键", en: "Reusing the primary key of a deleted object is forbidden"},
	"IDEMPOTENCY_KEY_REUSED":          {zh: "幂等键已用于参数或计划时间不同的请求", en: "Idempotency key was already used with different parameters or another time"},
	"ACTION_RUN_FAILED":               {zh: "该幂等键对应的历史动作已失败或已撤回，请更换幂等键重试", en: "The earlier action for this idempotency key failed or was withdrawn"},
	"TOO_MANY_EDITS":                  {zh: "单次动作修改的对象数量超出上限", en: "Action edits exceed the maximum object limit"},
	"ONTOLOGY_NOT_FOUND":              {zh: "未找到指定的本体或版本", en: "Ontology or version not found"},
	"ONTOLOGY_UNAVAILABLE":            {zh: "当前本体暂无已激活版本", en: "No active ontology version available"},
	"ONTOLOGY_MISMATCH":               {zh: "请求路径中的本体名称与编译结果不一致", en: "Ontology name in path does not match compiled spec"},
	"AUTHZ_UNAVAILABLE":               {zh: "权限引擎（OpenFGA）暂不可用", en: "Authorization service temporarily unavailable"},
	"FUNCTION_NOT_REGISTERED":         {zh: "目标函数尚未注册", en: "Target function is not registered"},
	"FUNCTION_RUNTIME_UNAVAILABLE":    {zh: "目标函数运行时服务未就绪", en: "Function runtime service unavailable"},
	"FUNCTION_FAILED":                 {zh: "外部函数执行失败", en: "External function execution failed"},
	"WRITEBACK_NOT_SUPPORTED":         {zh: "当前未配置外部回写工作流调度器", en: "Write-back workflow dispatcher is not configured"},
	"WRITEBACK_FAILED":                {zh: "外部系统回写失败", en: "External system write-back failed"},
	"SCENARIO_NOT_FOUND":              {zh: "沙箱场景不存在或无权访问", en: "Scenario not found or inaccessible"},
	"SCENARIO_NOT_OPEN":               {zh: "当前沙箱不处于可编辑状态（OPEN）", en: "Scenario is not open for edits"},
	"SCENARIO_STATE_CONFLICT":         {zh: "沙箱当前状态不允许执行该操作", en: "Scenario state does not permit this operation"},
	"SCENARIO_SCHEMA_OUTDATED":        {zh: "本体模型发生破坏性变更，当前沙箱已过期失效", en: "Scenario is outdated due to breaking ontology schema changes"},
	"SCENARIO_VERSION_CHANGED":        {zh: "本体已升级至新版本，需先由人工确认适配升级后再继续操作", en: "Ontology version changed; explicit user confirmation is required to upgrade the scenario"},
	"AGENT_COMMIT_FORBIDDEN":          {zh: "AI 智能体禁止直接提交沙箱，请提交审批（Propose）由人工确认", en: "AI agents must propose scenarios for human approval rather than committing directly"},
	"AGENT_UPGRADE_FORBIDDEN":         {zh: "沙箱本体版本升级需由人工显式确认", en: "Scenario version upgrade requires explicit human confirmation"},
	"CODE_RULE_NOT_FOUND":             {zh: "未找到指定的业务编码规则", en: "Business code rule not found"},
	"CODE_RULE_DISABLED":              {zh: "该业务编码规则已停用", en: "Business code rule is disabled"},
	"INVALID_CODE_RULE":               {zh: "业务编码规则配置不合法", en: "Invalid business code rule configuration"},
	"PUB002":                          {zh: "检测到破坏性模型变更，需声明对应迁移规则", en: "Breaking schema changes require declared migrations"},
	"COLUMN_TYPE_CONFLICT":            {zh: "存储表里已有同名但类型不同的列，请为这些属性换一个 apiName 或类型", en: "The storage table already has a column of this name with a different type; use another apiName or type for the property"},
	"MG001":                           {zh: "声明的迁移规则与当前激活版本差异不匹配", en: "Declared migrations do not match changes from the active version"},
	"MIGRATION_CHANGED":               {zh: "这条迁移已经执行过，修改后不会再次执行；需要再转换一次时，请换一个 id", en: "This migration has already run; give it another id to run it with its new content"},
	"MIGRATION_CONFIRMATION_REQUIRED": {zh: "dropAllEdits 将永久清除用户编辑，需显式确认", en: "Explicit confirmation is required for dropAllEdits migration"},
	"ROLLBACK_INCOMPATIBLE":           {zh: "目标历史版本与当前物理表结构不兼容，无法回滚", en: "Target version is incompatible with the current physical schema"},
	"INVALID_CREDENTIALS":             {zh: "用户名或密码不正确", en: "Invalid username or password"},
	"MFA_REQUIRED":                    {zh: "当前账号已开启多因素认证，请输入动态验证码", en: "Multi-factor authentication code is required"},
	"MFA_ENROLLMENT_REQUIRED":         {zh: "组织要求启用多因素认证，请先绑定动态验证码", en: "Your organization requires two-factor authentication; enroll to continue"},
	"MFA_ALREADY_ENABLED":             {zh: "已启用多因素认证，更换前请先停用", en: "Two-factor authentication is already enabled; disable it first to replace it"},
	"INVALID_MFA_CODE":                {zh: "6 位 TOTP 验证码或恢复码校验失败", en: "6-digit TOTP verification failed"},
	"ACCOUNT_LOCKED":                  {zh: "账号已锁定，请联系管理员解锁", en: "Account is locked; contact an administrator"},
	"ACCOUNT_DISABLED":                {zh: "账号已停用，无法登录", en: "Account is disabled"},
	"IAM_ADMIN_REQUIRED":              {zh: "需要平台管理员权限或 OpenFGA 组织管理授权", en: "Platform admin role or OpenFGA organization admin grant required"},
	"INVALID_PASSWORD":                {zh: "当前密码不正确", en: "Current password does not match"},
	"WEAK_PASSWORD":                   {zh: "新密码不符合复杂度策略（至少 8 位且包含数字）", en: "Password does not meet complexity policy"},
	"INVALID_USER_CODE":               {zh: "设备授权码无效或已过期", en: "Device code is invalid or expired"},
	"DEMO_LOGIN_DISABLED":             {zh: "当前组织策略已关闭演示快登", en: "Demo quick-login is disabled by organization policy"},
	"IMPERSONATION_DENIED":            {zh: "仅平台管理员或演示模式组织可切换身份", en: "Only platform admins or demo-mode organizations may switch identity"},
	"USER_NOT_FOUND":                  {zh: "目标用户不存在或已停用", en: "Target user not found or disabled"},
	"INVALID_PAT":                     {zh: "个人访问令牌（PAT）无效或已吊销", en: "Personal access token is invalid or revoked"},
	"FEDERATION_LINK_REQUIRED":        {zh: "用户名或邮箱已属于一个本地账号，请先登录该账号并关联此身份源，或联系管理员关联", en: "This username or email belongs to an existing account; link the identity first"},
	"IDENTITY_ALREADY_LINKED":         {zh: "该外部身份已关联到另一个账号", en: "This external identity is already linked to another account"},
	"REAUTHENTICATION_FAILED":         {zh: "身份再次验证失败，密码或验证码不正确", en: "Re-authentication failed"},
	"SELF_APPROVAL_FORBIDDEN":         {zh: "不能审批自己提交的申请，请由其他审批人处理", en: "You cannot decide your own request; another approver must"},
	"OUTSIDE_ORGANIZATION":            {zh: "该资源属于其他组织，无权访问", en: "This resource belongs to another organization"},
	"RATE_LIMITED":                    {zh: "请求过于频繁，请稍后重试", en: "Rate limit exceeded; please retry later"},
	"INTERNAL":                        {zh: "服务内部错误，请稍后重试或查看服务日志", en: "Internal server error"},
}

// LocalizeError returns a localized user-facing message for errorCode under locale.
// If errorCode is unknown or locale is English with an existing detailed fallback, fallback is returned.
func LocalizeError(locale, errorCode, fallback string) string {
	entry, ok := errorCatalog[errorCode]
	if !ok {
		return fallback
	}
	if NormalizeLocale(locale) == LocaleEN {
		if fallback != "" {
			return fallback
		}
		return entry.en
	}
	return entry.zh
}
