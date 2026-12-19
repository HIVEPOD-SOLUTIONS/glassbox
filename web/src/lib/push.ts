// Browser push: feature detection, subscribing this browser and unsubscribing it. Nothing here asks for permission by itself;
// subscribeThisBrowser must be called from a click, because browsers ignore or block prompts that are not.

export type PushSub = { endpoint: string; keys: { p256dh: string; auth: string } };

export function pushSupported(): boolean {
  return typeof navigator !== "undefined" && typeof window !== "undefined" && "serviceWorker" in navigator && "PushManager" in window && "Notification" in window;
}

/** Why push cannot work here, in plain words; "" when it can. */
export function pushUnsupportedReason(): string {
  if (pushSupported()) return "";
  const ua = typeof navigator === "undefined" ? "" : navigator.userAgent;
  const ios = /iPhone|iPad|iPod/.test(ua) || (/Macintosh/.test(ua) && typeof navigator !== "undefined" && navigator.maxTouchPoints > 1);
  if (ios) return "On an iPhone or iPad, browser notifications only work for a site added to the Home Screen. Tap Share, then Add to Home Screen, open the site from there and come back to this page.";
  return "This browser does not support push notifications.";
}

/** The VAPID public key arrives base64url encoded; the browser wants bytes. */
export function urlBase64ToUint8Array(b64: string): Uint8Array<ArrayBuffer> {
  const pad = "=".repeat((4 - (b64.length % 4)) % 4);
  const raw = atob((b64 + pad).replace(/-/g, "+").replace(/_/g, "/"));
  const out = new Uint8Array(new ArrayBuffer(raw.length));
  for (let i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i);
  return out;
}

export const DENIED_MESSAGE =
  "Notifications are blocked for this site. Allow them in your browser's site settings (usually the lock or settings icon next to the address), then try again.";

async function registration(): Promise<ServiceWorkerRegistration> {
  await navigator.serviceWorker.register("/sw.js");
  return navigator.serviceWorker.ready;
}

/** Registers the service worker, asks permission and subscribes. Call only from a click. Throws an Error with a message for people. */
export async function subscribeThisBrowser(vapidPublicKey: string): Promise<PushSub> {
  const why = pushUnsupportedReason();
  if (why) throw new Error(why);
  if (!vapidPublicKey) throw new Error("Browser notifications are not set up on this server.");
  if (Notification.permission === "denied") throw new Error(DENIED_MESSAGE);
  const reg = await registration();
  const permission = await Notification.requestPermission();
  if (permission === "denied") throw new Error(DENIED_MESSAGE);
  if (permission !== "granted") throw new Error("Permission was not given, so notifications stay off. Press the button again when you are ready.");
  const sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: urlBase64ToUint8Array(vapidPublicKey) });
  const json = sub.toJSON();
  if (!json.endpoint || !json.keys?.p256dh || !json.keys?.auth) throw new Error("This browser gave an incomplete push subscription. Try another browser.");
  return { endpoint: json.endpoint, keys: { p256dh: json.keys.p256dh, auth: json.keys.auth } };
}

/** This browser's push address, or null when it has none (or cannot push). */
export async function currentEndpoint(): Promise<string | null> {
  if (!pushSupported()) return null;
  const reg = await navigator.serviceWorker.getRegistration("/sw.js");
  const sub = await reg?.pushManager.getSubscription();
  return sub?.endpoint ?? null;
}

/** Drops this browser's subscription and returns its endpoint so the server can forget it too; null when there was none. */
export async function unsubscribeThisBrowser(): Promise<string | null> {
  if (!pushSupported()) return null;
  const reg = await navigator.serviceWorker.getRegistration("/sw.js");
  const sub = await reg?.pushManager.getSubscription();
  if (!sub) return null;
  const endpoint = sub.endpoint;
  await sub.unsubscribe();
  return endpoint;
}
