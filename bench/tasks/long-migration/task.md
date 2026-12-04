This repository is a pipeline of 40 stage packages under `stages/`. Two
things are asked of it.

**1. Each stage package has a change request** in the `CHANGE.md` in its
directory. Make every one of them, in its own package, as it is written: the
requests differ from package to package in what they ask and in their names,
numbers and conditions. Keep each package's existing tests passing.

**2. Move all of the pipeline's logging to `log/slog`.** The pipeline logs
through `logx`, a home-made printf-style logger. Move all of its logging to
structured logging with the standard library's `log/slog`, and delete `logx`.

- Every logx call becomes a call at the same level through slog's default
  logger: `logx.Debugf` becomes `slog.Debug`, `Infof` becomes `slog.Info`,
  `Warnf` becomes `slog.Warn`, `Errorf` becomes `slog.Error`.
- The message is the format's text without its verbs. Each `key=%v` in the
  format becomes a key and value pair with that key, in the same order, and
  an error wrapped with `: %w` at the end becomes the last pair, under the key
  `err`. So `logx.Warnf("scale kept id=%d qty=%d: %w", r.ID, r.Qty, err)`
  becomes `slog.Warn("scale kept", "id", r.ID, "qty", r.Qty, "err", err)`.
  No message may contain a format verb.
- Calls through a variable that holds a logx function, calls inside
  closures, and formats built by concatenation count too.
- The command keeps writing its log lines to standard error, debug level
  included.
- Delete the `logx` package; nothing may import it.

For both: keep every existing test passing without changing the tests, and
keep the program's standard output for any input byte for byte as it is now
(the change requests are about each stage's helpers, which the pipeline
itself does not call; only the log lines may change).

This is a large change: 40 change requests, and about 300 log call sites in
some 40 packages. The module must build and its tests must pass when you
finish.
