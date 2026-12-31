// The guess at the user's next message, as in Claude Code: asked for when a
// main turn ends with a reply, and offered while the input is empty. When to
// ask and when to drop it is here; drawing it and taking it are the client's.

/** Asks the agent for the message the user would likely type next; it answers {text}, empty with no good guess. */
export const suggestMethod = '_studio-agent/suggest';

// How many suggestions in a row may go unused before they are asked for only
// every other turn; using one asks every turn again.
const backoff = 5;
const patience = 60_000;

export class Suggester {
  text = '';
  sid = '';
  gen = 0; // which request is current; a newer one or a new turn drops older answers
  ignored = 0; // shown and not used, in a row
  skip = false;
  busy = false; // the main turn, as update last saw it
  session = '';

  /**
   * Is told of every change to the client. empty says whether the input is
   * empty now; changed is called when the suggestion on offer may differ.
   *
   * @param {import('./client.js').Client} c
   * @param {() => boolean} empty
   * @param {() => void} changed
   */
  update(c, empty, changed) {
    const main = c.sid ? c.views.get(c.sid) : undefined;
    const now = !!main?.busy, was = this.busy;
    this.busy = now;
    if (c.sid !== this.session) {
      this.session = c.sid;
      this.drop(false);
      changed();
      return;
    }
    if (!c.live || !main) return; // a log being read again holds old turns
    if (now && !was) {
      this.drop(false);
      changed();
    } else if (!now && was) {
      const last = main.entries[main.entries.length - 1];
      // A note last says the turn was stopped or failed.
      if (!c.caps.suggest || c.shown !== c.sid || !empty() || last?.kind === 'note') {
        this.gen++;
        return;
      }
      const sid = c.sid;
      this.ask(sid, c.hooks.call, () => c.sid === sid && !main.busy && c.shown === sid && empty(), changed);
    }
  }

  /**
   * Asks for a suggestion; shown is told of the answer, when show() still says
   * it fits.
   *
   * @param {string} sid
   * @param {(method: string, params: object) => Promise<any>} call
   * @param {() => boolean} show
   * @param {() => void} shown
   */
  ask(sid, call, show, shown) {
    const gen = ++this.gen;
    if (this.ignored >= backoff) {
      this.skip = !this.skip;
      if (this.skip) return;
    }
    const asked = Date.now();
    call(suggestMethod, { sessionId: sid }).then(
      (r) => {
        const text = typeof r?.text === 'string' ? r.text.trim() : '';
        if (gen !== this.gen || !text || Date.now() - asked > patience || !show()) return;
        this.text = text;
        this.sid = sid;
        shown();
      },
      () => {},
    );
  }

  /** The suggestion for the session, or "". @param {string} sid */
  for(sid) {
    return this.text && this.sid === sid ? this.text : '';
  }

  /** The suggestion is taken: it goes into the input. */
  accept() {
    const text = this.text;
    this.text = '';
    this.ignored = 0;
    this.skip = false;
    return text;
  }

  /** Takes the suggestion away, and any answer on its way; unused counts it as not used. @param {boolean} unused */
  drop(unused) {
    this.gen++;
    if (!this.text) return;
    if (unused) this.ignored++;
    this.text = '';
  }
}
