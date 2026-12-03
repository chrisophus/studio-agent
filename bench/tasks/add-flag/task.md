`count` is a small command-line program that prints how many words its
standard input holds. Add a `-lines` flag: with it, the program prints how
many lines its input holds instead (a line ends with a newline). Without the
flag it must work as before. Add a test for the new flag next to the
existing ones, and keep `go test ./...` passing.
