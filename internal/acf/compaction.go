package acf

import (
	"encoding/json"
	"fmt"
	"slices"
)

// CommitCompaction atomically replaces the active prefix with a summary and
// optionally keeps the prefix in archive.jsonl. It returns the number of entries
// removed from conversation.jsonl once the new ZIP is visible, even if syncing
// the directory then failed.
func (s *Archive) CommitCompaction(summary Compaction) (published bool, removed int, err error) {
	next := s.nextSnapshot()
	if next.historyPending {
		// A user can send and trigger another compaction while the old
		// history is still being loaded. Stage the cut from the current ZIP.
		z, err := archive(s.file)
		if err != nil {
			return false, 0, err
		}
		next.archived, err = readJournal(z, archivedManifest)
		if err != nil {
			return false, 0, err
		}
		next.historyPending = false
	}
	covered := summary.Covered
	summary.Covered = 0
	event := struct {
		Compaction
		EventID string `json:"event_id"`
		Type    string `json:"type"`
	}{summary, NewID(), "compaction"}
	changes, err := next.stageCompaction(covered, raw(event))
	if err != nil {
		return false, 0, err
	}
	changes[archivedManifest] = ""
	// Validate the staged journals and recover the active interruption anchor
	// before replacing the original ZIP.
	next.lastUserID, err = next.replay(nil)
	if err != nil {
		return false, 0, err
	}
	file := s.file
	err = s.publish(next, nil, changes)
	if file != s.file {
		return true, covered, err
	}
	return false, 0, err
}

// journalResource binds a decoded resource declaration to its original JSONL.
type journalResource struct {
	line json.RawMessage
	info *Resource
}

// compactedJournal collects a journal's messages, interruptions and image
// references so its output includes only the resource declarations it needs.
type compactedJournal struct {
	lines  []json.RawMessage
	images map[string]bool
}

// add keeps a message or interruption and tracks both direct and tool-result
// image references made by that message.
func (j *compactedJournal) add(line json.RawMessage, event Event) {
	j.lines = append(j.lines, line)
	if event.Message == nil {
		return
	}
	msg := event.Message.Message
	for _, id := range msg.Images {
		j.images[id] = true
	}
	for _, result := range msg.Results {
		for _, id := range result.Images {
			j.images[id] = true
		}
	}
}

// stageCompaction separates covered messages from the active suffix and
// records which ZIP members move with their messages or are dropped.
func (s *Archive) stageCompaction(covered int, summary json.RawMessage) (memberChanges, error) {
	current := compactedJournal{images: make(map[string]bool)}
	history := compactedJournal{images: make(map[string]bool)}
	changes := make(memberChanges)

	// rememberResource marks managed ZIP members to remove and preserves
	// unrelated ZIP entries.
	rememberResource := func(resource *Resource) {
		if name := resource.memberName(); name != "" {
			changes[name] = ""
		}
	}

	// Prior history remains unchanged while retention is enabled. Otherwise
	// its resource declarations identify the attachment members to delete.
	var archived []json.RawMessage
	if s.keepFullHistory {
		archived = slices.Clip(s.archived)
	} else {
		_, err := walkJournal(archivedManifest, s.archived, func(_ json.RawMessage, event Event) {
			if event.Resource != nil {
				rememberResource(event.Resource)
			}
		})
		if err != nil {
			return nil, err
		}
	}

	var resources []journalResource
	messages := 0
	var prompt *compactedJournal
	_, err := walkJournal(manifest, s.messages, func(line json.RawMessage, event Event) {
		switch {
		case event.Compaction != nil:
			// The new summary supersedes the previous one.
		case event.Resource != nil:
			resources = append(resources, journalResource{line, event.Resource})
		case event.Message != nil:
			messages++
			dest := &current
			if messages <= covered {
				dest = nil
				if s.keepFullHistory {
					dest = &history
				}
			}
			// An interruption follows its human prompt even when assistant
			// continuations after that prompt straddle the cut.
			if event.Message.Message.IsUserPrompt() {
				prompt = dest
			}
			if dest != nil {
				dest.add(line, event)
			}
		default:
			// Ignore interruptions whose prompt or prior summary was removed.
			if prompt != nil {
				prompt.add(line, event)
			}
		}
	})
	if err != nil {
		return nil, err
	}
	if covered < 0 || covered > messages {
		return nil, fmt.Errorf("compaction covers %d messages in a history of %d", covered, messages)
	}
	// Keep each resource declaration with the messages that use it and
	// place it before the first reference in that journal.
	active := []json.RawMessage{summary}
	for _, resource := range resources {
		switch {
		case current.images[resource.info.ID]:
			active = append(active, resource.line)
		case history.images[resource.info.ID]:
			// The destination journal determines the new member name. The
			// resource record itself stays byte-for-byte the same.
			info := *resource.info
			if old := info.memberName(); old != "" {
				info.archived = true
				changes[old] = info.memberName()
			}
			archived = append(archived, resource.line)
		default:
			rememberResource(resource.info)
		}
	}
	s.messages = append(active, current.lines...)
	s.archived = append(archived, history.lines...)
	return changes, nil
}

// walkJournal validates and visits one journal in file order, tracking its
// own anchor and resources. Only conversation.jsonl can start with a summary.
func walkJournal(name string, lines []json.RawMessage, visit func(json.RawMessage, Event)) (string, error) {
	var state Archive
	resources := make(map[string]bool)
	for i, line := range lines {
		event, err := state.loadEvent(line, resources, name == manifest && i == 0)
		if err != nil {
			return "", fmt.Errorf("%s line %d: %w", name, i+1, err)
		}
		event.Archived = name == archivedManifest
		if event.Resource != nil {
			event.Resource.archived = event.Archived
		}
		if visit != nil {
			visit(line, event)
		}
	}
	return state.lastUserID, nil
}

// replay visits the archived display history before the active conversation
// and returns the active journal's independent interruption anchor.
func (s *Archive) replay(visit func(Event)) (string, error) {
	// forward discards raw JSON because the public visitor consumes decoded events.
	forward := func(_ json.RawMessage, event Event) {
		if visit != nil {
			visit(event)
		}
	}
	if _, err := walkJournal(archivedManifest, s.archived, forward); err != nil {
		return "", err
	}
	return walkJournal(manifest, s.messages, forward)
}

// Replay restores the display and request views without reopening the ZIP or
// changing the active writer's interruption and stream state.
func (s *Archive) Replay(visit func(Event)) error {
	_, err := s.replay(visit)
	return err
}
