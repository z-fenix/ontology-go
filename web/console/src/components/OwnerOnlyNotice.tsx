import { Lock } from "lucide-react";
import { useTranslation } from "react-i18next";
import { EmptyState } from "../design-system";

/** Stands in for a list that the server shows to ontology owners only. */
export function OwnerOnlyNotice() {
  const { t } = useTranslation();
  return (
    <div data-testid="owner-only-notice">
      <EmptyState icon={<Lock size={20} />} title={t("common.ownerOnlyTitle")} description={t("common.ownerOnlyDescription")} />
    </div>
  );
}
