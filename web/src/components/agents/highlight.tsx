import { Highlight, Prism, type PrismTheme } from "prism-react-renderer";

// The highlighter of package files, its own chunk (Prism and its grammars are heavy): loaded when an agent
// page opens, long before its Package tab. A file's language comes from its name; the colors are the
// tokens of the theme, so light and dark come from the same table; the inserts of a template ({{ … }})
// stand out in any language.

const LANG: Record<string, string> = {
  yml: "yaml",
  yaml: "yaml",
  json: "json",
  jsonl: "json",
  md: "markdown",
  py: "python",
  js: "javascript",
  mjs: "javascript",
  cjs: "javascript",
  ts: "typescript",
  tsx: "tsx",
  jsx: "jsx",
  go: "go",
  html: "markup",
  xml: "markup",
  svg: "markup",
};

// ext is the last extension of a name, the one before ".tmpl" for a template
export function ext(path: string): { ext: string; tmpl: boolean } {
  const parts = path.toLowerCase().split("/").pop()!.split(".");
  const tmpl = parts.at(-1) === "tmpl";
  if (tmpl) parts.pop();
  return { ext: parts.length > 1 ? parts.at(-1)! : "", tmpl };
}

// language is the grammar of a file; a template gets its base grammar with the inserts on top
function language(path: string): string {
  const { ext: e, tmpl } = ext(path);
  const base = LANG[e] ?? "plain";
  if (!tmpl) return base;
  const name = `tmpl-${base}`;
  if (!Prism.languages[name]) {
    const insert = {
      "template-comment": { pattern: /\{\{-?\s*\/\*[\s\S]*?\*\/\s*-?\}\}/, greedy: true, alias: "comment" },
      template: { pattern: /\{\{[\s\S]*?\}\}/, greedy: true },
    };
    Prism.languages[name] = Prism.languages[base] ? Prism.languages.extend(base, {}) : {};
    Prism.languages.insertBefore(name, Object.keys(Prism.languages[name])[0] ?? "template", insert);
    if (!Object.keys(Prism.languages[name]).includes("template")) Object.assign(Prism.languages[name], insert);
  }
  return name;
}

const ink = (v: string) => `var(--${v})`;
const THEME: PrismTheme = {
  plain: { color: ink("foreground") },
  styles: [
    { types: ["comment", "prolog", "doctype", "cdata"], style: { color: ink("faint"), fontStyle: "italic" } },
    { types: ["punctuation", "operator"], style: { color: ink("faint") } },
    { types: ["atrule", "property", "attr-name", "key"], style: { color: ink("info") } },
    { types: ["string", "attr-value", "char", "inserted"], style: { color: ink("success") } },
    { types: ["number", "boolean", "null", "constant", "symbol"], style: { color: ink("tone-amber") } },
    { types: ["keyword", "important", "selector", "template"], style: { color: ink("tone-violet") } },
    { types: ["function", "url", "builtin"], style: { color: ink("info") } },
    { types: ["class-name", "tag", "anchor", "alias", "variable"], style: { color: ink("tone-teal") } },
    { types: ["deleted"], style: { color: ink("destructive") } },
    { types: ["title"], style: { color: ink("foreground"), fontWeight: "600" } },
    { types: ["bold"], style: { fontWeight: "600" } },
    { types: ["italic"], style: { fontStyle: "italic" } },
    { types: ["code", "code-snippet", "code-block"], style: { color: ink("tone-teal") } },
    { types: ["list", "hr", "blockquote"], style: { color: ink("tone-amber") } },
  ],
};

// Lines are the rows of a file: a number and the tokens of its line.
export function Lines({ path, text }: { path: string; text: string }) {
  return (
    <Highlight code={text} language={language(path)} theme={THEME}>
      {({ tokens, getTokenProps }) => (
        <tbody>
          {tokens.map((line, i) => (
            <tr key={i}>
              <td className="w-px select-none border-r px-3 text-right align-top text-faint tabular-nums">{i + 1}</td>
              <td className="px-4 align-top whitespace-pre-wrap break-words text-foreground">
                {line.map((token, k) => {
                  const { className: _, ...props } = getTokenProps({ token });
                  return <span key={k} {...props} />;
                })}
              </td>
            </tr>
          ))}
        </tbody>
      )}
    </Highlight>
  );
}
