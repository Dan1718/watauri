import { expect, test } from "bun:test";
import { messageQuery } from "./message-search";

test("message search keeps literal quotes, scopes by chat and includes sender aliases once", () => {
  const filters = { sender: "a", mediaType: "image", from: "2026-01-31", through: "2026-01-31" };
  const params = new URLSearchParams(messageQuery(' "green tea" ', filters, ["a", "a", "b"], "group@g.us"));
  expect(params.get("q")).toBe('"green tea"');
  expect(params.get("chatId")).toBe("group@g.us");
  expect(params.getAll("senderId")).toEqual(["a", "b"]);
  expect(params.get("mediaType")).toBe("image");
  expect(params.get("after")).toBe(new Date(2026, 0, 31).toISOString());
  expect(params.get("before")).toBe(new Date(2026, 1, 1).toISOString());
});

test("scoping alone stays idle and media alone searches", () => {
  const filters = { sender: "", mediaType: "", from: "", through: "" };
  expect(messageQuery(" ", filters, [], "chat")).toBe("");
  expect(messageQuery("", { ...filters, mediaType: "audio" }, [])).toBe("mediaType=audio");
});
