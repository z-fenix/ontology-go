import { useTranslation } from "react-i18next";
import { Badge, Callout, Card, CardHeader, type BadgeTone } from "../design-system";

/** What OpenFGA lacks (GET /api/v1/iam/fga/tuples/outstanding). The counts cover all, the list may be shorter. */
export interface OutstandingRights {
  refused: number;
  removalWaiting: number;
  waiting: number;
  tuples: Array<{
    user: string;
    relation: string;
    object: string;
    store: string;
    state: "REFUSED" | "REMOVAL_WAITING" | "WAITING";
    reason?: string;
  }>;
}

export function countOutstanding(rights: OutstandingRights | null): number {
  return rights ? rights.refused + rights.removalWaiting + rights.waiting : 0;
}

const TONES: Record<OutstandingRights["tuples"][number]["state"], BadgeTone> = {
  REFUSED: "red",
  REMOVAL_WAITING: "red",
  WAITING: "amber",
};

/** Warns that groups, roles and grants shown elsewhere do not work as shown. It is empty while OpenFGA has everything. */
export function OutstandingRightsCard({ rights, loadError }: { rights: OutstandingRights | null; loadError: string }) {
  const { t } = useTranslation();
  if (loadError) {
    return <Callout tone="warning" title={t("iam.outstandingLoadFailed")}>{loadError}</Callout>;
  }
  const total = countOutstanding(rights);
  if (!rights || total === 0) return null;
  return (
    <Card className="overflow-hidden" data-testid="outstanding-rights">
      <CardHeader title={t("iam.outstandingTitle", { count: total })} />
      <div className="px-4 py-3 flex flex-col gap-2">
        {rights.refused > 0 && (
          <Callout tone="danger" title={t("iam.outstandingRefused", { count: rights.refused })}>
            {t("iam.outstandingRefusedHint")}
          </Callout>
        )}
        {rights.removalWaiting > 0 && (
          <Callout tone="danger" title={t("iam.outstandingRemovalWaiting", { count: rights.removalWaiting })}>
            {t("iam.outstandingRemovalWaitingHint")}
          </Callout>
        )}
        {rights.waiting > 0 && (
          <Callout tone="warning" title={t("iam.outstandingWaiting", { count: rights.waiting })}>
            {t("iam.outstandingWaitingHint")}
          </Callout>
        )}
      </div>
      <div className="overflow-x-auto max-h-[360px]">
        <table className="console-table compact">
          <thead>
            <tr>
              <th>{t("iam.outstandingState")}</th>
              <th>User</th>
              <th>Relation</th>
              <th>Object</th>
              <th>{t("iam.outstandingReason")}</th>
            </tr>
          </thead>
          <tbody className="text-[11.5px]">
            {rights.tuples.map((r) => (
              <tr key={`${r.store}|${r.state}|${r.user}|${r.relation}|${r.object}`}>
                <td className="whitespace-nowrap">
                  <Badge tone={TONES[r.state]}>{t(`iam.outstandingState${r.state}`)}</Badge>
                </td>
                <td className="break-all font-mono-num">{r.user}</td>
                <td className="font-mono-num">{r.relation}</td>
                <td className="break-all font-mono-num">{r.object}</td>
                <td>{r.reason}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {rights.tuples.length < total && (
        <div className="px-4 py-2 text-[12px]" style={{ color: "var(--text-muted)" }}>
          {t("iam.outstandingMore", { shown: rights.tuples.length, count: total })}
        </div>
      )}
    </Card>
  );
}
