The pipeline in this repository logs through `logx`, a home-made
printf-style logger. Move all of its logging to structured logging with the
standard library's `log/slog`, and delete `logx`.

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
- Keep every existing test passing without changing the tests, and keep the
  program's standard output for any input byte for byte as it is now: only
  the log lines may change.

This is a large change: about 300 call sites in some 40 packages. The module
must build and its tests must pass when you finish.
