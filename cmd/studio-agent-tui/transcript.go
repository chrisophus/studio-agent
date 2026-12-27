package main

import (
	"strings"

	acp "github.com/coder/acp-go-sdk"
)

// kind says what an entry of the conversation is.
type kind int

const (
	kindUser kind = iota
	kindAgent
	kindThought
	kindTool
	kindNote
	kindHelp // the key list shown by /help
	kindError
)

// entry is one block of the conversation as the user sees it.
type entry struct {
	kind kind
	text string // the message, the note, or a tool call's output so far
	// msg is the agent message's id, "" when the agent sent none.
	msg string
	// Tool calls only.
	id    string
	title string
	// command is the whole command from the call's raw input, when it has
	// one; the title is cut to its first line.
	command string
	status  acp.ToolCallStatus
	// diffs are the files the call changed.
	diffs []fileDiff
	// ofCall marks a note about a call (a permission answer), folded with
	// the calls of an older turn.
	ofCall bool
	// User entries only: a message that steered the turn at work, which
	// stays part of that turn.
	steer bool
}

// usage is what the status line shows of the session.
type usage struct {
	used, size int64
	cost       float64
	turns      int
	known      bool
}

// transcript is the conversation as updates from the agent build it. It has
// no idea how it is drawn.
type transcript struct {
	entries []entry
	usage   usage
}

func (t *transcript) add(e entry) { t.entries = append(t.entries, e) }

// stream appends a chunk to the last entry when that is of the same kind, so
// that a message arrives as one block, and starts a new entry otherwise.
func (t *transcript) stream(k kind, text string) {
	if text == "" {
		return
	}
	if n := len(t.entries); n > 0 && t.entries[n-1].kind == k {
		t.entries[n-1].text += text
		return
	}
	t.add(entry{kind: k, text: text})
}

// reply appends a chunk to the agent message id, wherever that is: a note the
// program added while the message streams must not cut it in two. An agent that
// sends no id gets the plain stream.
func (t *transcript) reply(id, text string) {
	if id == "" {
		t.stream(kindAgent, text)
		return
	}
	if text == "" {
		return
	}
	for i := len(t.entries) - 1; i >= 0; i-- {
		if e := &t.entries[i]; e.kind == kindAgent && e.msg == id {
			e.text += text
			return
		}
	}
	t.add(entry{kind: kindAgent, msg: id, text: text})
}

func blockText(b acp.ContentBlock) string {
	switch {
	case b.Text != nil:
		return b.Text.Text
	case b.Image != nil:
		return "[image]"
	case b.ResourceLink != nil:
		return "[" + b.ResourceLink.Name + "](" + b.ResourceLink.Uri + ")"
	}
	return ""
}

// toolText is the text of a tool call's content: its text blocks. The diffs
// are drawn apart (callDiffs).
func toolText(content []acp.ToolCallContent) string {
	var parts []string
	for _, c := range content {
		switch {
		case c.Content != nil:
			parts = append(parts, blockText(c.Content.Content))
		}
	}
	return strings.Join(parts, "\n")
}

func (t *transcript) tool(id string) *entry {
	for i := len(t.entries) - 1; i >= 0; i-- {
		if t.entries[i].kind == kindTool && t.entries[i].id == id {
			return &t.entries[i]
		}
	}
	return nil
}

// apply takes one update from the agent into the conversation.
func (t *transcript) apply(u acp.SessionUpdate) {
	switch {
	case u.UserMessageChunk != nil:
		t.stream(kindUser, blockText(u.UserMessageChunk.Content))
	case u.AgentMessageChunk != nil:
		id := ""
		if m := u.AgentMessageChunk.MessageId; m != nil {
			id = string(*m)
		}
		t.reply(id, blockText(u.AgentMessageChunk.Content))
	case u.AgentThoughtChunk != nil:
		t.stream(kindThought, blockText(u.AgentThoughtChunk.Content))
	case u.ToolCall != nil:
		c := u.ToolCall
		e := entry{kind: kindTool, id: string(c.ToolCallId), title: c.Title, command: rawCommand(c.RawInput), status: c.Status, text: toolText(c.Content), diffs: callDiffs(c.Content)}
		// A client that loads a session mid-turn may be told of a call twice.
		if old := t.tool(e.id); old != nil && old.status == acp.ToolCallStatusInProgress {
			*old = e
			return
		}
		t.add(e)
	case u.ToolCallUpdate != nil:
		c := u.ToolCallUpdate
		e := t.tool(string(c.ToolCallId))
		if e == nil {
			return
		}
		if s, ok := c.Status.Value(); ok {
			e.status = s
		}
		if s, ok := c.Title.Value(); ok {
			e.title = s
		}
		// An update's content replaces the content before it.
		if content, ok := c.Content.Value(); ok {
			e.text, e.diffs = toolText(content), callDiffs(content)
		}
	case u.UsageUpdate != nil:
		c := u.UsageUpdate
		t.usage.used, t.usage.size, t.usage.known = c.Used, c.Size, true
		if c.Cost != nil {
			t.usage.cost = c.Cost.Amount
		}
	}
}

// settle ends what a stopped turn left running, so that no call shows as
// working when nothing is.
func (t *transcript) settle() {
	for i := range t.entries {
		e := &t.entries[i]
		if e.kind == kindTool && (e.status == acp.ToolCallStatusInProgress || e.status == acp.ToolCallStatusPending) {
			e.status = acp.ToolCallStatusFailed
		}
	}
}
