package agent

import (
	"embed"
	"strings"
)

// The prompts sent to a model are the files under prompts, embedded when
// the program is built, so that what a model is told can be read and compared
// without reading Go. prompts/system has the parts of the system prompt,
// prompts/decide the questions put to the decision model, and prompts itself
// the instructions of the separate requests (notes, suggestions, search). Why
// a text says what it says is in the comment on the variable that loads it.
//
// What is built around values stays in Go: the tool list in systemPrompt, the
// framework's [harness] notes and the labels on the text a question is about.
// So does the bash tool's description (llm.BashDesc).
//
//go:embed prompts
var promptFiles embed.FS

// promptText is the text of prompts/<name>.md without the space around it, so
// the line end an editor leaves at the end of a file never reaches a model:
// the code that joins two texts writes what goes between them. Where a text
// has a place for a value (%[1]s), the caller fills it with fmt, and a percent
// sign of such a text's own is written %%. A name with no file is a mistake in
// the program, and stops it as it starts.
func promptText(name string) string {
	b, err := promptFiles.ReadFile("prompts/" + name + ".md")
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(b))
}
