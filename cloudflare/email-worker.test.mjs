// Run with: node --test cloudflare/email-worker.test.mjs
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const source = readFileSync(new URL("./email-worker.js", import.meta.url));
const { default: worker } = await import(`data:text/javascript;base64,${source.toString("base64")}`);

const env = { IGREC_INBOUND_URL: "https://igrec.invalid/inbound/email", APP_SECRET: "test-secret" };

async function deliver(raw, { from = "alice@example.com", status = 200, answer = "" } = {}) {
  const result = { rejected: null };
  const originalFetch = globalThis.fetch;
  globalThis.fetch = async (_url, init) => {
    result.payload = JSON.parse(init.body);
    return new Response(answer, { status });
  };
  try {
    await worker.email({
      from,
      to: "_@igrec.net",
      raw: new Blob([raw]).stream(),
      setReject: (reason) => { result.rejected = reason; }
    }, env);
  } catch (error) {
    result.error = error;
  } finally {
    globalThis.fetch = originalFetch;
  }
  return result;
}

const mail = (...headers) => [...headers, "From: Alice <alice@example.com>", "Content-Type: text/plain", "", "ember", ""].join("\r\n");

const spfPass = "Authentication-Results: mx.cloudflare.net;\r\n dkim=pass header.d=example.com header.s=s1 header.b=abc;\r\n spf=none (mx.cloudflare.net: no SPF records found for postmaster@out.example.com) smtp.helo=out.example.com;\r\n spf=pass (mx.cloudflare.net: domain of alice@example.com designates 192.0.2.1 as permitted sender) smtp.mailfrom=alice@example.com";

for (const [name, headers, from, want] of [
  ["SPF pass for the sender", [spfPass], "alice@example.com", true],
  ["SPF pass, other case", [spfPass], "Alice@Example.com", true],
  ["SPF pass for the sender's domain", ["Authentication-Results: mx.cloudflare.net; spf=pass smtp.mailfrom=example.com"], "alice@example.com", true],
  ["no results", [], "alice@example.com", false],
  ["results without an address", ["Authentication-Results: mx.cloudflare.net; spf=pass; dkim=pass; dmarc=pass"], "alice@example.com", false],
  ["SPF softfail with an unrelated DKIM pass", ["Authentication-Results: mx.cloudflare.net; dkim=pass header.d=evil.example; spf=softfail smtp.mailfrom=alice@example.com"], "alice@example.com", false],
  ["SPF pass for another address", ["Authentication-Results: mx.cloudflare.net; spf=pass smtp.mailfrom=mallory@evil.example"], "alice@example.com", false],
  ["SPF pass for the HELO name only", ["Authentication-Results: mx.cloudflare.net; spf=pass smtp.helo=example.com"], "alice@example.com", false],
  ["one pass and one failure", ["Authentication-Results: mx.cloudflare.net; spf=pass smtp.mailfrom=alice@example.com; spf=fail smtp.mailfrom=alice@example.com"], "alice@example.com", false],
  ["results of another server", ["Authentication-Results: mx.evil.example; spf=pass smtp.mailfrom=alice@example.com"], "alice@example.com", false],
  ["forged results below Cloudflare's", ["Authentication-Results: mx.cloudflare.net; spf=fail smtp.mailfrom=alice@example.com", spfPass], "alice@example.com", false],
  ["odd envelope address", [spfPass], "\"x;\"alice@example.com", false],
  ["bounce without a sender", [spfPass], "", false]
]) {
  test(`from_verified: ${name}`, async () => {
    const { payload, error } = await deliver(mail(...headers), { from });
    assert.equal(error, undefined);
    assert.equal(payload.from_verified, want);
  });
}

test("results quoted in the body do not count", async () => {
  const { payload } = await deliver(mail() + spfPass + "\r\n");
  assert.equal(payload.from_verified, false);
});

test("mail igrec refuses is rejected, other failures are retried", async () => {
  const refused = await deliver(mail(), { status: 404, answer: "sender is not an igrec user\n" });
  assert.equal(refused.rejected, "igrec: sender is not an igrec user");
  assert.equal(refused.error, undefined);
  for (const status of [401, 429, 502]) {
    const failed = await deliver(mail(), { status });
    assert.equal(failed.rejected, null);
    assert.match(failed.error.message, new RegExp(String(status)));
  }
});

const crlf = (lines) => lines.flat().join("\r\n");
const base64 = (text, charset = "utf8") => Buffer.from(text, charset).toString("base64");
const jpeg = "/9j/4AAQSkZJRgABAQ==";
const image = ['Content-Type: image/jpeg; name="p.jpg"', "Content-Transfer-Encoding: base64", 'Content-Disposition: attachment; filename="photo.jpg"', "", jpeg.slice(0, 8), jpeg.slice(8)];
const html = ["Content-Type: text/html; charset=utf-8", "", "<p>no</p>"];
const text = (body, encoding, charset = "utf-8") => [`Content-Type: text/plain; charset=${charset}`, `Content-Transfer-Encoding: ${encoding}`, "", body];
const multipart = (type, boundary, ...parts) => [`Content-Type: multipart/${type}; boundary="${boundary}"`, "", "preamble",
  ...parts.flatMap((part) => [`--${boundary}`, ...part]), `--${boundary}--`, "epilogue"];

for (const [name, lines, wantText, wantImages] of [
  ["8bit UTF-8", text("été", "8bit"), "été", 0],
  ["no content type", ["Subject: re", "", "ember"], "ember", 0],
  ["single part, quoted-printable", text("=C3=A9t=C3=\r\n=A9", "quoted-printable"), "été", 0],
  ["single part, base64", text(base64("moment\r\n"), "base64"), "moment", 0],
  ["quoted-printable ISO-8859-1", text("na=EFve", "Quoted-Printable", '"ISO-8859-1"'), "naïve", 0],
  ["base64 windows-1252", text(base64("na\u00efve", "latin1"), "BASE64", "windows-1252"), "naïve", 0],
  ["unknown charset", text("ember", "7bit", "x-unknown"), "ember", 0],
  ["alternative", multipart("alternative", "B", text("=C3=A9t=C3=A9", "quoted-printable"), html), "été", 0],
  ["photo with a nested alternative", multipart("mixed", "A", multipart("alternative", "AB", text(base64("été\r\n"), "base64"), html), image), "été", 1],
  ["photo in related in alternative", multipart("alternative", "a.b+c", text("ember", "7bit"), multipart("related", "a.b", html, image)), "ember", 1],
  ["photo before the word", multipart("mixed", "A", text("", "7bit"), image, text("ember", "7bit")), "ember", 1],
  ["part without headers", multipart("mixed", "A", ["", "ember", "", "more"]), "ember\n\nmore", 0],
  ["attached text file", multipart("mixed", "A", ["Content-Type: text/plain", "Content-Disposition: attachment; filename=a.txt", "", "file"], image), "", 1],
  ["HTML only", html, "", 0]
]) {
  test(`content: ${name}`, async () => {
    const { payload, error } = await deliver(crlf(["Subject: re", ...lines]));
    assert.equal(error, undefined);
    assert.equal(payload.text, wantText);
    assert.deepEqual(payload.attachments, wantImages ? [{ filename: "photo.jpg", content_type: "image/jpeg", data: jpeg }] : []);
  });
}
