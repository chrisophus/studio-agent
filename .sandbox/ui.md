The slot's page is `studio-agent-web` built from the worktree, at `http://127.0.0.1:$SANDBOX_PORT_WEB`.
Its model is a fake one with scripted replies (no key, no cost), and every session works in a toy project,
a small shell cart in the slot's `preview/toy` (a copy of `.sandbox/preview/toy`). The page has no sign-in.
A change to the Go code or to a file in `cmd/studio-agent-web/web/` is built and the page restarted within a
few seconds; reload to see it. A change that does not build leaves the last good page up, and the
compiler's error is in the slot's start log (`logs/start.log`).

**Sizes.** The page is made for a phone. Open it at 390x844 first (`node .sandbox/screenshot.mjs
http://127.0.0.1:$SANDBOX_PORT_WEB/ scratch/phone.png`, taller with `--height`, `--full` for the whole
page), then at desktop size (`--width 1280 --height 800`). With `agent-browser`, set the viewport the same
way. The page has one column at both sizes: check that it does not stretch or leave a gap.

**Example sessions.** Open the menu (top left) to see them. Running ones (the one with a question) are
listed first; the others are under "Saved sessions". `?shot=menu` opens the list with the saved ones
unfolded, `?shot=long` opens the long chat (both for `screenshot.mjs`).
- *Add a test for the cart total...*: a long chat: commands, their output, thoughts, a reply with a list and
  a code block, a status line with 26k of context. Folded runs of commands open with a tap.
- *Clear out the old export files.*: a question waits for the person: the model's `rm -r old-exports` is
  flagged, and the card has Allow once, Allow this command for the session and Reject. It is made again at
  each start of the page's slot (the question is held by a running agent), and `old-exports/` is restored.
- *Run the strict check...*: commands that fail (`2 commands (1 failed)`) and a reply that asks the person
  something.
- *(no messages)*: an empty session.
These sessions are made once and kept across restarts, except the one with the question.

**Other states.** Send any message and the model answers with a scripted reply and one command (`ls`). A
message with `api error` in it gets an API error at once (a red line under the turn); one with `overloaded`
gets the busy error, which the agent retries for about two minutes before it gives up.

**The model menu and a side thread.** In the menu of an open session, "Model" and "Effort" list the three
tiers (opus, sonnet, haiku; all reach the fake model, so the answers do not change). "Fork" in the same menu,
or a message `/fork <task>`, starts a side thread: a chip row (`main`, the fork) shows under the title, and a
message typed in the fork goes to it. `/join` brings its note back, `/quit` closes it.

**Before you say a change works.** Look at the page at both sizes, in the session list, in the long chat
(folded and unfolded), in the session with the question, and after sending a message of your own. Check
that nothing is cut off at 390 px, that text is readable in light and dark (`prefers-color-scheme`), that
the composer stays at the bottom while the log scrolls, and that the start log shows no build error. Name
the sessions and the sizes you looked at; say so when you could not.
