import PostalMime from "postal-mime";

// Real recruiter emails carry HTML, inline logos and tracking images, so the
// raw MIME message is often several hundred KiB. Only the extracted text is
// forwarded, and that keeps the API's 100 KiB limit.
const MAX_RAW_BYTES = 5 * 1024 * 1024;
const MAX_CONTENT_BYTES = 100 * 1024;
const RECIPIENT = /^f1-[a-z2-7]{52}@[a-z0-9.-]+$/i;

export interface Env {
  HIRELOOP_API_URL: string;
  HIRELOOP_FORWARDING_DOMAIN: string;
  HIRELOOP_FORWARDING_SECRET: string;
}

type EmailMessage = {
  to: string;
  headers: Headers;
  raw: ReadableStream<Uint8Array>;
  setReject(reason?: string): void;
};

function plainFromHTML(html: string): string {
  return html.replace(/<\s*(script|style)\b[^>]*>[\s\S]*?<\/\s*\1\s*>/gi, " ")
    .replace(/<\s*br\s*\/?>|<\s*\/p\s*>|<\s*\/div\s*>/gi, "\n")
    .replace(/<[^>]*>/g, " ")
    .replace(/&nbsp;/gi, " ").replace(/&lt;/gi, "<").replace(/&gt;/gi, ">")
    .replace(/&quot;/gi, '"').replace(/&#39;|&apos;/gi, "'").replace(/&amp;/gi, "&")
    .replace(/[ \t]+\n/g, "\n").trim();
}

async function readBounded(stream: ReadableStream<Uint8Array>): Promise<Uint8Array> {
  const reader = stream.getReader();
  const chunks: Uint8Array[] = [];
  let size = 0;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      size += value.byteLength;
      if (size > MAX_RAW_BYTES) throw new Error("Email exceeds the 5 MiB limit.");
      chunks.push(value);
    }
  } finally { reader.releaseLock(); }
  const bytes = new Uint8Array(size);
  let offset = 0;
  for (const chunk of chunks) { bytes.set(chunk, offset); offset += chunk.byteLength; }
  return bytes;
}

function decodeSecret(value: string): Uint8Array {
  const binary = atob(value);
  return Uint8Array.from(binary, (char) => char.charCodeAt(0));
}

// The HMAC key is imported once per secret and reused for the life of the
// isolate instead of on every message.
const signingKeys = new Map<string, Promise<CryptoKey>>();

function signingKey(encodedSecret: string, secret: Uint8Array): Promise<CryptoKey> {
  let key = signingKeys.get(encodedSecret);
  if (!key) {
    key = crypto.subtle.importKey("raw", secret, { name: "HMAC", hash: "SHA-256" }, false, ["sign"]);
    // A failed import must not stay cached.
    key.catch(() => signingKeys.delete(encodedSecret));
    signingKeys.set(encodedSecret, key);
  }
  return key;
}

async function sign(key: CryptoKey, timestamp: string, body: Uint8Array): Promise<string> {
  const prefix = new TextEncoder().encode(`${timestamp}.`);
  const message = new Uint8Array(prefix.length + body.length);
  message.set(prefix); message.set(body, prefix.length);
  const signature = new Uint8Array(await crypto.subtle.sign("HMAC", key, message));
  let binary = "";
  for (const byte of signature) binary += String.fromCharCode(byte);
  return `v1=${btoa(binary)}`;
}

export async function forwardEmail(message: EmailMessage, env: Env, fetcher: typeof fetch = fetch): Promise<void> {
  try {
    const domain = env.HIRELOOP_FORWARDING_DOMAIN.toLowerCase();
    if (!RECIPIENT.test(message.to) || message.to.toLowerCase().split("@")[1] !== domain) throw new Error("Invalid forwarding recipient.");
    const apiURL = new URL(env.HIRELOOP_API_URL);
    if (apiURL.protocol !== "https:") throw new Error("Hireloop API URL must use HTTPS.");
    const raw = await readBounded(message.raw);
    const parsed = await new PostalMime().parse(raw);
    if ((parsed.attachments?.length ?? 0) > 64) throw new Error("Email exceeds the MIME part limit.");
    const bodyText = parsed.text?.trim() || (parsed.html ? plainFromHTML(parsed.html) : "");
    if (!bodyText) throw new Error("Email has no supported text body.");
    const headers = [
      parsed.subject && `Subject: ${parsed.subject}`,
      parsed.from?.address && `From: ${parsed.from.address}`,
      parsed.date && `Date: ${parsed.date}`,
      parsed.messageId && `Message-ID: ${parsed.messageId}`,
    ].filter(Boolean).join("\n");
    const content = `${headers}${headers ? "\n\n" : ""}${bodyText}`;
    const encoder = new TextEncoder();
    const contentBytes = encoder.encode(content);
    if (contentBytes.byteLength > MAX_CONTENT_BYTES) throw new Error("Email text exceeds the 100 KiB limit.");
    const body = encoder.encode(JSON.stringify({ recipient: message.to, content, provider_message_id: parsed.messageId || "" }));
    const secret = decodeSecret(env.HIRELOOP_FORWARDING_SECRET);
    if (secret.byteLength < 32) throw new Error("Forwarding secret must contain at least 32 bytes.");
    const timestamp = Math.floor(Date.now() / 1000).toString();
    const response = await fetcher(new URL("/internal/intake/email", apiURL), {
      method: "POST",
      redirect: "error",
      headers: { "Content-Type": "application/json", "X-Hireloop-Timestamp": timestamp, "X-Hireloop-Signature": await sign(await signingKey(env.HIRELOOP_FORWARDING_SECRET, secret), timestamp, body) },
      body,
    });
    if (!response.ok) throw new Error(`Hireloop rejected forwarded email (${response.status}).`);
  } catch (error) {
    message.setReject(error instanceof Error ? error.message : "Forwarded email could not be accepted.");
    throw error;
  }
}

export default { async email(message: EmailMessage, env: Env, _ctx: unknown): Promise<void> {
  await forwardEmail(message, env);
} };
