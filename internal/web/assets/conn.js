// The viewer's token handling, shared by the spec viewer (app.js) and the browse app
// (browse.js). The token lives in the page's address (?t=) and nowhere else: no cookie,
// no storage. A stopped viewer's port can be taken by another service, so after a lost
// connection a page sends the token again only to a server that proves it holds it.

/** The token in this page's address, or "". */
export function pageToken() {
  return new URLSearchParams(location.search).get("t") || "";
}

/** withToken adds token to a same-origin path ("/s/x#sec"), so a link to the other page opens with it. */
export function withToken(path, token) {
  if (!token) return path;
  const i = path.indexOf("#");
  const [p, hash] = i < 0 ? [path, ""] : [path.slice(0, i), path.slice(i)];
  return p + (p.includes("?") ? "&" : "?") + "t=" + encodeURIComponent(token) + hash;
}

const b64url = (buf) =>
  btoa(String.fromCharCode(...new Uint8Array(buf))).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");

/**
 * proveServer asks the server on this origin to prove it holds token, without sending it:
 * GET /api/ping with a random challenge, answered with HMAC-SHA256(token, challenge).
 * Resolves true (it does), false (something else answers), or null (nothing answers).
 */
export async function proveServer(token) {
  const nonce = b64url(crypto.getRandomValues(new Uint8Array(24)));
  let res;
  try {
    res = await fetch("/api/ping", { headers: { "X-Agtrack-Challenge": nonce }, cache: "no-store", redirect: "error" });
  } catch {
    return null;
  }
  let body;
  try {
    body = await res.json();
  } catch {
    return false;
  }
  if (!res.ok || typeof body.proof !== "string") return false;
  const enc = new TextEncoder();
  const key = await crypto.subtle.importKey("raw", enc.encode(token), { name: "HMAC", hash: "SHA-256" }, false, ["sign"]);
  return body.proof === b64url(await crypto.subtle.sign("HMAC", key, enc.encode(nonce)));
}
