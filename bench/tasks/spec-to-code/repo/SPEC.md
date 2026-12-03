# The conf file format, version 1

A conf file is UTF-8 text made of lines separated by `\n`; the last line may
or may not end with `\n`. Lines are numbered from 1. There is no limit on the
length of a line. "Whitespace" below means space and tab only.

## Lines

1. Line 1 must be exactly `%conf 1` (nothing before or after it). If line 1 is
   `%conf ` followed by one or more ASCII digits other than exactly `1`, the
   error is `KindVersion`; any other line 1 (including empty input) is
   `KindHeader`.
2. Every later line is checked in this order: if it is not valid UTF-8 the
   error is `KindEncoding`; if it holds a control character (U+0000-U+001F or
   U+007F) other than tab, the error is `KindSyntax`. Then, ignoring leading
   whitespace, the line is:
   - blank: empty, ignored;
   - a comment: starts with `#`, ignored;
   - a section header: starts with `[`;
   - otherwise an entry.
3. A **name** (key or section name) matches `[A-Za-z_][A-Za-z0-9_.-]*`.
   Names are case-sensitive.
4. Section header: `[`, optional whitespace, name, optional whitespace, `]`,
   then optional whitespace and an optional comment (`#` to end of line).
   No `]` on the line is `KindSyntax`; the text between `[` and the first `]`,
   trimmed of whitespace, must be a name, else `KindKey`; anything else after
   the `]` is `KindSyntax`. A section name used a second time in the file is
   `KindDuplicateSection` on the second header's line.
5. Entry: `key = value`, then optional whitespace and an optional comment.
   A line with no `=` is `KindSyntax`. The key is the text before the first
   `=`, trimmed of whitespace; if it is not a name the error is `KindKey`.
   Entries before the first section header belong to the root; the others to
   the section above them. A key used twice in the root or twice in one
   section is `KindDuplicateKey` on the second line (the same key in different
   sections is fine). Duplicates are checked only once the line is otherwise
   valid.

## Values

Whitespace may surround a value. The value is read from left to right and the
first problem met decides the error.

- **String**: `"` ... `"`. Inside, any character except `"`, `\` and control
  characters other than tab stands for itself (so `#`, `=`, `[` are plain
  text). Escapes: `\"` `\\` `\n` (newline) `\t` (tab) `\r` (carriage return)
  and `\u{H}` where H is 1 to 6 hex digits (either case) naming a Unicode
  scalar value (at most 10FFFF, not D800-DFFF). Any other escape, or a bad
  `\u{...}`, is `KindEscape`. If the line ends before the closing `"`
  (including a `\` that is the last character of the line), the error is
  `KindUnterminated`.
- **Bare values**: when the next character is not `"` or `[`, the value is
  the longest run of characters that are not whitespace, `"`, `,`, `[`, `]`
  or `#`. It must be `true`, `false` or an integer, else `KindValue`
  (an empty run, as in `a =`, is `KindValue` too).
- **Integer**: `-?(0|[1-9][0-9]*)` within the signed 64-bit range. `-0`,
  `+1`, `01`, `1_000`, `1.5` and out-of-range numbers are `KindValue`.
- **List**: `[`, then zero or more elements separated by `,`, then `]`, with
  optional whitespace around elements. Elements are strings, integers or
  booleans; a list inside a list is `KindValue`, a missing element (as in
  `[1,]` or `[,]`) is `KindValue`. After an element, anything other than `,`
  or `]` (including the end of the line) is `KindSyntax`.
- After the value, anything other than whitespace and an optional comment is
  `KindSyntax` (for example `a = 1 2` or `a = "x"y`).

## Errors

Parse stops at the first bad line and returns a `*ParseError` holding the
1-based line number and the Kind given above. Errors from the reader itself
are returned as they are.

## Canonical form

Write produces exactly:

- `%conf 1` and a newline;
- each root entry as `key = value` and a newline;
- for each section: an empty line, `[name]` and a newline, then its entries
  as above.

No comments, no other blank lines, no trailing whitespace; every line ends in
a newline. Integers are written in decimal, booleans as `true`/`false`, lists
as `[` + elements joined by `, ` + `]` (`[]` when empty). Strings are quoted,
escaping `"` as `\"`, `\` as `\\`, newline as `\n`, tab as `\t`, carriage
return as `\r`, and every other control character (U+0000-U+001F, U+007F) as
`\u{h}` in lowercase hex without leading zeros; every other character is
written as itself.

Parse(Write(d)) equals d for every valid Document, and Write(Parse(x)) is x
for every canonical x. Write refuses (returns an error, writing nothing) a
Document that has an invalid key or section name, a duplicate key within the
root or a section, a duplicate section name, a string that is not valid
UTF-8, a value of unknown Type, or a list inside a list.
