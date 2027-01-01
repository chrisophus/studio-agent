// The client's rules, shared with the web page: what the hub's log means, and
// what a client sends. Everything here runs without a screen.
export { Client, commands, jobActive, jobState } from "../../cmd/studio-agent-web/web/core/client.js"
export { Conversation, partsText } from "../../cmd/studio-agent-web/web/core/conversation.js"
export type { Entry, Part, Choice, FileDiff } from "../../cmd/studio-agent-web/web/core/conversation.js"
export { foldRows } from "../../cmd/studio-agent-web/web/core/fold.js"
export { diffLines } from "../../cmd/studio-agent-web/web/core/diff.js"
export { collapsedCommand } from "../../cmd/studio-agent-web/web/core/command.js"
export { errText, kTokens, money, secs, ago, option, modelLabel, baseName } from "../../cmd/studio-agent-web/web/core/format.js"
export { Suggester } from "../../cmd/studio-agent-web/web/core/suggest.js"
