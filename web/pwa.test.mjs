// Run with: node --test web/pwa.test.mjs
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

const source = readFileSync(new URL("./static/pwa.js", import.meta.url), "utf8");
const currentKey = Buffer.from("current-server-key");

// Loads pwa.js as the settings page does, in a browser that already holds a
// subscription made with the given server key.
async function openSettings(subscribedKey) {
  const calls = [];
  const subscription = (key, endpoint) => ({
    endpoint,
    options: { applicationServerKey: key },
    unsubscribe: async () => { calls.push(`unsubscribe ${endpoint}`); return true; },
    toJSON: () => ({ endpoint, keys: { p256dh: "p", auth: "a" } })
  });
  const pushManager = {
    getSubscription: async () => subscribedKey && subscription(new Uint8Array(subscribedKey).buffer, "https://push.example/old"),
    subscribe: async ({ applicationServerKey }) => {
      assert.deepEqual(Buffer.from(applicationServerKey), currentKey);
      return subscription(applicationServerKey, "https://push.example/new");
    }
  };
  const button = {
    getAttribute: (name) => (name === "data-push-vapid" ? currentKey.toString("base64url") : "csrf"),
    addEventListener() {}
  };
  const window = {
    PushManager: {}, Notification: {},
    atob,
    addEventListener: (_event, listener) => listener()
  };
  vm.runInNewContext(source, {
    window, URLSearchParams, Uint8Array,
    document: { querySelector: (selector) => (selector === "[data-push-toggle]" ? button : null) },
    navigator: { serviceWorker: { register: async () => ({ pushManager }) } },
    fetch: async (path, { body }) => {
      calls.push(`${path} ${body.get("endpoint")}`);
      return { ok: true, json: async () => ({ subscription_count: 1 }) };
    }
  });
  await new Promise((resolve) => setTimeout(resolve, 10));
  return { calls, button };
}

test("a subscription made with a replaced server key is renewed", async () => {
  const { calls, button } = await openSettings(Buffer.from("previous-server-key"));
  assert.deepEqual(calls, ["unsubscribe https://push.example/old", "/push/subscribe https://push.example/new"]);
  assert.equal(button.textContent, "disable browser notifications");
});

test("a subscription made with the current key is left alone", async () => {
  const { calls, button } = await openSettings(currentKey);
  assert.deepEqual(calls, []);
  assert.equal(button.textContent, "disable browser notifications");
});

test("a browser without a subscription is not subscribed unasked", async () => {
  const { calls, button } = await openSettings(null);
  assert.deepEqual(calls, []);
  assert.equal(button.textContent, "enable browser notifications");
});
