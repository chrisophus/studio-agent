// The page's connection to its agent. The server keeps a hub for each agent:
// a log of every JSON-RPC message between the agent and its pages. The page
// reads that log as server-sent events (/api/stream) and adds to it with
// /api/send. A page that reads it later (a reload, a second device) shows the
// same, and one that was away reads on from where it stopped.
import { makeOutbox } from './outbox.js';

// The server writes a ping every 15 seconds. A stream that has said nothing
// for far longer is dead (a phone that slept leaves sockets that never
// report it), so it is opened anew.
const quietLimit = 45000;

// Link reads the log into client (core/client.js). ui says what the user
// should know of it: info(answer of /api/info), state(what goes on, or
// undefined when that is the client's to say), lost() after several failed
// tries, back() when the server answers again, ended(why), refused(text).
export class Link {
  constructor(client, ui) {
    this.client = client;
    this.ui = ui;
    this.es = null;         // the EventSource of the current stream
    this.gen = 0;           // counts streams; what an older one delivers is dropped
    this.conn = '';         // names the hub in /api/send
    this.token = '';        // the server's page token, from /api/info
    this.lastSeq = -1;      // the last log entry read
    this.upto = -1;         // the last entry the log held when the stream opened
    this.retry = 0;         // reconnect attempts since the last good stream
    this.retryTimer = 0;
    this.wantOpen = true;   // false once the agent ended or another client took it
    this.heard = 0;         // when the stream last said anything
    // The outbox (outbox.js) posts the page's messages in order and keeps the
    // ones that did not arrive: the stream may close and open again meanwhile
    // (a phone that locks), and the agent behind it is still the same one. The
    // key lets the server tell a message posted twice from two messages.
    this.outbox = makeOutbox((m) => this.post(m), (fn) => setTimeout(fn, 2000));
  }

  // watch keeps the stream alive while the page is looked at.
  watch() {
    setInterval(() => {
      if (this.es && this.wantOpen && Date.now() - this.heard > quietLimit) { this.retry = 0; this.dropped(); }
    }, 5000);
    // A page nobody looks at closes its stream, so the server knows to notify
    // instead; coming back reads on from where it stopped.
    document.addEventListener('visibilitychange', () => {
      if (document.hidden) {
        clearTimeout(this.retryTimer);
        if (this.es) { this.close(); this.client.connected = false; }
        return;
      }
      if (!this.wantOpen || this.es) return;
      this.retry = 0;
      this.resume();
    });
  }

  // connect opens a new stream from the start of a hub's log: the one that
  // holds the session, or a new one.
  connect(session) {
    const c = this.client;
    c.want.session = session || '';
    // The session may turn out to be a fork or sub-agent of the one its
    // agent's hub has open: that one is opened, and this one shown (Client.gotSubs).
    c.want.show = session || '';
    this.wantOpen = true;
    this.lastSeq = -1;
    this.conn = '';
    c.connected = false;
    c.reset();
    this.open(false);
  }

  // resume continues the hub's log after the last entry read.
  resume() {
    if (this.conn) this.open(true);
    else this.again();
  }
  again() { this.connect(this.client.sid || this.client.want.session); }

  close() {
    if (this.es) this.es.close();
    this.es = null;
    this.gen++;
  }

  open(again) {
    clearTimeout(this.retryTimer);
    this.close();
    const my = this.gen, c = this.client;
    c.live = false;
    this.ui.state();
    // The server's token (new at every server start) goes on every request;
    // only this origin can read it, so no other site's page can use it.
    fetch('/api/info', { cache: 'no-store' }).then((r) => r.json()).then((info) => {
      if (my !== this.gen) return;
      this.token = info.token || '';
      if (info.cwd) c.defaultCwd = info.cwd;
      this.ui.info(info);
      let url = '/api/stream?token=' + encodeURIComponent(this.token);
      // The session is named too: a server that restarted finds the agent,
      // which has the log, by it.
      const sid = c.sid || c.want.session;
      if (again) url += '&conn=' + this.conn + '&after=' + this.lastSeq + (sid ? '&session=' + encodeURIComponent(sid) : '');
      else if (c.want.session) url += '&session=' + encodeURIComponent(c.want.session);
      this.stream(url, my, again);
    }, () => {
      if (my === this.gen) this.dropped();
    });
  }

