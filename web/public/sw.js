// Shows push notifications and opens the right page when one is tapped. It does no caching and handles no fetches.
self.addEventListener("push", (event) => {
  let data = {};
  try {
    data = event.data ? event.data.json() : {};
  } catch {
    // A payload that is not JSON still deserves a notification.
    data = { body: event.data ? event.data.text() : "" };
  }
  const title = data.title || "Glassbox";
  event.waitUntil(self.registration.showNotification(title, { body: data.body || "", data: { url: data.url || "/" } }));
});

self.addEventListener("notificationclick", (event) => {
  event.notification.close();
  // Only follow addresses on this site, so a push can never send someone elsewhere.
  let target = new URL("/", self.location.origin).href;
  try {
    const u = new URL((event.notification.data && event.notification.data.url) || "/", self.location.origin);
    if (u.origin === self.location.origin) target = u.href;
  } catch {
    // keep the home page
  }
  event.waitUntil(
    self.clients.matchAll({ type: "window", includeUncontrolled: true }).then((list) => {
      for (const c of list) {
        if (new URL(c.url).origin === self.location.origin && "focus" in c) {
          return c.focus().then((w) => (w && "navigate" in w ? w.navigate(target) : w));
        }
      }
      return self.clients.openWindow(target);
    }),
  );
});
