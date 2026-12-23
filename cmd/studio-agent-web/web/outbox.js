// The outbox holds the messages this page has for the agent and posts them
// one at a time, in the order they were sent. A message that could not be
// delivered (no network, a phone that slept mid-request) stays at the head
// and is posted again, so a lost connection loses nothing. Messages are
// dropped only when the page moves to another agent (keep).
//
// post(m) delivers m = {conn, body, key} and answers true when the server
// took it or refused it for good, false when it should be tried again;
// later(fn) calls fn after a wait.
'use strict';

function makeOutbox(post, later) {
  let queue = [];
  let busy = false;
  let waiting = false;

  async function pump() {
    if (busy) return;
    busy = true;
    try {
      while (queue.length) {
        const m = queue[0];
        let done = false;
        try { done = await post(m); } catch { /* tried again */ }
        if (queue[0] !== m) continue; // the page moved on meanwhile
        if (!done) break;
        queue.shift();
      }
    } finally {
      busy = false;
    }
    if (queue.length && !waiting) {
      waiting = true;
      later(() => { waiting = false; pump(); });
    }
  }

  return {
    send(conn, body, key) { queue.push({ conn, body, key }); pump(); },
    // keep drops what was meant for any agent but conn's.
    keep(conn) { queue = queue.filter((m) => m.conn === conn); },
    poke: pump,
    size: () => queue.length,
  };
}

if (typeof module !== 'undefined') module.exports = { makeOutbox };