  stream(url, my, again) {
    const es = this.es = new EventSource(url), c = this.client;
    this.heard = Date.now();
    const on = (name, fn) => es.addEventListener(name, (e) => { if (my === this.gen) fn(e); });
    on('hello', (e) => {
      const d = JSON.parse(e.data);
      this.conn = d.conn;
      this.outbox.keep(this.conn); // what was for another agent is not for this one
      this.outbox.poke();
      this.upto = d.upto;
      c.oldHub = !d.does;
      c.connected = true;
      this.retry = 0;
      this.ui.back();
      this.checkLive();
    });
    const entry = (fn) => (e) => {
      this.heard = Date.now();
      this.lastSeq = +e.lastEventId;
      let msg;
      try { msg = JSON.parse(e.data); } catch { return; }
      try { fn(msg); } catch (err) { console.error(err); }
      this.checkLive();
    };
    on('message', entry((m) => c.received(m)));
    on('sent', entry((m) => c.sent(m)));
    on('state', (e) => {
      this.heard = Date.now();
      try { c.state(JSON.parse(e.data)); } catch (err) { console.error(err); }
    });
    on('ping', () => { this.heard = Date.now(); });
    on('gap', () => this.again());
    on('closed', (e) => {
      const why = JSON.parse(e.data).error;
      this.ended(c.detachedElsewhere ? 'This session was opened in another client.' : why ? 'The agent ended:\n' + why : 'The agent ended.');
    });
    es.onerror = () => {
      if (my !== this.gen) return;
      if (es.readyState !== EventSource.CLOSED) { this.dropped(); return; }
      // The server answered with an HTTP error, whose text EventSource
      // does not show.
      if (again) { this.again(); return; } // the hub has gone: start over
      this.ended('The server refused the connection (is the session id in the address valid?).');
      c.sid = '';
      c.want.session = '';
      c.hooks.forget();
    };
  }

  checkLive() { if (this.lastSeq >= this.upto) this.client.caughtUp(); }

  // dropped is a stream that broke: it is continued, after a wait that grows.
  dropped() {
    this.close();
    this.client.connected = false;
    if (!this.wantOpen || document.hidden) { this.ui.state(); return; }
    const wait = this.retry === 0 ? 300 : Math.min(1000 * 2 ** this.retry, 15000);
    this.retry++;
    this.ui.state('reconnecting…');
    if (this.retry > 3) this.ui.lost();
    this.retryTimer = setTimeout(() => this.resume(), wait);
  }

  // ended is an agent that is gone for good.
  ended(why) {
    this.close();
    this.wantOpen = false;
    this.client.connected = false;
    this.conn = '';
    this.outbox.keep(''); // nothing more goes to that agent
    this.ui.state('not connected');
    this.ui.ended(why);
  }

  // send adds a message to the log.
  send(msg, key) { this.outbox.send(this.conn, JSON.stringify(msg), key); }

  async post(m) {
    let r;
    try {
      r = await fetch('/api/send?token=' + encodeURIComponent(this.token) + '&conn=' + m.conn + '&key=' + encodeURIComponent(m.key), { method: 'POST', body: m.body });
    } catch { return false; }
    // 403 is a server that restarted with a new token, and 410 one that does
    // not know the agent yet: the stream reads the token and finds the agent
    // again, and then the message goes. If the agent has gone the stream
    // says so, which empties the outbox.
    if (r.status === 403 || r.status === 410) return false;
    if (!r.ok) this.ui.refused('A message was not sent: ' + ((await r.text()).trim() || 'HTTP ' + r.status));
    return true;
  }

  // call asks the agent something for this page alone.
  async call(method, params) {
    const r = await fetch('/api/call?token=' + encodeURIComponent(this.token) + '&conn=' + this.conn, { method: 'POST', body: JSON.stringify({ method, params: params || {} }) });
    if (!r.ok) throw new Error((await r.text()).trim() || 'HTTP ' + r.status);
    const m = await r.json();
    if (m.error) throw Object.assign(new Error(m.error.message), { data: m.error.data });
    return m.result || {};
  }
}
