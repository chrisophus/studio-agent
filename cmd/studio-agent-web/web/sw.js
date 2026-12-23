// The service worker shows the notices the server pushes while no page is
// open, and opens the page at the session when one is tapped.
'use strict';

self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', (e) => e.waitUntil(self.clients.claim()));

self.addEventListener('push', (e) => {
  let n = {};
  try { n = e.data.json(); } catch { /* shown without text */ }
  e.waitUntil(self.registration.showNotification(n.title || 'studio-agent', {
    body: n.body || '', tag: n.tag || 'studio-agent', data: { url: n.url || '/' }, icon: 'icon-192.png',
  }));
});

self.addEventListener('notificationclick', (e) => {
  e.notification.close();
  const url = new URL((e.notification.data && e.notification.data.url) || '/', self.location.origin).href;
  e.waitUntil(self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then((all) => {
    for (const c of all) {
      if ('focus' in c) return c.navigate ? c.navigate(url).then((w) => (w || c).focus()) : c.focus();
    }
    return self.clients.openWindow(url);
  }));
});
