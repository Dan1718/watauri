import { Fragment, type ReactNode } from "react";

export const inlineTokens = /(?<!`)`([^`\n]+)`(?!`)|(?<![\p{L}\p{N}])([*_~])(?<!\2\2)(?!\s|\2)(.+?)(?<!\s|\2)\2(?![\p{L}\p{N}]|\2)/gu;
export const codeBlocks = /(```[\s\S]+?```)/;
export const linePrefix = /^(?:[-*>]|\d+\.) (?=\S)/;

type RenderText = (text: string) => ReactNode;

export function formatText(value: string, editing = false, render: RenderText = text => text) {
  const marker = (text: string) => editing ? <span className="text-white/40">{text}</span> : null;
  function inline(text: string, depth = 0): ReactNode {
    if (depth >= 3) return render(text);
    const nodes: ReactNode[] = [];
    let pos = 0;
    for (const match of text.matchAll(inlineTokens)) {
      const [whole, code, delimiter, body] = match;
      const Tag = delimiter === "*" ? "strong" : delimiter === "_" ? "em" : "s";
      nodes.push(<Fragment key={match.index}>{render(text.slice(pos, match.index))}
        {code !== undefined ? <code className="rounded bg-black/25 px-1">{marker("`")}{code}{marker("`")}</code>
          : <Tag>{marker(delimiter)}{inline(body, depth + 1)}{marker(delimiter)}</Tag>}
      </Fragment>);
      pos = match.index + whole.length;
    }
    nodes.push(<Fragment key="end">{render(text.slice(pos))}</Fragment>);
    return nodes;
  }
  return value.split(codeBlocks).map((chunk, i) => i % 2
    ? <code key={i}>{marker("```")}{chunk.slice(3, -3)}{marker("```")}</code>
    : <Fragment key={i}>{chunk.split("\n").map((line, j) => {
      const prefix = (j || !i) && line.match(linePrefix)?.[0] || "";
      const quote = prefix === "> ";
      return <Fragment key={j}>{j ? "\n" : null}<span className={quote ? "border-l-4 border-emerald-400/70 pl-2 text-white/75" : undefined}>
        {editing ? marker(prefix) : quote ? null : /^[-*]/.test(prefix) ? "• " : prefix}
        {inline(line.slice(prefix.length))}
      </span></Fragment>;
    })}</Fragment>);
}
