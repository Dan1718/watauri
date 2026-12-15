import PinIcon from "./pin-icon";
import { formatText } from "./formatted-text";
import { QuotePreview, useActions, MessageMenu, getContactColor } from "./message-actions";
import { MediaPreview } from "./media";
import { useState } from "react";
import { invoke } from "@tauri-apps/api/core";
import { isUnreadInbound } from "../../read-marking/read-batches";
import { Message } from "@/app/context/chats-provider";
import { formatTime } from "@/app/utils";
import MessageStatusIcon from "../message-status-icon";
import Profile from "../profile";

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

function AttachmentDownload({ chatJid, id, filename, mediaType }: {
  chatJid?: string;
  id: string;
  filename?: string;
  mediaType: string;
}) {
  const [isDownloading, setIsDownloading] = useState(false);
  const [error, setError] = useState<string | null>(null);

  if (!filename || !chatJid) {
    return <p className="text-sm text-white/70">{mediaType} attachment unavailable</p>;
  }
  const save = async () => {
    setIsDownloading(true);
    setError(null);
    try {
      await invoke("save_attachment", { chatId: chatJid, messageId: id, filename });
    } catch (error) {
      setError(typeof error === "string" ? error : "Could not save attachment. Try again.");
    } finally {
      setIsDownloading(false);
    }
  };

  return (
    <div className="mb-1 min-w-0">
      <MediaPreview chatId={chatJid} messageId={id} filename={filename} kind={mediaType} />
      <button type="button" disabled={isDownloading} onClick={() => void save()}
        className="flex max-w-full items-center gap-2 rounded px-1 py-1 text-sm text-white hover:bg-white/10 disabled:opacity-70"
        aria-label={`Download ${filename}`}>
        <span aria-hidden="true" className="material-symbols-outlined !text-[18px]">download</span>
        <span className="truncate" title={filename}>{filename}</span>
      </button>
      {isDownloading ? <p role="status" className="text-xs text-white/70">Downloading…</p> : null}
      {error ? <p role="alert" className="text-xs text-red-300">{error}</p> : null}
    </div>
  );
}

export default function ChatMessage({
  message,
  isGroup,
  senderName,
  senderAvatar,
  mentionTargets,
  resolveLegacyMention,
  onOpenMention,
  showSender,
  blueTickEnabled,
}: {
  message: Message;
  isGroup: boolean;
  senderName?: string;
  senderAvatar?: string;
  mentionTargets?: MentionTarget[];
  resolveLegacyMention?: (identifier: string) => MentionTarget | undefined;
  onOpenMention: (jid: string) => void;
  showSender: boolean;
  blueTickEnabled: boolean;
}) {
  const actions = useActions();
  let mentionOffset = 0;
  const bubble = (
    <div
      onDoubleClick={event => {
        if (!(event.target as Element).closest("button,a") && !message.pending) actions?.reply(message);
      }}
      data-unread-message-id={isUnreadInbound(message) ? message.id : undefined}
      className={`group/bubble relative min-w-0 rounded-[8px] px-[9px] py-1.5 shadow-sm ${
        message.isSentFromUser ? "bg-[#144D37]" : "bg-[#252727]"
      }`}
    >
      <MessageMenu message={message} />
      {isGroup && !message.isSentFromUser && showSender ? (
        <p className={`mb-1 text-sm font-medium ${getContactColor(message.contactId)}`}>
          {senderName}
        </p>
      ) : null}
      {message.quote && <button type="button" className="mb-1 -mx-1 block w-[calc(100%+8px)] text-left" onClick={() => actions?.jump(message.quote!.id)}>
        <QuotePreview quote={message.quote} />
      </button>}
      {message.mediaType ? (
        <AttachmentDownload key={message.id} chatJid={message.chatJid} id={message.id}
          filename={message.attachmentName} mediaType={message.mediaType} />
      ) : null}
      <div className="flex min-w-0 max-w-full items-end justify-between gap-2">
        <p className="min-w-0 whitespace-pre-wrap break-words text-[14px] leading-5 text-white">
          {formatText(message.message, false, text => {
            const textParts = splitMessageContent(text, mentionTargets?.slice(mentionOffset), resolveLegacyMention, message.message);
            for (const part of textParts) {
              if (part.type === "mention" && part.target === mentionTargets?.[mentionOffset]) mentionOffset++;
            }
            return textParts.map((part, index) => {
              if (part.type === "mention") {
                return (
                  <button
                    aria-label={`Open chat with ${part.target.name ?? part.fallbackText}`}
                    className="cursor-pointer text-[#53bdeb] hover:underline"
                    key={index}
                    onClick={() => onOpenMention(part.target.jid)}
                    style={{ color: "#53bdeb" }}
                    type="button"
                  >
                    @{part.target.name ?? part.fallbackText.slice(1)}
                  </button>
                );
              }
              const href = getMessageHref(part.text);
              return href ? (
                <a
                  className="hover:opacity-80"
                  href={href}
                  key={index}
                  rel="noreferrer"
                  target="_blank"
                >
                  <span style={{ borderBottom: "1px solid currentColor", paddingBottom: "1px" }}>
                    {part.text}
                    <span
                      aria-hidden="true"
                      className="material-symbols-outlined ml-0.5 align-middle !text-[14px]"
                      style={{ fontVariationSettings: '"FILL" 0, "wght" 600, "GRAD" 0, "opsz" 24' }}
                    >
                      arrow_outward
                    </span>
                  </span>
                  <span className="sr-only"> (opens in a new tab)</span>
                </a>
              ) : part.text;
            });
          })}
        </p>
        {actions?.pins.some(pin => pin.id === message.id) && <PinIcon label="Pinned" size={14} className="-mr-1" />}
        <p className="shrink-0 text-[11px] text-white/60">{formatTime(message.timestamp)}</p>
        <MessageStatusIcon
          isSentFromUser={message.isSentFromUser}
          read={message.read}
          delivered={message.delivered}
          sent={message.sent}
          pending={message.pending}
          blueTickEnabled={blueTickEnabled}
          isInMessage
        />
      </div>
    </div>
  );

  if (!isGroup || message.isSentFromUser) return bubble;

  return (
    <div className="flex min-w-0 max-w-full items-start gap-2">
      <div className="size-8 shrink-0">
        {showSender ? <Profile size="8" url={senderAvatar} /> : null}
      </div>
      {bubble}
    </div>
  );
}
