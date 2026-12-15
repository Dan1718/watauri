import { DownloadSimpleIcon } from "@phosphor-icons/react";
import PinIcon from "./pin-icon";
import { MessageText, type MentionTarget } from "./message-text";
import { QuotePreview, useActions, MessageMenu, getContactColor } from "./message-actions";
import { MediaPreview } from "./media";
import { useState } from "react";
import { saveFile } from "./browser-media";
import { invoke, isTauri } from "@tauri-apps/api/core";
import { isUnreadInbound } from "../../read-marking/read-batches";
import { Message } from "@/app/context/chats-provider";
import { formatTime } from "@/app/utils";
import MessageStatusIcon from "../message-status-icon";
import Profile from "../profile";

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
      if (isTauri()) await invoke("save_attachment", { chatId: chatJid, messageId: id, filename });
      else await saveFile(chatJid, { messageId: id, filename });
    } catch (error) {
      setError(error instanceof Error ? error.message : typeof error === "string" ? error : "Could not save attachment. Try again.");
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
        <DownloadSimpleIcon aria-hidden size={18} />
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
  const bubble = (
    <div
      onDoubleClick={event => {
        if (!(event.target as Element).closest("button,a,[data-message-text]") && !message.pending) actions?.reply(message);
      }}
      data-unread-message-id={isUnreadInbound(message) ? message.id : undefined}
      className={`group/bubble ${showSender ? "message-start" : ""} relative min-w-0 rounded-[8px] px-[9px] py-1.5 shadow-sm ${
        message.isSentFromUser ? "bg-outgoing" : "bg-incoming"
      }`}
    >
      <MessageMenu message={message} />
      {isGroup && !message.isSentFromUser && showSender ? (
        <p className={`mb-1 truncate text-sm font-medium ${getContactColor(message.contactId)}`}>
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
      <div className="flow-root text-sm leading-5 text-white [overflow-wrap:anywhere]">
        <span data-message-text className={message.change === "revoke" ? "italic text-white/60" : "whitespace-pre-wrap"}>
          <MessageText value={message.message} mentionTargets={mentionTargets}
            resolveLegacyMention={resolveLegacyMention} onOpenMention={onOpenMention} />
        </span>
        <span className="float-right ml-2 mt-1 inline-flex items-center gap-1 whitespace-nowrap text-[11px] leading-4 text-white/60">
          {actions?.pins.some(pin => pin.id === message.id) && <PinIcon label="Pinned" size={14} />}
          {message.change === "edit" && <span>Edited</span>}
          <span>{formatTime(message.timestamp)}</span>
          {message.change !== "revoke" && <MessageStatusIcon
            isSentFromUser={message.isSentFromUser}
            read={message.read}
            delivered={message.delivered}
            sent={message.sent}
            pending={message.pending}
            blueTickEnabled={blueTickEnabled}
            isInMessage
          />}
        </span>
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
