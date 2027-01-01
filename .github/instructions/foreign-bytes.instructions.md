---
description: Bytes another program may have encoded
applyTo: "internal/agent/**,internal/llm/**"
---
When a change preserves or reads bytes another program may have encoded (a
transcript the model edited, a file a tool wrote), the pull request lists every
byte comparison, hash and map key on that data. Check that each one is canonical
(`canonicalJSON`, internal/agent/samejson.go), or raw on purpose with the reason
in a comment.

Read docs/design.md, section "Review rule: foreign-encoded bytes".
