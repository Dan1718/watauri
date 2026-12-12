import data from "@emoji-mart/data/sets/15/native.json";

type Emoji = (typeof data.emojis)[keyof typeof data.emojis];
const emojis: Record<string, Emoji | undefined> = data.emojis;
const aliases: Record<string, string | undefined> = data.aliases;
const shortcodes = [...Object.keys(emojis), ...Object.keys(aliases)];

export function getEmojiShortcode(text: string, caret: number) {
  const match = /(?:^|\s):([a-z\d_+-]+)(:?)$/i.exec(text.slice(0, caret));
  if (!match) return null;

  const end = caret + (/^[a-z\d_+-]*:?/i.exec(text.slice(caret))?.[0].length ?? 0);
  return {
    query: match[1].toLowerCase(),
    closed: Boolean(match[2]),
    start: caret - match[1].length - 1 - match[2].length,
    end: match[2] ? caret : end,
  };
}

export function findEmojiByShortcode(shortcode: string) {
  const id = Object.hasOwn(aliases, shortcode) ? aliases[shortcode] : shortcode;
  return id && Object.hasOwn(emojis, id) ? emojis[id]?.skins[0].native : undefined;
}

export function searchEmojiShortcodes(query: string) {
  const matches = shortcodes.filter((shortcode) => shortcode.startsWith(query));
  if (matches.includes(query)) {
    matches.splice(matches.indexOf(query), 1);
    matches.unshift(query);
  }

  const seen = new Set<string>();
  const suggestions = [];
  for (const shortcode of matches) {
    const native = findEmojiByShortcode(shortcode);
    if (!native || seen.has(native)) continue;
    seen.add(native);
    suggestions.push({ shortcode, native });
    if (suggestions.length === 6) break;
  }
  return suggestions;
}

export { data as emojiData };
