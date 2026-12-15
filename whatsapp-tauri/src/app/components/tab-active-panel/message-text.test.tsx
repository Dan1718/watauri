import { expect, test } from "bun:test";
import { renderToStaticMarkup } from "react-dom/server";
import { MessageText } from "./message-text";

test("pin previews preserve mention order across formatting without nesting buttons or links", () => {
  const html = renderToStaticMarkup(<MessageText
    value="*@123* and @456 see https://example.com"
    mentionTargets={[{ jid: "123@lid", name: "Sam" }, { jid: "456@lid", name: "Kim" }]}
  />);
  expect(html.replace(/<[^>]+>/g, "")).toBe("@Sam and @Kim see https://example.com");
  expect(html).toContain("<strong>");
  expect(html).not.toMatch(/<(button|a)\b/);
});
