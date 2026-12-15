import { ArrowUpRightIcon } from "@phosphor-icons/react";
import { formatText } from "./formatted-text";

const supportedTlds = new Set([
  "ai", "app", "asia", "au", "biz", "blog", "ca", "cc", "cloud", "co", "com", "dev", "edu",
  "gov", "in", "info", "int", "io", "me", "mil", "mobi", "name", "net", "online", "org", "pro",
  "site", "tech", "tel", "travel", "tv", "uk", "us", "xyz",
]);
const messageUrlPattern = /(\bhttps?:\/\/[^\s<]+[^\s<.,:;"')\]}]|(?<![@\w.-])\b(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}(?::\d{1,5})?(?:[/?#][^\s<]*[^\s<.,:;"')\]}])?)/gi;

export function splitMessageText(message: string) {
  return message.split(messageUrlPattern);
}

export type MentionTarget = {
  jid: string;
  name?: string;
};

export type MessageContentPart =
  | { type: "text"; text: string }
  | { type: "mention"; target: MentionTarget; fallbackText: string };

export function splitMessageContent(
  message: string,
  mentionTargets?: MentionTarget[],
  resolveLegacyMention?: (identifier: string) => MentionTarget | undefined,
  fullText = message,
): MessageContentPart[] {
  let mentionIndex = 0;
  const parts = splitMessageText(message).flatMap((part, partIndex): MessageContentPart[] => {
    if (partIndex % 2 !== 0 || (!mentionTargets?.length && !resolveLegacyMention)) return [{ type: "text", text: part }];
    return part.split(/((?<![\w@])@\+?[\d*•∙.…-]*[\d*•∙…])/gu).map((segment, segmentIndex) => {
      if (segmentIndex % 2 === 0) return { type: "text", text: segment };
      const identifier = segment.slice(1);
      const next = mentionTargets?.[mentionIndex];
      // A typed number before a selected member must not consume that member's metadata.
      const expected = next?.jid.split("@")[0];
      const skip = expected && /^\d+$/.test(identifier) && expected !== identifier &&
        fullText.includes("@" + expected);
      const metadataTarget = skip ? undefined : mentionTargets?.[mentionIndex++];
      const target = metadataTarget ?? (/^\+?\d+$/.test(identifier) ? resolveLegacyMention?.(identifier) : undefined);
      return target
        ? { type: "mention", target, fallbackText: segment }
        : { type: "text", text: segment };
    });
  });
  return parts.filter((part) => part.type !== "text" || part.text.length > 0);
}

export function getMessageHref(text: string) {
  if (/^https?:\/\//i.test(text)) return text;
  const tld = text.split(/[/:?#]/)[0].split(".").pop()?.toLowerCase();
  return tld && supportedTlds.has(tld) ? `https://${text}` : null;
}

// Pinned previews are already buttons, so only the conversation renders interactive links.
export function MessageText({ value, mentionTargets, resolveLegacyMention, onOpenMention }: {
  value: string;
  mentionTargets?: MentionTarget[];
  resolveLegacyMention?: (identifier: string) => MentionTarget | undefined;
  onOpenMention?: (jid: string) => void;
}) {
  let mentionOffset = 0;
  return formatText(value, false, text => {
    const textParts = splitMessageContent(text, mentionTargets?.slice(mentionOffset), resolveLegacyMention, value);
    for (const part of textParts) {
      if (part.type === "mention" && part.target === mentionTargets?.[mentionOffset]) mentionOffset++;
    }
    return textParts.map((part, index) => {
      if (part.type === "mention") {
        if (!onOpenMention) {
          return <span className="text-receipt" key={index}>@{part.target.name ?? part.fallbackText.slice(1)}</span>;
        }
        return (
          <button
            aria-label={`Open chat with ${part.target.name ?? part.fallbackText}`}
            className="cursor-pointer text-receipt hover:underline"
            key={index}
            onClick={() => onOpenMention(part.target.jid)}
            type="button"
          >
            @{part.target.name ?? part.fallbackText.slice(1)}
          </button>
        );
      }
      const href = onOpenMention && getMessageHref(part.text);
      return href ? (
        <a
          className="text-receipt hover:opacity-80"
          href={href}
          key={index}
          rel="noreferrer"
          target="_blank"
        >
          <span style={{ borderBottom: "1px solid currentColor", paddingBottom: "1px" }}>
            {part.text}
            <ArrowUpRightIcon aria-hidden className="ml-0.5 inline align-middle" size={14} />
          </span>
          <span className="sr-only"> (opens in a new tab)</span>
        </a>
      ) : part.text;
    });
  });
}
