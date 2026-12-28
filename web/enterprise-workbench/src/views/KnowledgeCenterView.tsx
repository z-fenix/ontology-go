import { useState } from "react";
import { Button, Callout, Drawer, HTMLTable, InputGroup, Intent, Tag } from "../components/LedgerPrimitives";
import { downloadAuthorizedAttachment } from "../api";
import type { KnowledgeBaseProps, KnowledgeEntryProps, ObjectView, Persona } from "../types";

interface Props {
  persona: Persona;
  kbs: ObjectView<KnowledgeBaseProps>[];
  entries: ObjectView<KnowledgeEntryProps>[];
  onNotice: (msg: string, intent?: Intent) => void;
}

export function KnowledgeCenterView({ persona, kbs, entries, onNotice }: Props) {
  const [search, setSearch] = useState("");
  const [selectedKb, setSelectedKb] = useState("ALL");
  const [detailEntry, setDetailEntry] = useState<ObjectView<KnowledgeEntryProps> | null>(null);
  const [sourceCheckMsg, setSourceCheckMsg] = useState<{ text: string; intent: Intent } | null>(null);

  const filtered = entries.filter((e) => {
    const p = e.properties;
    if (selectedKb !== "ALL" && p.kbId !== selectedKb) return false;
    if (search.trim()) {
      const q = search.toLowerCase();
      return (
        p.standardQuestion.toLowerCase().includes(q) ||
        (p.approvedZh ?? "").toLowerCase().includes(q) ||
        (p.approvedEn ?? "").toLowerCase().includes(q) ||
        p.entryId.toLowerCase().includes(q)
      );
    }
    return true;
  });

  async function tryDownloadSource(entry: ObjectView<KnowledgeEntryProps>) {
    setSourceCheckMsg(null);
    const attId = entry.properties.sourceAttachmentId;
    const isRedacted = (entry.__redacted ?? []).includes("sourceAttachmentId");
    if (isRedacted || !attId) {
      const msg = isRedacted
        ? "P02 实时权限拦截生效：当前身份仅具 kb_entry:viewer（可引用核准答案与来源说明），无 can_view_source 原件权限，sourceAttachmentId 已被内核 RESTRICTED 字段级策略自动脱敏，禁止获取 S3 下载地址。"
        : "当前条目未绑定原始底稿文件，或对当前身份不可见。";
      setSourceCheckMsg({ text: msg, intent: Intent.WARNING });
      onNotice(msg, Intent.WARNING);
      return;
    }
    try {
      const dl = await downloadAuthorizedAttachment(persona, attId);
      setSourceCheckMsg({
        text: `已通过 OpenFGA can_view_source + MinIO S3 实时鉴权并下载原件：${dl.filename}（${dl.sizeBytes} bytes）`,
        intent: Intent.SUCCESS,
      });
      onNotice(`已下载生产原件底稿 ${dl.filename}`, Intent.SUCCESS);
    } catch (e) {
      const errText = e instanceof Error ? e.message : String(e);
      setSourceCheckMsg({ text: `实时下载失败或被拦截（P02/T17）：${errText}`, intent: Intent.DANGER });
      onNotice(`下载失败：${errText}`, Intent.DANGER);
    }
  }

  return (
    <div className="ea-scroll">
      <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", marginBottom: 12 }}>
        <div>
          <h3 style={{ margin: 0, fontSize: 16 }}>企业知识中心 (U15 / U16 / K01 / P02)</h3>
          <div className="ea-muted" style={{ fontSize: 12 }}>
            答案引用与生产原始底稿权限分离（P02）：业务经办人可引用核准双语答案与来源摘要，原件底稿受 OpenFGA{" "}
            <span className="ea-mono">can_view_source</span> + <span className="ea-mono">RESTRICTED</span> 独立管控。
          </div>
        </div>
        <InputGroup
          leftIcon="search"
          placeholder="搜索标准问题 / 答案 / 编号..."
          value={search}
          onChange={(e) => setSearch(e.target.value)}
          style={{ width: 250 }}
        />
      </div>

      {/* Knowledge Base Cards */}
      <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(320px, 1fr))", gap: 10, marginBottom: 12 }}>
        {kbs.map((kb) => {
          const p = kb.properties;
          const active = selectedKb === kb.pk;
          return (
            <div
              key={kb.pk}
              className="ea-card"
              style={{
                marginBottom: 0,
                cursor: "pointer",
                borderColor: active ? "#1d5bbf" : undefined,
                background: active ? "#f4f8ff" : "#fff",
              }}
              onClick={() => setSelectedKb(active ? "ALL" : kb.pk)}
            >
              <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center" }}>
                <strong>{p.kbName}</strong>
                <Tag minimal intent={p.tier === "ENTERPRISE" ? Intent.PRIMARY : Intent.SUCCESS}>
                  {p.tier === "ENTERPRISE" ? "企业库" : "部门库"}
                </Tag>
              </div>
              <div className="ea-muted" style={{ fontSize: 11.5, marginTop: 4 }}>
                适用主体：{p.applicableEntities} · 维护人：{p.maintainerId} · 审核人：{p.reviewerId}
              </div>
              <div style={{ fontSize: 11.5, marginTop: 4, color: "#4f5f75" }}>
                可见范围：{p.visibleScope}
              </div>
            </div>
          );
        })}
      </div>

      {/* Knowledge Entries Table */}
      <div className="ea-table-wrap">
        <HTMLTable compact striped interactive>
          <thead>
            <tr>
              <th>编号 / 版本</th>
              <th>标准问题</th>
              <th>主体 / 有效期</th>
              <th>双语状态</th>
              <th>原件底稿访问权限 (P02)</th>
              <th>状态</th>
              <th>详情</th>
            </tr>
          </thead>
          <tbody>
            {filtered.map((e) => {
              const p = e.properties;
              const isRedacted = (e.__redacted ?? []).includes("sourceAttachmentId");
              return (
                <tr key={e.pk} onClick={() => { setDetailEntry(e); setSourceCheckMsg(null); }}>
                  <td className="ea-mono">
                    <strong>{p.entryId}</strong> v{p.versionNumber}
                  </td>
                  <td>
                    <div style={{ fontWeight: 600 }}>{p.standardQuestion}</div>
                    <div className="ea-muted" style={{ fontSize: 11.5 }}>{p.sourceSummary}</div>
                  </td>
                  <td className="ea-mono">
                    <Tag minimal>{p.entityCode}</Tag>
                    <div className="ea-muted" style={{ marginTop: 2 }}>
                      {p.effectiveFrom} ~ {p.effectiveTo}
                    </div>
                  </td>
                  <td>
                    <Tag minimal intent={p.approvedZh ? Intent.SUCCESS : Intent.NONE}>中文</Tag>{" "}
                    <Tag minimal intent={p.approvedEn ? Intent.SUCCESS : Intent.WARNING}>
                      {p.approvedEn ? "英文" : "缺译文"}
                    </Tag>
                  </td>
                  <td>
                    {isRedacted ? (
                      <Tag intent={Intent.WARNING} icon="lock">
                        REDACTED（仅答案可见，原件禁访问）
                      </Tag>
                    ) : p.sourceAttachmentId ? (
                      <Tag intent={Intent.SUCCESS} icon="unlock">
                        已授权下载原件 (MinIO S3)
                      </Tag>
                    ) : (
                      <span className="ea-muted">无绑定原件</span>
                    )}
                  </td>
                  <td>
                    <Tag minimal intent={p.status === "PUBLISHED" ? Intent.SUCCESS : Intent.DANGER}>
                      {p.status}
                    </Tag>
                  </td>
                  <td>
                    <Button small minimal intent={Intent.PRIMARY}>
                      查看 (U16)
                    </Button>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </HTMLTable>
      </div>

      <Drawer
        isOpen={Boolean(detailEntry)}
        onClose={() => setDetailEntry(null)}
        title={detailEntry ? `${detailEntry.properties.entryId} v${detailEntry.properties.versionNumber} · 知识条目详情 (U16 / P02)` : ""}
        size="520px"
      >
        {detailEntry && (
          <div style={{ padding: 16, overflowY: "auto" }}>
            <div style={{ marginBottom: 10, display: "flex", gap: 6, flexWrap: "wrap" }}>
              <Tag intent={detailEntry.properties.status === "PUBLISHED" ? Intent.SUCCESS : Intent.DANGER}>
                {detailEntry.properties.status}
              </Tag>
              <Tag minimal>适用主体：{detailEntry.properties.entityCode}</Tag>
              <Tag minimal>有效期：{detailEntry.properties.effectiveFrom} ~ {detailEntry.properties.effectiveTo}</Tag>
            </div>
            <div className="ea-card">
              <div className="ea-card-title">标准问题</div>
              <div style={{ fontWeight: 600 }}>{detailEntry.properties.standardQuestion}</div>
              {detailEntry.properties.aliases && (
                <div className="ea-muted" style={{ fontSize: 12, marginTop: 4 }}>
                  同义问法：{detailEntry.properties.aliases}
                </div>
              )}
            </div>
            <div className="ea-card">
              <div className="ea-card-title">核准中文口径</div>
              <div>{detailEntry.properties.approvedZh || "（无）"}</div>
            </div>
            <div className="ea-card">
              <div className="ea-card-title">核准英文口径</div>
              <div>{detailEntry.properties.approvedEn || "（暂无核准英文译文，英文问卷将自动留空转人工 T12）"}</div>
            </div>
            <div className="ea-card">
              <div className="ea-card-title">
                <span>来源依据与生产底稿原件权限分离 (P02)</span>
              </div>
              <div style={{ marginBottom: 8 }}>
                <strong>公开来源摘要：</strong>
                {detailEntry.properties.sourceSummary}
              </div>
              <div style={{ marginBottom: 10 }}>
                <strong>原件底稿字段状态：</strong>{" "}
                {(detailEntry.__redacted ?? []).includes("sourceAttachmentId") ? (
                  <Tag intent={Intent.WARNING} icon="lock">
                    REDACTED (RESTRICTED · 需 OpenFGA can_view_source)
                  </Tag>
                ) : detailEntry.properties.sourceAttachmentId ? (
                  <span className="ea-mono">{detailEntry.properties.sourceAttachmentId}</span>
                ) : (
                  <span className="ea-muted">未绑定原件</span>
                )}
              </div>
              <Button
                intent={(detailEntry.__redacted ?? []).includes("sourceAttachmentId") ? Intent.WARNING : Intent.PRIMARY}
                icon={(detailEntry.__redacted ?? []).includes("sourceAttachmentId") ? "lock" : "download"}
                onClick={() => tryDownloadSource(detailEntry)}
              >
                {(detailEntry.__redacted ?? []).includes("sourceAttachmentId")
                  ? "验证 P02 原件下载拦截"
                  : "从 MinIO S3 下载生产原件底稿"}
              </Button>
              {sourceCheckMsg && (
                <Callout intent={sourceCheckMsg.intent} style={{ marginTop: 10, fontSize: 12 }}>
                  {sourceCheckMsg.text}
                </Callout>
              )}
            </div>
          </div>
        )}
      </Drawer>
    </div>
  );
}
