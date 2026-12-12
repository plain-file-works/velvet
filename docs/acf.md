# Agent Conversation File 0.1.0

An Agent Conversation File (ACF) is a ZIP archive with the extension `.acf.zip`. It contains the journals, metadata, and attachments of one conversation.

## ZIP entries

| Entry | Required | Contents |
| --- | --- | --- |
| `meta/format_version` | Yes | The literal `0.1.0` with no trailing newline. |
| `conversation.jsonl` | Yes | Active journal. An empty conversation has an empty journal. |
| `archive.jsonl` | No | Archived messages and their resource and interruption records, in journal order. |
| `meta/working_dir` | No | UTF-8 working directory path. Relative paths resolve against the directory containing the ZIP. An absent entry selects that directory. |
| `meta/working_dir_last` | No | Absolute UTF-8 working directory of the last submitted user prompt. This value never selects the working directory. |
| `meta/keep_full_history` | No | The literal `true` with no trailing newline. When present, covered records are kept in the archived journal. |
| `meta/system_prompt_override` | No | UTF-8 replacement for chat system instructions. Whitespace is preserved, and an empty entry specifies empty instructions. |
| `AGENTS.md` | No | UTF-8 instructions scoped to the conversation. |
| `resources/conversation/` | As referenced | Attachment bytes for the active journal. |
| `resources/archive/` | As referenced | Attachment bytes for the archived journal. |

## Journal entries

Both journals store UTF-8 [JSON Lines](https://jsonlines.org/) with one JSON object per record. Record order is the order of the lines. A final newline is optional. Velvet's reader also skips blank lines.

Every record has a nonempty string `event_id` and a `type` from the following table.

| Type | Fields and constraints |
| --- | --- |
| `message` | Contains `message` and a nonempty string `id`. See [message content](#message-content) and [record metadata](#record-metadata). |
| `resource` | Declares an attachment. It precedes its first reference within the same journal. See [resources](#resources). |
| `annotation` | Contains `message_id` and `annotations.interrupted_text`. The ID refers to the most recent human prompt or, if the leading summary is the current anchor, to its `event_id`. |
| `compaction` | May appear only as the first record of `conversation.jsonl`. It contains `covered: 0` and a `message` with `role: "user"` and nonblank string `content`. Its text replaces the covered prefix. |

The active journal supplies the conversation for continuation. The archived journal holds records removed from that active history. With history retention enabled, a compaction appends the covered message records to the archived journal with the corresponding annotations and attachment references. Otherwise those records and any previous archived journal are dropped. Attachment bytes follow their journal.

## Message content

When the resolved directory changes between prompts, Velvet inserts a separate `user` message immediately before the new prompt: `[Environment] Working directory changed from <old> to <new>.` Both paths are absolute.

A `message` object has `role` (`user` or `assistant`) and `content`. `content` is a string for plain text or an array of typed blocks. The current writer puts `message` first in its record and writes `role` and `content` first within the message object.

| Block `type` | Fields | Meaning |
| --- | --- | --- |
| `text` | `text` | Text in a multipart message or tool result. |
| `resource_ref` | `resource_id` | Reference to a resource declared earlier in the same journal. |
| `tool_use` | `id`, `name`, `input` | A call in an assistant message. `input` is an arguments object or a string preserving non-object or malformed arguments. |
| `tool_result` | `tool_use_id`, `name`, `content` | A result in a user-role message. `content` is text or an array of `text` and `resource_ref` blocks. |

A tool batch is an assistant message with its `tool_use` blocks, followed by a user-role message containing only the corresponding `tool_result` blocks in call order. `tool_use_id` matches the call's `id`.

An assistant message may include `reasoning`, an array of Responses API `reasoning` objects in their original order. Velvet omits the provider-local top-level `id` from each incoming reasoning object and preserves the other fields, including `summary` and `encrypted_content`.

## Resources

A `resource` record contains `id`, `kind`, `filename`, `media_type`, `byte_size`, `source`, and `meta`. The current writer uses `kind: "user_file"` and `source.type: "file"`. `filename` is the display name. `byte_size` is the exact length of the stored attachment, and `meta.width` and `meta.height` describe its dimensions in pixels.

The ZIP member name is the journal's resource directory followed by the resource `id` and its media type extension. For example, a PNG with ID `r1` declared in `conversation.jsonl` uses `resources/conversation/r1.png`. The extensions are `.png` for `image/png`, `.jpeg` for `image/jpeg`, `.gif` for `image/gif`, and `.webp` for `image/webp`.

## Record metadata

| Field | Scope |
| --- | --- |
| `event_id` | Identifies a journal event. The leading summary's event ID can serve as an interruption anchor. |
| `id` | Identifies a message or resource in its respective record type. A tool call has a separate ID in its `tool_use` block. |
| `created_at` | Timestamp written on message records as an RFC 3339 string, with fractional seconds when available. |
| `model` | Optional model name written on message records. |

## Example journal

```jsonl
{"message":{"role":"user","content":"Read note.txt"},"id":"m1","created_at":"2026-12-08T09:00:00Z","event_id":"e1","type":"message"}
{"message":{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"read_files","input":{"files":[{"path":"note.txt"}]}}]},"id":"m2","created_at":"2026-12-08T09:00:01Z","event_id":"e2","type":"message"}
{"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","name":"read_files","content":"Draft"}]},"id":"m3","created_at":"2026-12-08T09:00:02Z","event_id":"e3","type":"message"}
{"message":{"role":"assistant","content":"The file contains the single word ‘Draft’."},"id":"m4","created_at":"2026-12-08T09:00:03Z","event_id":"e4","type":"message"}
```
