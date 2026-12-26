import { useCallback, useRef } from "react";
import { ApiError, applyAction, type SessionConfig } from "../api";
import type { ApplyResult } from "../types";

/** applyAction, except that the caller does not choose the idempotency key. */
type Apply = (
  cfg: SessionConfig,
  actionName: string,
  parameters: Record<string, unknown>,
  opts?: { scenarioId?: string; scheduledAt?: string },
) => Promise<ApplyResult>;

/** Answers after which the server accepts the same request only with a new key. */
const KEY_SPENT = new Set(["IDEMPOTENCY_KEY_REUSED", "ACTION_RUN_FAILED", "WORKFLOW_UNAVAILABLE"]);

/** Whether the refusal ends the use of the key. A refusal that names a run is about one that ended without success. */
function endsKey(err: unknown): boolean {
  return err instanceof ApiError && (KEY_SPENT.has(err.errorCode) || typeof err.details?.actionRid === "string");
}

// Not crypto.randomUUID(), which browsers lack on pages that are served without TLS.
function newKey(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, "0")).join("");
}

/**
 * Returns applyAction for a form with one entry at a time. If it is not known what became of a submission, for example
 * because the answer got lost, submitting the same entry again sends the same idempotency key, so that the server does
 * not carry it out twice. Every other submission gets a key of its own.
 */
export function useRepeatableApply(): Apply {
  const unsettled = useRef<{ request: string; key: string } | null>(null);
  return useCallback<Apply>(async (cfg, actionName, parameters, opts = {}) => {
    const request = JSON.stringify([cfg.ontology, opts.scenarioId ?? cfg.scenarioId, actionName, parameters, opts.scheduledAt]);
    const submission = unsettled.current?.request === request ? unsettled.current : { request, key: newKey() };
    unsettled.current = submission;
    const settle = () => {
      if (unsettled.current === submission) unsettled.current = null;
    };
    try {
      const res = await applyAction(cfg, actionName, parameters, { ...opts, idempotencyKey: submission.key });
      settle();
      return res;
    } catch (err) {
      if (endsKey(err)) settle();
      throw err;
    }
  }, []);
}
