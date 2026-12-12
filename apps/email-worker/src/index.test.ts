import { expect, test } from "bun:test";
import { forwardEmail } from "./index";

const secret = Uint8Array.from({ length: 32 }, (_, index) => index + 1);
const secretBase64 = btoa(String.fromCharCode(...secret));
const env = { HIRELOOP_API_URL: "https://api.example.test", HIRELOOP_FORWARDING_DOMAIN: "in.example.test", HIRELOOP_FORWARDING_SECRET: secretBase64 };
function email(raw: string) {
  let rejected = "";
  return {
    message: { to: `f1-${"a".repeat(52)}@in.example.test`, headers: new Headers(), raw: new Response(raw).body!, setReject: (reason = "") => { rejected = reason; } },
    rejected: () => rejected,
  };
}

test("posts signed plain text and omits attachment bytes and markup", async () => {
  const input = email([
    "From: recruiter@example.test", "To: recipient@example.test", "Subject: Interview", "Message-ID: <m1@example.test>",
    "MIME-Version: 1.0", 'Content-Type: multipart/mixed; boundary="split"', "", "--split", "Content-Type: text/html; charset=utf-8", "",
    "<p>Please confirm</p>", "--split", 'Content-Type: application/pdf; name="cv.pdf"', "Content-Disposition: attachment; filename=cv.pdf", "Content-Transfer-Encoding: base64", "", "ATTACHMENT_BYTES_SHOULD_NOT_LEAVE", "--split--", "",
  ].join("\r\n"));
  let request: Request | undefined;
  await forwardEmail(input.message, env, async (url, init) => {
    request = new Request(url, init);
    return new Response(null, { status: 201 });
  });
  const body = await request!.text();
  const data = JSON.parse(body);
  expect(request!.url).toBe("https://api.example.test/internal/intake/email");
  expect(request!.redirect).toBe("error");
  expect(data.content).toContain("Please confirm");
  expect(data.content).not.toContain("<p>");
  expect(body).not.toContain("ATTACHMENT_BYTES_SHOULD_NOT_LEAVE");
  const timestamp = request!.headers.get("X-Hireloop-Timestamp")!;
  const signature = request!.headers.get("X-Hireloop-Signature")!;
  const key = await crypto.subtle.importKey("raw", secret, { name: "HMAC", hash: "SHA-256" }, false, ["verify"]);
  const expected = Uint8Array.from(atob(signature.slice(3)), (char) => char.charCodeAt(0));
  expect(await crypto.subtle.verify("HMAC", key, expected, new TextEncoder().encode(`${timestamp}.${body}`))).toBe(true);
  expect(input.rejected()).toBe("");
});

test("rejects oversized mail and API failures", async () => {
  const tooLarge = email("x".repeat(5 * 1024 * 1024 + 1));
  await expect(forwardEmail(tooLarge.message, env)).rejects.toThrow(/5 MiB/);
  expect(tooLarge.rejected()).toMatch(/5 MiB/);
  const failed = email("From: test@example.test\r\nContent-Type: text/plain\r\n\r\nHello");
  await expect(forwardEmail(failed.message, env, async () => new Response(null, { status: 503 }))).rejects.toThrow(/503/);
  expect(failed.rejected()).toMatch(/503/);
});

test("rejects an API URL without HTTPS before forwarding mail", async () => {
  const input = email("From: test@example.test\r\nContent-Type: text/plain\r\n\r\nHello");
  let requests = 0;
  await expect(forwardEmail(input.message, { ...env, HIRELOOP_API_URL: "http://api.example.test" }, async () => {
    requests++;
    return new Response(null, { status: 201 });
  })).rejects.toThrow(/HTTPS/);
  expect(input.rejected()).toMatch(/HTTPS/);
  expect(requests).toBe(0);
});

test("accepts a large HTML email and forwards only its bounded text", async () => {
  // About 400 KiB of markup and inline image data, typical of recruiter mail.
  const inlineImage = "A".repeat(400 * 1024);
  const input = email([
    "From: recruiter@example.test", "Subject: Next steps", "MIME-Version: 1.0",
    'Content-Type: multipart/related; boundary="b"', "", "--b", "Content-Type: text/html; charset=utf-8", "",
    "<html><body><p>Your interview is on 3 January.</p></body></html>",
    "--b", "Content-Type: image/png", "Content-Transfer-Encoding: base64", "Content-ID: <logo>", "", inlineImage, "--b--", "",
  ].join("\r\n"));
  let body = "";
  await forwardEmail(input.message, env, async (url, init) => {
    body = await new Request(url, init).text();
    return new Response(null, { status: 201 });
  });
  expect(input.rejected()).toBe("");
  expect(JSON.parse(body).content).toContain("Your interview is on 3 January.");
  expect(body).not.toContain(inlineImage.slice(0, 100));
});

test("rejects forwarded text over 100 KiB even when the raw size is allowed", async () => {
  const input = email(`From: a@example.test\r\nContent-Type: text/plain\r\n\r\n${"word ".repeat(30 * 1024)}`);
  await expect(forwardEmail(input.message, env, async () => new Response(null, { status: 201 }))).rejects.toThrow(/text exceeds the 100 KiB/);
});
