import { expect, mock, test } from "bun:test";

let session = { id: "session-a" };
let params = { id: "app-1" };
mock.module("@clerk/nextjs", () => ({ useSession: () => ({ isLoaded: true, session }) }));
mock.module("next/navigation", () => ({ useParams: () => params }));
mock.module("../../_components/ApplicationDetail", () => ({ ApplicationDetail: () => null }));

const { default: Page } = await import("./page");

test("the record view is remounted when the session or the record changes", () => {
  const first = Page().key;
  session = { id: "session-b" };
  const second = Page().key;
  params = { id: "app-2" };
  const third = Page().key;
  expect(new Set([first, second, third]).size).toBe(3);
  session = null;
  expect(Page().key).toContain("signed-out");
});
