import type { ReactNode } from "react";

function decodeEntities(raw: string): string {
  return raw
    .replace(/&lt;/g, "<")
    .replace(/&gt;/g, ">")
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&#x27;/gi, "'")
    .replace(/&amp;/g, "&");
}

/**
 * Renders server-produced HTML-escaped `<mark>...</mark>` highlight snippets
 * strictly as React nodes (never `dangerouslySetInnerHTML`), preserving XSS
 * safety while highlighting matched spans with Environment-Rail tokens.
 */
export function renderSafeHighlightSnippet(snippet: string): ReactNode[] {
  const parts: ReactNode[] = [];
  const regex = /<mark>([\s\S]*?)<\/mark>/g;
  let lastIndex = 0;
  let match: RegExpExecArray | null;
  let key = 0;

  while ((match = regex.exec(snippet)) !== null) {
    if (match.index > lastIndex) {
      parts.push(
        <span key={`t-${key++}`}>{decodeEntities(snippet.slice(lastIndex, match.index))}</span>,
      );
    }
    parts.push(
      <mark
        key={`m-${key++}`}
        className="rounded-[3px] px-0.5 font-semibold"
        style={{
          background: "var(--er-accent-bg)",
          color: "var(--er-accent)",
        }}
      >
        {decodeEntities(match[1])}
      </mark>,
    );
    lastIndex = match.index + match[0].length;
  }

  if (lastIndex < snippet.length) {
    parts.push(<span key={`t-${key++}`}>{decodeEntities(snippet.slice(lastIndex))}</span>);
  }
  return parts;
}
