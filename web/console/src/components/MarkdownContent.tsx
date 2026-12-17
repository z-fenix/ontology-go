import { Check, Copy } from "lucide-react";
import { useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import ReactMarkdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";

function CodeBlock({ language, code }: { language?: string; code: string }) {
  const { t } = useTranslation();
  const [copied, setCopied] = useState(false);

  const handleCopy = () => {
    void navigator.clipboard?.writeText(code).then(() => {
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1800);
    });
  };

  return (
    <div
      className="my-2.5 rounded-[8px] border overflow-hidden"
      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface-muted)" }}
    >
      <div
        className="flex items-center justify-between px-3 py-1.5 text-[11px]"
        style={{
          borderBottom: "1px solid var(--border-subtle)",
          color: "var(--text-muted)",
          background: "var(--bg-surface-subtle)",
        }}
      >
        <span className="font-mono-num uppercase tracking-wide">{language || "code"}</span>
        <button
          type="button"
          onClick={handleCopy}
          className="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] cursor-pointer hover:opacity-80"
          style={{ color: copied ? "var(--success-text)" : "var(--text-secondary)" }}
        >
          {copied ? <Check size={11} /> : <Copy size={11} />}
          <span>{copied ? t("common.copied") : t("common.copy")}</span>
        </button>
      </div>
      <pre className="m-0 p-3 overflow-x-auto text-[12px] leading-relaxed font-mono-num" style={{ color: "var(--text-primary)" }}>
        <code>{code}</code>
      </pre>
    </div>
  );
}

const markdownComponents: Components = {
  h1: ({ children }) => (
    <h1
      className="text-[16px] font-bold mt-3 mb-2 pb-1.5 first:mt-0"
      style={{ color: "var(--text-primary)", borderBottom: "1px solid var(--border-subtle)" }}
    >
      {children}
    </h1>
  ),
  h2: ({ children }) => (
    <h2
      className="text-[14.5px] font-bold mt-3 mb-1.5 pb-1 first:mt-0"
      style={{ color: "var(--text-primary)", borderBottom: "1px solid var(--border-subtle)" }}
    >
      {children}
    </h2>
  ),
  h3: ({ children }) => (
    <h3 className="text-[13.5px] font-bold mt-2.5 mb-1 first:mt-0" style={{ color: "var(--text-primary)" }}>
      {children}
    </h3>
  ),
  h4: ({ children }) => (
    <h4 className="text-[13px] font-semibold mt-2 mb-1 first:mt-0" style={{ color: "var(--text-primary)" }}>
      {children}
    </h4>
  ),
  p: ({ children }) => (
    <p className="my-1.5 first:mt-0 last:mb-0 leading-relaxed" style={{ color: "var(--text-primary)" }}>
      {children}
    </p>
  ),
  ul: ({ children }) => (
    <ul className="my-1.5 pl-5 list-disc flex flex-col gap-1" style={{ color: "var(--text-primary)" }}>
      {children}
    </ul>
  ),
  ol: ({ children }) => (
    <ol className="my-1.5 pl-5 list-decimal flex flex-col gap-1" style={{ color: "var(--text-primary)" }}>
      {children}
    </ol>
  ),
  li: ({ children }) => <li className="leading-relaxed">{children}</li>,
  strong: ({ children }) => (
    <strong className="font-semibold" style={{ color: "var(--text-primary)" }}>
      {children}
    </strong>
  ),
  blockquote: ({ children }) => (
    <blockquote
      className="my-2 rounded-r-md px-3 py-2 text-[12.5px]"
      style={{
        borderLeft: "3px solid var(--accent)",
        background: "var(--accent-soft)",
        color: "var(--text-secondary)",
      }}
    >
      {children}
    </blockquote>
  ),
  hr: () => <hr className="my-3 border-0 h-px" style={{ background: "var(--border-subtle)" }} />,
  a: ({ href, children }) => (
    <a
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      className="underline underline-offset-2 font-medium"
      style={{ color: "var(--accent-text)" }}
    >
      {children}
    </a>
  ),
  table: ({ children }) => (
    <div
      className="my-2.5 overflow-x-auto rounded-[8px] border"
      style={{ borderColor: "var(--border-subtle)", background: "var(--bg-surface)" }}
    >
      <table className="console-table compact">{children}</table>
    </div>
  ),
  thead: ({ children }) => <thead>{children}</thead>,
  tbody: ({ children }) => <tbody>{children}</tbody>,
  tr: ({ children }) => <tr>{children}</tr>,
  th: ({ children }) => <th>{children}</th>,
  td: ({ children }) => <td>{children}</td>,
  pre: ({ children }) => <>{children}</>,
  code: ({ className, children }) => {
    const match = /language-([\w-]+)/.exec(className || "");
    const raw = extractText(children).replace(/\n$/, "");
    const isBlock = Boolean(match) || raw.includes("\n");
    if (isBlock) {
      return <CodeBlock language={match?.[1]} code={raw} />;
    }
    return (
      <code
        className="rounded px-1.5 py-0.5 text-[12px] font-mono-num"
        style={{
          background: "var(--bg-surface-subtle)",
          color: "var(--accent-text)",
          border: "1px solid var(--border-subtle)",
        }}
      >
        {children}
      </code>
    );
  },
};

function extractText(node: ReactNode): string {
  if (typeof node === "string" || typeof node === "number") return String(node);
  if (Array.isArray(node)) return node.map(extractText).join("");
  if (node && typeof node === "object" && "props" in node) {
    const el = node as { props?: { children?: ReactNode } };
    return extractText(el.props?.children);
  }
  return "";
}

export function MarkdownContent({ content, className = "" }: { content: string; className?: string }) {
  return (
    <div className={`text-[13px] break-words ${className}`}>
      <ReactMarkdown remarkPlugins={[remarkGfm]} components={markdownComponents}>
        {content}
      </ReactMarkdown>
    </div>
  );
}
