We have a little config format called "conf", and SPEC.md at the root of
this repository is the full definition of it. The `conf` package already has
the data model (conf/model.go) but `Parse` and `Write` are still stubs that
return "not implemented", so the tests in conf/conf_test.go fail.

Please implement `Parse` and `Write` so that they follow SPEC.md exactly:
everything it accepts must parse to the right Document, everything it says
to reject must give a `*ParseError` with the line and Kind the spec gives,
and `Write` must produce the canonical form, so that writing and parsing
back gives the same Document for any valid Document (strings can hold any
text). We will run our own, larger test suite against your code.

Don't change SPEC.md or conf/conf_test.go, and keep to the standard library.
`go vet ./...` and `go test ./...` should pass when you are done.
