# Hireloop email forwarding worker

This Cloudflare Email Worker parses MIME mail up to 5 MiB, sends only plain text (truncated to 100 KiB) and selected message headers to Hireloop, and signs the exact JSON bytes with HMAC-SHA256. Attachments are omitted. The API validates the alias and creates reviewable evidence; it never applies an update automatically.

## Configuration

Copy `wrangler.toml.example` to `wrangler.toml`, set the API URL and forwarding domain, then add a secret of at least 32 random bytes encoded as base64:

```sh
wrangler secret put HIRELOOP_FORWARDING_SECRET
```

Configure Cloudflare Email Routing to deliver the intake domain to this Worker. Do not deploy or provision DNS as part of this repository change. Mail that can never be accepted (wrong recipient, over 5 MiB, no text, or an API 4xx other than 401, 408, 409 and 429) is rejected with a short generic reason. Every other failure, including a misconfigured Worker or a refused signature (401), is thrown, which gives the sending server a temporary SMTP error so it retries. A 409 means the delivery was already received and counts as success.

## Checks

```sh
bun install --frozen-lockfile
bun run test
```

The request uses `POST /internal/intake/email`, `X-Hireloop-Timestamp` as Unix seconds and `X-Hireloop-Signature: v1=<base64 HMAC-SHA256>`, signing `<timestamp>.<raw JSON body>`. The API allows five minutes of clock skew and rejects replayed bodies. Cloudflare's [`email(message, env, ctx)` handler and `ForwardableEmailMessage` runtime API](https://developers.cloudflare.com/email-service/api/route-emails/email-handler/) were checked on 2026-12-01; the Worker uses `raw` and `setReject(reason)` from that contract. Its [error handling](https://developers.cloudflare.com/email-service/api/route-emails/email-handler/#error-handling) section, checked on 2026-12-25, says an uncaught exception returns a temporary `4xx` and `setReject` a permanent `5xx`.
