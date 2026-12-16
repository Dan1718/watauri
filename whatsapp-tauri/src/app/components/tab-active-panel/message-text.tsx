import { Fragment, type ReactNode } from "react";
import { ArrowUpRightIcon } from "@phosphor-icons/react";

export const inlineTokens = /(?<!`)`([^`\n]+)`(?!`)|(?<![\p{L}\p{N}])([*_~])(?<!\2\2)(?!\s|\2)(.+?)(?<!\s|\2)\2(?![\p{L}\p{N}]|\2)/gu;
export const codeBlocks = /(```[\s\S]+?```)/;
export const linePrefix = /^(?:[-*>]|\d+\.) (?=\S)/;

export function formatText(value: string, editing = false, render: (text: string) => ReactNode = (t) => t) {
  const marker = (text: string) => (editing ? <span className="text-white/40">{text}</span> : null);
  function inline(text: string, depth = 0): ReactNode {
    if (depth >= 3) return render(text);
    const nodes: ReactNode[] = [];
    let pos = 0;
    for (const match of text.matchAll(inlineTokens)) {
      const [whole, code, delimiter, body] = match;
      const Tag = delimiter === "*" ? "strong" : delimiter === "_" ? "em" : "s";
      nodes.push(<Fragment key={match.index}>{render(text.slice(pos, match.index))}{code !== undefined ? <code className="rounded bg-black/25 px-1">{marker("`")}{code}{marker("`")}</code> : <Tag>{marker(delimiter)}{inline(body, depth + 1)}{marker(delimiter)}</Tag>}</Fragment>);
      pos = match.index + whole.length;
    }
    nodes.push(<Fragment key="end">{render(text.slice(pos))}</Fragment>);
    return nodes;
  }
  return value.split(codeBlocks).map((chunk, i) => i % 2
    ? <code key={i}>{marker("```")}{chunk.slice(3, -3)}{marker("```")}</code>
    : <Fragment key={i}>{chunk.split("\n").map((line, j) => {
      const prefix = ((j || !i) && line.match(linePrefix)?.[0]) || "", quote = prefix === "> ";
      return <Fragment key={j}>{j ? "\n" : null}<span className={quote ? "border-l-4 border-emerald-400/70 pl-2 text-white/75" : undefined}>{editing ? marker(prefix) : quote ? null : /^[-*]/.test(prefix) ? "• " : prefix}{inline(line.slice(prefix.length))}</span></Fragment>;
    })}</Fragment>);
}

const supportedTlds = new Set(["ai", "app", "asia", "au", "biz", "blog", "ca", "cc", "cloud", "co", "com", "dev", "edu", "gov", "in", "info", "int", "io", "me", "mil", "mobi", "name", "net", "online", "org", "pro", "site", "tech", "tel", "travel", "tv", "uk", "us", "xyz"]);
const messageUrlPattern = /(\bhttps?:\/\/[^\s<]+[^\s<.,:;"')\]}]|(?<![@\w.-])\b(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}(?::\d{1,5})?(?:[/?#][^\s<]*[^\s<.,:;"')\]}])?)/gi;

export const splitMessageText = (message: string) => message.split(messageUrlPattern);
export type GroupMention = { groupJid: string; groupSubject?: string };
export type GroupMentionTarget = { groupJid: string; name?: string; isMember?: boolean };
export type MentionOptions = { groupMentions?: GroupMention[]; mentionsEveryone?: boolean; resolveGroupMention?: (groupJid: string) => GroupMentionTarget | undefined };
export type MentionTarget = { jid: string; name?: string };
export type MessageContentPart =
  | { type: "text"; text: string }
  | { type: "mention"; target: MentionTarget; fallbackText: string }
  | { type: "groupMention"; groupJid: string; name: string; fallbackText: string; text: string; isMember: boolean }
  | { type: "everyoneMention"; text: string };

const mentionSplitPattern = /((?<![\p{L}\p{N}_@])(?:@[a-z0-9]+(?:-[a-z0-9]+)*@g\.us(?![\p{L}\p{N}_@])(?!\.\p{L})|@\+?[\d*•∙.…-]*[\d*•∙…](?![\p{L}\p{N}_@*•∙…]|[.-][\p{L}\p{N}_@*•∙…])|@(?:everyone|all)(?![\p{L}\p{N}_@])(?!\.\p{L})))/giu;
const groupMentionTokenPattern = /^@[a-z0-9]+(?:-[a-z0-9]+)*@g\.us$/i;
const everyoneMentionTokenPattern = /^@(?:everyone|all)$/i;

export function splitMessageContent(
  message: string,
  mentionTargets?: MentionTarget[],
  resolveLegacyMention?: (id: string) => MentionTarget | undefined,
  fullText = message,
  options?: MentionOptions,
): MessageContentPart[] {
  const hasAnyMentions = Boolean(mentionTargets?.length || resolveLegacyMention || options?.groupMentions?.length || options?.mentionsEveryone || options?.resolveGroupMention);
  const groupMentionByJid = new Map<string, GroupMention>();
  for (const gm of options?.groupMentions ?? []) {
    const key = gm.groupJid.toLowerCase();
    const existing = groupMentionByJid.get(key);
    if (!existing || (!existing.groupSubject && gm.groupSubject)) groupMentionByJid.set(key, gm);
  }
  let mentionIndex = 0;
  return splitMessageText(message).flatMap((part, pi): MessageContentPart[] => {
    if (pi % 2 !== 0 || !hasAnyMentions) return [{ type: "text", text: part }];
    const tokens: MessageContentPart[] = [];
    for (const [si, seg] of part.split(mentionSplitPattern).entries()) {
      if (!seg) continue;
      let nextPart: MessageContentPart;
      if (si % 2 === 0) {
        nextPart = { type: "text", text: seg };
      } else if (groupMentionTokenPattern.test(seg)) {
        const groupJid = seg.slice(1).toLowerCase();
        const meta = groupMentionByJid.get(groupJid), local = options?.resolveGroupMention?.(groupJid);
        const name = (local?.isMember ? local?.name : undefined) || meta?.groupSubject || local?.name || "";
        nextPart = meta || local
          ? { type: "groupMention", groupJid: local?.groupJid ?? meta?.groupJid ?? groupJid, name, fallbackText: seg, text: `@${name || seg.slice(1)}`, isMember: Boolean(local?.isMember) }
          : { type: "text", text: seg };
      } else if (everyoneMentionTokenPattern.test(seg)) {
        nextPart = options?.mentionsEveryone ? { type: "everyoneMention", text: seg } : { type: "text", text: seg };
      } else {
        const id = seg.slice(1), expected = mentionTargets?.[mentionIndex]?.jid?.split("@")[0];
        const skip = expected && /^\d+$/.test(id) && expected !== id && fullText.includes("@" + expected);
        const target = (skip ? undefined : mentionTargets?.[mentionIndex++]) ?? (/^\+?\d+$/.test(id) ? resolveLegacyMention?.(id) : undefined);
        nextPart = target ? { type: "mention", target, fallbackText: seg } : { type: "text", text: seg };
      }
      tokens.push(nextPart);
    }
    return tokens;
  }).filter((p) => p.type !== "text" || p.text.length > 0);
}

export function getMessageHref(text: string) {
  if (!text || /\s/.test(text)) return null;
  if (/^https?:\/\//i.test(text)) return text;
  const host = text.split(/[/:?#]/)[0];
  if (!host || host.includes("@")) return null;
  const tld = host.split(".").pop()?.toLowerCase();
  return tld && supportedTlds.has(tld) ? `https://${text}` : null;
}

export function MessageText({ value, mentionTargets, groupMentions, mentionsEveryone, resolveLegacyMention, resolveGroupMention, onOpenMention }: {
  value: string; mentionTargets?: MentionTarget[]; groupMentions?: GroupMention[]; mentionsEveryone?: boolean;
  resolveLegacyMention?: (id: string) => MentionTarget | undefined; resolveGroupMention?: (groupJid: string) => GroupMentionTarget | undefined;
  onOpenMention?: (jid: string) => void;
}) {
  let offset = 0;
  return formatText(value, false, (text) => {
    const parts = splitMessageContent(text, mentionTargets?.slice(offset), resolveLegacyMention, value, { groupMentions, mentionsEveryone, resolveGroupMention });
    for (const p of parts) if (p.type === "mention" && p.target === mentionTargets?.[offset]) offset++;
    return parts.map((p, i) => {
      if (p.type === "mention") {
        const label = `@${p.target.name ?? p.fallbackText.slice(1)}`;
        return !onOpenMention || p.target.jid.endsWith("@g.us") ? <span className="text-receipt" key={i}>{label}</span>
          : <button aria-label={`Open chat with ${p.target.name ?? p.fallbackText}`} className="cursor-pointer text-receipt hover:underline" key={i} onClick={() => onOpenMention(p.target.jid)} type="button">{label}</button>;
      }
      if (p.type === "groupMention") {
        return !onOpenMention || !p.isMember ? <span className="text-receipt" key={i}>{p.text}</span>
          : <button aria-label={`Open group ${p.name || p.fallbackText}`} className="cursor-pointer text-receipt hover:underline" key={i} onClick={() => onOpenMention(p.groupJid)} type="button">{p.text}</button>;
      }
      if (p.type === "everyoneMention") {
        return <span className="text-receipt" key={i}>{p.text}</span>;
      }
      const href = onOpenMention && getMessageHref(p.text);
      return href ? (
        <a className="text-receipt hover:opacity-80" href={href} key={i} rel="noreferrer" target="_blank">
          <span style={{ borderBottom: "1px solid currentColor", paddingBottom: "1px" }}>{p.text}<ArrowUpRightIcon aria-hidden className="ml-0.5 inline align-middle" size={14} /></span>
          <span className="sr-only"> (opens in a new tab)</span>
        </a>
      ) : p.text;
    });
  });
}
