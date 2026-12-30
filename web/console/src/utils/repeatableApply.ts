import { useCallback, useRef } from "react";
import { ApiError, applyAction, type SessionConfig } from "../api";
import type { ApplyResult, ObjectView } from "../types";

type AboutObject = Pick<ObjectView, "type" | "pk">;

/**
 * applyAction, except that the caller does not choose the idempotency key. A page that runs actions on many objects
 * names the ones that a submission is about.
 */
type Apply = (
  cfg: SessionConfig,
  actionName: string,
  parameters: Record<string, unknown>,
  opts?: { scenarioId?: string; scheduledAt?: string; returnEdits?: boolean; objects?: AboutObject[] },
) => Promise<ApplyResult>;

interface Submission {
  request: string;
  key: string;
  objects: string[];
}

/** Whether two submissions may be about the same object. One that names no object may be about any. */
function mayShareObject(a: Submission, b: Submission): boolean {
  return a.objects.length === 0 || b.objects.length === 0 || a.objects.some((o) => b.objects.includes(o));
}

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
 * Returns applyAction for a form or a page. If it is not known what became of a submission, for example because the
 * answer got lost, submitting the same again sends the same idempotency key, so that the server does not carry it out
 * twice. Every other submission gets a key of its own.
 *
 * A submission is forgotten as soon as another one may be about the same object: repeating it then means to change the
 * object back, which the server has to carry out.
 */
export function useRepeatableApply(): Apply {
  const unsettled = useRef<Submission[]>([]);
  return useCallback<Apply>(async (cfg, actionName, parameters, { objects = [], ...opts } = {}) => {
    const request = JSON.stringify([cfg.ontology, opts.scenarioId ?? cfg.scenarioId, actionName, parameters, opts.scheduledAt, Boolean(opts.returnEdits)]);
    const submission = unsettled.current.find((s) => s.request === request) ?? {
      request,
      key: newKey(),
      objects: objects.map((o) => `${o.type}:${o.pk}`),
    };
    unsettled.current = [...unsettled.current.filter((s) => !mayShareObject(s, submission)), submission];
    const settle = () => {
      unsettled.current = unsettled.current.filter((s) => s !== submission);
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
