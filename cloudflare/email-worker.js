export default {
  async email(message, env) {
    const raw = binaryString(await new Response(message.raw).arrayBuffer()).replace(/\r\n/g, "\n");
    const parts = leafParts(raw);

    const response = await fetch(env.IGREC_INBOUND_URL, {
      method: "POST",
      headers: {
        "content-type": "application/json",
        "x-igrec-secret": env.APP_SECRET
      },
      body: JSON.stringify({
        from: message.from,
        from_verified: senderVerified(raw, message.from),
        to: message.to,
        text: textBody(parts),
        attachments: imageAttachments(parts).slice(0, 1)
      })
    });
    if (response.status === 400 || response.status === 404) {
      message.setReject(`igrec: ${(await response.text()).trim()}`);
      return;
    }
    if (!response.ok) {
      // Cloudflare answers a thrown error with a temporary failure, so the
      // sending server tries again later.
      throw new Error(`igrec inbound returned ${response.status}: ${await response.text()}`);
    }
  }
};

// message.from is the SMTP envelope sender, which the sending server chooses
// freely. Cloudflare accepts mail that passes SPF or any DKIM signature, so an
// accepted message does not prove it. Trust it only when SPF passed for this
// very address. Cloudflare prepends its results: only the first
// Authentication-Results field is Cloudflare's, later ones came with the mail.
function senderVerified(raw, from) {
  const sender = from.trim().toLowerCase();
  if (!/^[^\s"(),:;<>@\\]+@[a-z0-9.-]+$/.test(sender)) return false;
  const header = splitPart(raw)[0].replace(/\n[ \t]+/g, " ");
  const field = header.match(/^authentication-results:(.*)$/im);
  if (!field) return false;
  const [server, ...results] = field[1].split(";");
  if (server.trim().split(/\s/)[0].toLowerCase() !== "mx.cloudflare.net") return false;
  const spf = results.filter((result) => /^\s*spf=/i.test(result) && /\ssmtp\.mailfrom=/i.test(result));
  return spf.length > 0 && spf.every((result) => {
    const checked = result.match(/\ssmtp\.mailfrom="?([^\s"]+)/i);
    return /^\s*spf=pass\s/i.test(result) && checked !== null &&
      [sender, sender.split("@")[1]].includes(checked[1].toLowerCase());
  });
}

// One character per byte: each part of a message has its own charset, so the
// bytes can only become text once the part is known.
function binaryString(buffer) {
  const bytes = new Uint8Array(buffer);
  const chunks = [];
  for (let i = 0; i < bytes.length; i += 32768) {
    chunks.push(String.fromCharCode(...bytes.subarray(i, i + 32768)));
  }
  return chunks.join("");
}

function splitPart(raw) {
  if (raw.startsWith("\n")) return ["", raw.slice(1)];
  const idx = raw.indexOf("\n\n");
  return idx >= 0 ? [raw.slice(0, idx), raw.slice(idx + 2)] : [raw, ""];
}

// leafParts returns the parts that hold content, whatever multipart
// containers they are nested in.
function leafParts(raw, depth = 0) {
  const [head, body] = splitPart(raw);
  const headers = headerMap(head);
  const contentType = headers.get("content-type") || "text/plain";
  const boundary = /^multipart\//i.test(contentType) ? boundaryFrom(contentType) : "";
  if (!boundary) return [{ headers, contentType, body }];
  if (depth > 4) return [];
  return multipartParts(body, boundary).flatMap((part) => leafParts(part, depth + 1));
}

function textBody(parts) {
  for (const { headers, contentType, body } of parts) {
    if (!/^text\/plain\b/i.test(contentType)) continue;
    if (/^attachment\b/i.test(headers.get("content-disposition") || "")) continue;
    const bytes = decodeTransfer(body, headers.get("content-transfer-encoding") || "");
    const text = cleanBody(decodeCharset(bytes, contentType));
    if (text) return text;
  }
  return "";
}

function imageAttachments(parts) {
  return parts
    .filter(({ headers, contentType }) => /^image\/(jpeg|png)\b/i.test(contentType) &&
      (headers.get("content-transfer-encoding") || "").toLowerCase() === "base64")
    .map(({ headers, contentType, body }) => ({
      filename: filenameFrom(headers.get("content-disposition") || "") || filenameFrom(contentType),
      content_type: contentType.toLowerCase().split(";")[0].trim(),
      data: body.replace(/\s/g, "")
    }));
}

function headerMap(block) {
  const map = new Map();
  let last = "";
  for (const line of block.split("\n")) {
    if (/^\s/.test(line) && last) {
      map.set(last, `${map.get(last)} ${line.trim()}`);
      continue;
    }
    const idx = line.indexOf(":");
    if (idx < 0) continue;
    last = line.slice(0, idx).toLowerCase();
    map.set(last, line.slice(idx + 1).trim());
  }
  return map;
}

function boundaryFrom(contentType) {
  const match = contentType.match(/boundary=(?:"([^"]+)"|([^;\s]+))/i);
  return match ? (match[1] || match[2]) : "";
}

function filenameFrom(value) {
  const match = value.match(/filename=(?:"([^"]+)"|([^;\s]+))/i) || value.match(/name=(?:"([^"]+)"|([^;\s]+))/i);
  return match ? (match[1] || match[2]) : "";
}

function multipartParts(body, boundary) {
  const escaped = boundary.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const parts = [];
  let start = -1;
  for (const match of body.matchAll(new RegExp(`^--${escaped}(--)?[ \\t]*$`, "gm"))) {
    if (start >= 0) parts.push(body.slice(start, match.index - 1));
    if (match[1]) return parts;
    start = match.index + match[0].length + 1;
  }
  if (start >= 0) parts.push(body.slice(start));
  return parts;
}

function decodeTransfer(body, encoding) {
  if (encoding.toLowerCase() === "base64") {
    try {
      return atob(body.replace(/\s/g, ""));
    } catch {
      return body;
    }
  }
  if (encoding.toLowerCase() === "quoted-printable") {
    return body
      .replace(/=[ \t]*\n/g, "")
      .replace(/=([0-9A-F]{2})/gi, (_, hex) => String.fromCharCode(parseInt(hex, 16)));
  }
  return body;
}

function decodeCharset(binary, contentType) {
  const match = contentType.match(/charset="?([^\s";]+)/i);
  try {
    return new TextDecoder(match ? match[1] : "utf-8").decode(Uint8Array.from(binary, (c) => c.charCodeAt(0)));
  } catch {
    return binary;
  }
}

function cleanBody(body) {
  return body
    .split("\n")
    .filter((line) => !line.trim().startsWith(">"))
    .filter((line) => !/^On .+ wrote:$/i.test(line.trim()))
    .filter((line) => !/^--\s*$/.test(line.trim()))
    .join("\n")
    .trim();
}
