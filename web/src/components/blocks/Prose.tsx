import { memo, type ReactNode } from "react";
import Markdown, { type Components, type Options } from "react-markdown";
import remarkBreaks from "remark-breaks";
import remarkGfm from "remark-gfm";
import { cn } from "@/lib/utils";
import { AnswerCode, AnswerTable } from "./AiAnswer";

// Prose is the text of an agent as it wrote it, in Markdown: lists, tables, code. A single line break
// stays a break – agents write for a chat. HTML in the text is shown as text. A picture is shown as a
// link: loading it would tell a server named in the answer that the answer was read.

type Node = { type: string; value?: string; tagName?: string; properties?: Record<string, unknown>; children?: Node[] };
const words = (n?: Node): string => n?.value ?? (n?.children ?? []).map(words).join("");

const link = "underline decoration-border-strong underline-offset-2 transition-colors hover:decoration-current";
const Link = ({ href, children }: { href?: string; children?: ReactNode }) =>
  href ? (
    <a href={href} target="_blank" rel="noreferrer noopener" className={link}>
      {children}
    </a>
  ) : (
    <>{children}</>
  );

const parts: Components = {
  a: ({ href, children }) => <Link href={href}>{children}</Link>,
  img: ({ src, alt }) => <Link href={typeof src === "string" ? src : undefined}>{alt || src}</Link>,
  table: ({ children }) => <AnswerTable>{children}</AnswerTable>,
  pre: ({ node }) => {
    const code = (node as Node | undefined)?.children?.[0];
    const names = code?.properties?.className;
    const lang = Array.isArray(names) ? names.map(String).find((c) => c.startsWith("language-"))?.slice(9) : undefined;
    return <AnswerCode lang={lang} code={words(code).replace(/\n$/, "")} />;
  },
};
// "~5 minutes, ~10 at most" is about, not struck out: only ~~two~~ strike
const plugins: Options["remarkPlugins"] = [[remarkGfm, { singleTilde: false }], remarkBreaks];

export const Prose = memo(function Prose({ text, className }: { text: string; className?: string }) {
  return (
    <div className={cn("prose-answer text-body leading-[1.6] [overflow-wrap:anywhere]", className)}>
      <Markdown remarkPlugins={plugins} components={parts}>
        {text}
      </Markdown>
    </div>
  );
});
