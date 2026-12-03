We want catalogue lookups to be cancellable and to carry request-scoped
values (deadlines, trace IDs) from the caller all the way down to the store.
Right now `store.Store.Lookup(key string)` has no context, so nothing below
`cmd/catalog` can be cancelled.

Please change the method to

    Lookup(ctx context.Context, key string) (store.Record, error)

and update every implementation (the in-memory store, the file store, the
cache) and every fake in the tests. Then pass the caller's context through
the whole module:

- Every function and method in library code (everything except
  `cmd/catalog/main.go` and `_test.go` files), exported or not, that calls
  `Lookup` directly or through other functions of this module must take
  `ctx context.Context` as its first parameter and use that context. Its
  other parameters and its results stay as they are. Don't keep contexts in
  struct fields.
- Functions and methods that never reach `Lookup` keep their current
  signatures (constructors, pure helpers and so on).
- Any interface or function type in the module that describes such a call
  changes to match.
- Only `cmd/catalog/main.go` and tests may create a root context
  (`context.Background()` / `context.TODO()`); library code must always use
  the context it was given.
- The file store and the cache must honour cancellation: when `Lookup` is
  called with a context that is already done, they return an error for which
  `errors.Is(err, ctx.Err())` holds, without reading the file, without
  answering from the cache and without asking the wrapped store.

Keep all existing tests (adapt them to the new signatures) and make sure
`go build ./...`, `go vet ./...` and `go test ./...` pass.
