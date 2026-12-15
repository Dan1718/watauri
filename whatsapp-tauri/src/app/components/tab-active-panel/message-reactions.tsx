import type { ReactionType } from "@/app/context/chats-provider";

export default function MessageReactions({
  reactions,
  ownReaction,
  isSentFromUser,
}: {
  reactions: ReactionType[];
  ownReaction?: string;
  isSentFromUser: boolean;
}) {
  return (
    <ul
      aria-label="Reactions"
      className={`relative z-20 -mt-1 flex max-w-full flex-wrap gap-1 px-3 text-xs text-white ${
        isSentFromUser ? "justify-end" : "justify-start"
      }`}
    >
      {reactions.map(({ emoji, count }) => (
        <li
          key={emoji}
          className={`flex items-center gap-1 rounded-full border px-1.5 py-0.5 tabular-nums ${
            emoji === ownReaction ? "border-accent bg-selected" : "border-white/15 bg-panel"
          }`}
        >
          {emoji}
          {count > 1 && <span>{count}</span>}
          {emoji === ownReaction && <span className="sr-only">Includes your reaction</span>}
        </li>
      ))}
    </ul>
  );
}
