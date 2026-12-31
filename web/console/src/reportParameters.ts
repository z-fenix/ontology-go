/** The text that stands for a report parameter value in an input field. */
export function reportParameterText(value: unknown): string {
  if (value === undefined || value === null) return "";
  return typeof value === "object" ? JSON.stringify(value) : String(value);
}

/**
 * The report parameter value that a text in an input field stands for. An object set is written as primary keys
 * separated by commas or line breaks, or as JSON: a list of primary keys or an object set. Text that looks like JSON but
 * is not is passed on unchanged, and the server refuses it.
 */
export function reportParameterValue(kind: string, text: string): unknown {
  const trimmed = text.trim();
  if ((kind === "objectSet" && /^[[{]/.test(trimmed)) || (kind === "objectRef" && trimmed.startsWith("{"))) {
    try {
      return JSON.parse(trimmed) as unknown;
    } catch {
      return trimmed;
    }
  }
  if (kind !== "objectSet") return trimmed;
  return trimmed
    .split(/[,\n]+/)
    .map((pk) => pk.trim())
    .filter(Boolean);
}
