import { expect, test } from "bun:test";
import { findEmojiByShortcode, getEmojiShortcode, searchEmojiShortcodes } from "./composer-emoji";

test("finds a shortcode at the caret and includes the suffix when editing it", () => {
  expect(getEmojiShortcode("👋 :smile: again", 6)).toEqual({
    query: "sm",
    closed: false,
    start: 3,
    end: 10,
  });
  expect(getEmojiShortcode("say :+1:", 8)).toEqual({
    query: "+1",
    closed: true,
    start: 4,
    end: 8,
  });
});

test("leaves URLs, timestamps and ordinary colon punctuation alone", () => {
  for (const text of ["https://example.com", "12:30", "word:smile", "note: ", ":"]) {
    expect(getEmojiShortcode(text, text.length)).toBeNull();
  }
});

test("ranks exact matches first and resolves aliases to Unicode", () => {
  expect(searchEmojiShortcodes("smile")[0]).toEqual({ shortcode: "smile", native: "😄" });
  expect(searchEmojiShortcodes("thumbsup")).toEqual([{ shortcode: "thumbsup", native: "👍" }]);
  expect(findEmojiByShortcode("+1")).toBe("👍");
  expect(findEmojiByShortcode("constructor")).toBeUndefined();
});
