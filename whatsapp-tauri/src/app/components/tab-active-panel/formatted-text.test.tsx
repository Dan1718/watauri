import { expect, test } from "bun:test";
import { renderToStaticMarkup } from "react-dom/server";
import { formatText } from "./formatted-text";

function render(text: string, preview = false) {
  return renderToStaticMarkup(<>{formatText(text, preview)}</>);
}

test("styles can nest and editing preserves markers", () => {
  expect(render("*_~done~_*")).toContain("<strong><em><s>done</s></em></strong>");
  expect(render("*hi*", true).replace(/<[^>]+>/g, "")).toBe("*hi*");
  expect(render("*hi*").replace(/<[^>]+>/g, "")).toBe("hi");
});

test("code stays literal, including multiline monospace", () => {
  expect(render("`*a*`")).toContain(">*a*</code>");
  expect(render("```*a*\n_b_```")).toContain("<code>*a*\n_b_</code>");
});

test("lists and block quotes are line anchored", () => {
  const html = render("- a\n* b\n1. c\n> d\nx > y");
  expect(html).toContain("• a");
  expect(html).toContain("• b");
  expect(html).toContain("1. c");
  expect(html).toContain("border-l-4");
  expect(html).toContain("x &gt; y");
});

test("unmatched and doubled delimiters remain visible", () => {
  for (const text of ["*open", "**bold**", "__italic__", "an_id_here", "~ space ~"]) {
    expect(render(text).replace(/<[^>]+>/g, "")).toBe(text);
  }
});
