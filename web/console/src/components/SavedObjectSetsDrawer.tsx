import { Bookmark, Globe2, Lock, Plus, Search, Share2, Trash2, Users } from "lucide-react";
import { useCallback, useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import {
  createSavedObjectSet,
  deleteSavedObjectSet,
  listSavedObjectSets,
  listSavedObjectSetShares,
  replaceSavedObjectSetShares,
  type SessionConfig,
} from "../api";
import {
  Badge,
  Button,
  Callout,
  Card,
  CardBody,
  CardHeader,
  Drawer,
  EmptyState,
  FieldLabel,
  Input,
  Modal,
  SegmentedControl,
  Select,
  Spinner,
  useToast,
} from "../design-system";
import { getCurrentLocale } from "../i18n";
import { resolveEnumLabel, resolveLabel, translateApiError } from "../i18n/ontology";
import type { CompiledOntology, SavedObjectSet, SavedObjectSetShare } from "../types";

interface SavedObjectSetsDrawerProps {
  open: boolean;
  onClose: () => void;
  ontology: CompiledOntology;
  session: SessionConfig;
  currentObjectType?: string;
  currentAst?: Record<string, unknown> | null;
  currentStaticPks?: string[];
  onLoadSavedSet: (saved: SavedObjectSet) => void;
}

export function SavedObjectSetsDrawer({
  open,
  onClose,
  ontology,
  session,
  currentObjectType,
  currentAst,
  currentStaticPks = [],
  onLoadSavedSet,
}: SavedObjectSetsDrawerProps) {
  const { t } = useTranslation();
  const locale = getCurrentLocale();
  const { toast } = useToast();

  const [items, setItems] = useState<SavedObjectSet[]>([]);
  const [loading, setLoading] = useState(false);
  const [err, setErr] = useState("");
  const [searchQ, setSearchQ] = useState("");
  const [kindFilter, setKindFilter] = useState<"ALL" | "DYNAMIC" | "STATIC">("ALL");

  // Create form state
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [kind, setKind] = useState<"DYNAMIC" | "STATIC">("DYNAMIC");
  const [visibility, setVisibility] = useState<"PRIVATE" | "SHARED" | "ORG">("PRIVATE");
  const [saving, setSaving] = useState(false);

  // Share modal state
  const [shareTarget, setShareTarget] = useState<SavedObjectSet | null>(null);
  const [shares, setShares] = useState<SavedObjectSetShare[]>([]);
  const [shareVis, setShareVis] = useState<"PRIVATE" | "SHARED" | "ORG">("SHARED");
  const [newPrincipalKind, setNewPrincipalKind] = useState<"USER" | "GROUP">("USER");
  const [newPrincipalId, setNewPrincipalId] = useState("");
  const [newRole, setNewRole] = useState<"VIEWER" | "EDITOR" | "OWNER">("VIEWER");
  const [shareBusy, setShareBusy] = useState(false);

  const refresh = useCallback(async () => {
    setLoading(true);
    setErr("");
    try {
      const list = await listSavedObjectSets(session, {
        q: searchQ.trim() || undefined,
        kind: kindFilter === "ALL" ? undefined : kindFilter,
      });
      setItems(list);
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setLoading(false);
    }
  }, [session, searchQ, kindFilter, t]);

  useEffect(() => {
    if (open) {
      void refresh();
    }
  }, [open, refresh]);

  const handleSaveCurrent = async () => {
    if (!name.trim()) return;
    setSaving(true);
    setErr("");
    try {
      const ast = currentAst ?? (currentObjectType ? { base: { objectType: currentObjectType } } : undefined);
      const created = await createSavedObjectSet(session, {
        name: name.trim(),
        description: description.trim() || undefined,
        kind,
        visibility,
        ...(kind === "DYNAMIC"
          ? { objectSet: ast }
          : {
              staticTargetType: currentObjectType,
              staticPks: currentStaticPks,
            }),
      });
      toast(t("savedSets.savedToast", { name: created.name }), { tone: "success" });
      setName("");
      setDescription("");
      void refresh();
    } catch (e) {
      setErr(translateApiError(e, t));
    } finally {
      setSaving(false);
    }
  };

  const handleDelete = async (item: SavedObjectSet) => {
    try {
      await deleteSavedObjectSet(session, item.objectSetId);
      toast(t("savedSets.deletedToast"), { tone: "success" });
      void refresh();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    }
  };

  const openShareModal = async (item: SavedObjectSet) => {
    setShareTarget(item);
    setShareVis(item.visibility);
    setNewPrincipalId("");
    setShareBusy(true);
    try {
      const list = await listSavedObjectSetShares(session, item.objectSetId);
      setShares(list);
    } catch (e) {
      setShares(item.shares ?? []);
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setShareBusy(false);
    }
  };

  const addGrant = () => {
    const pid = newPrincipalId.trim();
    if (!pid) return;
    setShares((prev) => {
      const filtered = prev.filter((s) => !(s.principalKind === newPrincipalKind && s.principalId === pid));
      return [...filtered, { principalKind: newPrincipalKind, principalId: pid, role: newRole }];
    });
    setNewPrincipalId("");
  };

  const saveShares = async () => {
    if (!shareTarget) return;
    setShareBusy(true);
    try {
      await replaceSavedObjectSetShares(session, shareTarget.objectSetId, shares, shareVis);
      toast(t("savedSets.sharesSavedToast"), { tone: "success" });
      setShareTarget(null);
      void refresh();
    } catch (e) {
      toast(translateApiError(e, t), { tone: "danger" });
    } finally {
      setShareBusy(false);
    }
  };

  const visIcon = (v: string) => {
    if (v === "ORG") return <Globe2 size={11} />;
    if (v === "SHARED") return <Users size={11} />;
    return <Lock size={11} />;
  };

  const targetDisplay = (typeName: string) => {
    const ot = ontology.objectTypes?.[typeName];
    if (ot) return resolveLabel(ot, locale, typeName);
    const it = ontology.interfaceTypes?.[typeName];
    if (it) return `@${resolveLabel(it, locale, typeName)}`;
    return typeName;
  };

  return (
    <>
      <Drawer
        open={open}
        onClose={onClose}
        title={t("savedSets.drawerTitle")}
        subtitle={t("savedSets.drawerSubtitle")}
        width={560}
      >
        <div className="flex flex-col gap-4">
          {err && <Callout tone="danger">{err}</Callout>}

          {/* Save current view card */}
          {currentObjectType && (
            <Card>
              <CardHeader
                title={
                  <>
                    <Bookmark size={14} style={{ color: "var(--accent)" }} />
                    {t("savedSets.createSectionTitle")}
                  </>
                }
                action={<Badge tone="blue">{targetDisplay(currentObjectType)}</Badge>}
              />
              <CardBody className="flex flex-col gap-2.5">
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
                  <div>
                    <FieldLabel required>{t("savedSets.nameLabel")}</FieldLabel>
                    <Input
                      value={name}
                      onChange={(e) => setName(e.target.value)}
                      placeholder={t("savedSets.namePlaceholder")}
                      data-testid="saved-set-name-input"
                    />
                  </div>
                  <div>
                    <FieldLabel>{t("savedSets.visibilityLabel")}</FieldLabel>
                    <Select
                      value={visibility}
                      onChange={(e) => setVisibility(e.target.value as "PRIVATE" | "SHARED" | "ORG")}
                    >
                      <option value="PRIVATE">{t("savedSets.visPrivate")}</option>
                      <option value="SHARED">{t("savedSets.visShared")}</option>
                      <option value="ORG">{t("savedSets.visOrg")}</option>
                    </Select>
                  </div>
                </div>
                <div>
                  <FieldLabel>{t("savedSets.kindLabel")}</FieldLabel>
                  <Select value={kind} onChange={(e) => setKind(e.target.value as "DYNAMIC" | "STATIC")}>
                    <option value="DYNAMIC">{t("savedSets.kindDynamic")}</option>
                    <option value="STATIC">
                      {t("savedSets.kindStatic")} ({currentStaticPks.length})
                    </option>
                  </Select>
                </div>
                <div>
                  <FieldLabel>{t("savedSets.descLabel")}</FieldLabel>
                  <Input
                    value={description}
                    onChange={(e) => setDescription(e.target.value)}
                    placeholder={t("savedSets.descPlaceholder")}
                  />
                </div>
                <div className="flex justify-end">
                  <Button
                    size="sm"
                    variant="primary"
                    icon={<Plus size={13} />}
                    loading={saving}
                    disabled={!name.trim()}
                    onClick={() => void handleSaveCurrent()}
                    data-testid="saved-set-create-btn"
                  >
                    {t("savedSets.btnSaveCurrent")}
                  </Button>
                </div>
              </CardBody>
            </Card>
          )}

          {/* Filter & Search bar */}
          <div className="flex items-center gap-2 flex-wrap">
            <div className="flex-1 min-w-[180px] relative">
              <Search
                size={13}
                className="absolute left-2.5 top-1/2 -translate-y-1/2 pointer-events-none"
                style={{ color: "var(--text-muted)" }}
              />
              <Input
                value={searchQ}
                onChange={(e) => setSearchQ(e.target.value)}
                placeholder={t("savedSets.searchPlaceholder")}
                className="pl-8"
              />
            </div>
            <SegmentedControl
              value={kindFilter}
              onChange={setKindFilter}
              options={[
                { value: "ALL", label: t("savedSets.tabAll") },
                { value: "DYNAMIC", label: t("savedSets.tabDynamic") },
                { value: "STATIC", label: t("savedSets.tabStatic") },
              ]}
            />
          </div>

          {/* Saved ObjectSets List */}
          {loading ? (
            <div className="py-10 text-center">
              <Spinner />
            </div>
          ) : items.length === 0 ? (
            <EmptyState title={t("savedSets.emptyTitle")} description={t("savedSets.emptyDesc")} />
          ) : (
            <div className="flex flex-col gap-2.5" data-testid="saved-sets-list">
              {items.map((item) => {
                const isOwner = item.myRole === "OWNER";
                return (
                  <Card key={item.objectSetId} className="p-3.5">
                    <div className="flex items-start justify-between gap-2">
                      <div className="min-w-0">
                        <div className="flex items-center gap-1.5 flex-wrap">
                          <strong className="text-[13.5px] truncate">{item.name}</strong>
                          <Badge tone={item.kind === "STATIC" ? "amber" : "blue"}>
                            {resolveEnumLabel(item.kind, undefined, ontology, locale).label}
                          </Badge>
                          <Badge tone={item.visibility === "ORG" ? "green" : item.visibility === "SHARED" ? "blue" : "neutral"}>
                            <span className="inline-flex items-center gap-1">
                              {visIcon(item.visibility)}
                              {resolveEnumLabel(item.visibility, undefined, ontology, locale).label}
                            </span>
                          </Badge>
                        </div>
                        {item.description && (
                          <p className="text-[12px] mt-1 mb-0" style={{ color: "var(--text-secondary)" }}>
                            {item.description}
                          </p>
                        )}
                        <div className="text-[11.5px] mt-1.5 flex items-center gap-2 flex-wrap" style={{ color: "var(--text-muted)" }}>
                          <span>{targetDisplay(item.resultType)}</span>
                          {item.kind === "STATIC" && (
                            <span>· {t("savedSets.staticCountLabel", { count: item.staticCount ?? item.staticPks?.length ?? 0 })}</span>
                          )}
                          <span>· {item.createdBy}</span>
                          {item.myRole && (
                            <Badge tone="neutral">
                              {resolveEnumLabel(item.myRole, undefined, ontology, locale).label}
                            </Badge>
                          )}
                        </div>
                      </div>
                      <div className="flex items-center gap-1.5 shrink-0">
                        <Button
                          size="xs"
                          variant="primary"
                          onClick={() => {
                            onLoadSavedSet(item);
                            onClose();
                          }}
                        >
                          {t("savedSets.btnLoad")}
                        </Button>
                        {isOwner && (
                          <>
                            <Button
                              size="xs"
                              icon={<Share2 size={12} />}
                              onClick={() => void openShareModal(item)}
                              title={t("savedSets.btnShare")}
                            >
                              {t("savedSets.btnShare")}
                            </Button>
                            <Button
                              size="xs"
                              variant="danger"
                              icon={<Trash2 size={12} />}
                              onClick={() => void handleDelete(item)}
                              title={t("savedSets.btnDelete")}
                            />
                          </>
                        )}
                      </div>
                    </div>
                  </Card>
                );
              })}
            </div>
          )}
        </div>
      </Drawer>

      {/* Share ACL Management Modal */}
      <Modal
        open={Boolean(shareTarget)}
        onClose={() => setShareTarget(null)}
        title={shareTarget ? `${t("savedSets.shareModalTitle")} — ${shareTarget.name}` : t("savedSets.shareModalTitle")}
        width={520}
        footer={
          <>
            <Button onClick={() => setShareTarget(null)} disabled={shareBusy}>
              {t("common.cancel")}
            </Button>
            <Button variant="primary" loading={shareBusy} onClick={() => void saveShares()}>
              {t("savedSets.btnSaveShares")}
            </Button>
          </>
        }
      >
        <div className="flex flex-col gap-3.5">
          <div>
            <FieldLabel>{t("savedSets.visibilityLabel")}</FieldLabel>
            <Select
              value={shareVis}
              onChange={(e) => setShareVis(e.target.value as "PRIVATE" | "SHARED" | "ORG")}
            >
              <option value="PRIVATE">{t("savedSets.visPrivate")}</option>
              <option value="SHARED">{t("savedSets.visShared")}</option>
              <option value="ORG">{t("savedSets.visOrg")}</option>
            </Select>
          </div>

          <div className="grid grid-cols-12 gap-2 items-end">
            <div className="col-span-3">
              <FieldLabel>{t("savedSets.sharePrincipalKind")}</FieldLabel>
              <Select
                value={newPrincipalKind}
                onChange={(e) => setNewPrincipalKind(e.target.value as "USER" | "GROUP")}
              >
                <option value="USER">{t("savedSets.shareKindUser")}</option>
                <option value="GROUP">{t("savedSets.shareKindGroup")}</option>
              </Select>
            </div>
            <div className="col-span-4">
              <FieldLabel>{t("savedSets.sharePrincipalId")}</FieldLabel>
              <Input
                value={newPrincipalId}
                onChange={(e) => setNewPrincipalId(e.target.value)}
                placeholder={t("savedSets.sharePrincipalPlaceholder")}
              />
            </div>
            <div className="col-span-3">
              <FieldLabel>{t("savedSets.shareRole")}</FieldLabel>
              <Select
                value={newRole}
                onChange={(e) => setNewRole(e.target.value as "VIEWER" | "EDITOR" | "OWNER")}
              >
                <option value="VIEWER">{t("savedSets.roleViewer")}</option>
                <option value="EDITOR">{t("savedSets.roleEditor")}</option>
                <option value="OWNER">{t("savedSets.roleOwner")}</option>
              </Select>
            </div>
            <div className="col-span-2">
              <Button size="sm" onClick={addGrant} disabled={!newPrincipalId.trim()}>
                {t("savedSets.btnAddGrant")}
              </Button>
            </div>
          </div>

          <div className="rounded-lg border p-2.5 flex flex-col gap-1.5" style={{ borderColor: "var(--border-subtle)" }}>
            {shares.length === 0 ? (
              <div className="text-[12px] py-2 text-center" style={{ color: "var(--text-muted)" }}>
                {t("savedSets.noShares")}
              </div>
            ) : (
              shares.map((sh) => (
                <div
                  key={`${sh.principalKind}:${sh.principalId}`}
                  className="flex items-center justify-between gap-2 px-2 py-1.5 rounded"
                  style={{ background: "var(--bg-subtle)" }}
                >
                  <div className="flex items-center gap-2 text-[12.5px]">
                    <Badge tone="neutral">
                      {sh.principalKind === "GROUP" ? t("savedSets.shareKindGroup") : t("savedSets.shareKindUser")}
                    </Badge>
                    <span className="font-mono-num font-semibold">{sh.principalId}</span>
                    <Badge tone="blue">{resolveEnumLabel(sh.role, undefined, ontology, locale).label}</Badge>
                  </div>
                  <Button
                    size="xs"
                    variant="danger"
                    icon={<Trash2 size={11} />}
                    onClick={() =>
                      setShares((prev) =>
                        prev.filter((x) => !(x.principalKind === sh.principalKind && x.principalId === sh.principalId)),
                      )
                    }
                  />
                </div>
              ))
            )}
          </div>
        </div>
      </Modal>
    </>
  );
}
