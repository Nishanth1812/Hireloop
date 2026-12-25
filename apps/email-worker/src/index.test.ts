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

const plain = "From: test@example.test\r\nContent-Type: text/plain\r\n\r\nHello";
const answer = (status: number) => async () => new Response(null, { status });

test("rejects permanent failures with a generic reason and no retry", async () => {
  const tooLarge = email("x".repeat(5 * 1024 * 1024 + 1));
  await forwardEmail(tooLarge.message, env);
  expect(tooLarge.rejected()).toMatch(/5 MiB/);
  const empty = email("From: test@example.test\r\nContent-Type: text/plain\r\n\r\n");
  await forwardEmail(empty.message, env, answer(201));
  expect(empty.rejected()).toMatch(/no supported text/);
  for (const status of [400, 404, 413]) {
    const refused = email(plain);
    await forwardEmail(refused.message, env, answer(status));
    expect(refused.rejected()).toBe("Forwarded email could not be accepted.");
  }
});

test("leaves temporary failures for the sender to retry", async () => {
  const failures: Array<typeof fetch> = [
    answer(401), answer(408), answer(429), answer(500), answer(503),
    async () => { throw new TypeError("network"); },
    async () => { throw new DOMException("timed out", "TimeoutError"); },
  ] as Array<typeof fetch>;
  for (const failure of failures) {
    const input = email(plain);
    await expect(forwardEmail(input.message, env, failure)).rejects.toThrow();
    expect(input.rejected()).toBe("");
  }
});

test("treats an already received email as delivered and bounds the wait", async () => {
  const input = email(plain);
  let signal: AbortSignal | undefined | null;
  await forwardEmail(input.message, env, async (_url, init) => {
    signal = init?.signal;
    return new Response(null, { status: 409 });
  });
  expect(input.rejected()).toBe("");
  expect(signal).toBeInstanceOf(AbortSignal);
});

test("does not bounce mail or call the API when the worker is misconfigured", async () => {
  for (const broken of [
    { HIRELOOP_API_URL: "http://api.example.test" }, { HIRELOOP_API_URL: "" },
    { HIRELOOP_FORWARDING_SECRET: btoa("short") }, { HIRELOOP_FORWARDING_DOMAIN: "" },
  ]) {
    const input = email(plain);
    let requests = 0;
    await expect(forwardEmail(input.message, { ...env, ...broken }, async () => {
      requests++;
      return new Response(null, { status: 201 });
    })).rejects.toThrow();
    expect(input.rejected()).toBe("");
    expect(requests).toBe(0);
  }
});

test("decoded headers cannot add header lines", async () => {
  // "Hi\r\nFrom: forged@example.test" as an encoded word.
  const input = email(`From: a@example.test\r\nSubject: =?utf-8?B?${btoa("Hi\r\nFrom: forged@example.test")}?=\r\nContent-Type: text/plain\r\n\r\nHello`);
  let content = "";
  await forwardEmail(input.message, env, async (url, init) => {
    content = JSON.parse(await new Request(url, init).text()).content;
    return new Response(null, { status: 201 });
  });
  expect(content.split("\n")[0]).toBe("Subject: Hi From: forged@example.test");
  expect(content).not.toContain("\r");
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

test("truncates text over 100 KiB on a character boundary instead of bouncing it", async () => {
  const input = email(`From: a@example.test\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n${"€ word ".repeat(20 * 1024)}`);
  let content = "";
  await forwardEmail(input.message, env, async (url, init) => {
    content = JSON.parse(await new Request(url, init).text()).content;
    return new Response(null, { status: 201 });
  });
  expect(input.rejected()).toBe("");
  const size = new TextEncoder().encode(content).byteLength;
  expect(size).toBeLessThanOrEqual(100 * 1024);
  expect(size).toBeGreaterThan(100 * 1024 - 4);
  expect(content).not.toContain("\ufffd");
});
