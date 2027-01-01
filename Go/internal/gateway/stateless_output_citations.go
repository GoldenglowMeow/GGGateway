package gateway

import "unicode/utf8"

// Upstream supports address a logical native part in bytes. Track where
// that part landed in the client's own text content, skipping thought text,
// media and tools without losing their positions in the native sequence.
type outputSpan struct {
	content                 M
	index, start, end       int
	isText, thought, signed bool
}

type outputReferences struct {
	queued, first, last, bytes int
	pending                    map[int]A
	seen                       map[[4]int]bool
}

func (s *statelessOutput) indexPart(p M, native bool) error {
	_, text := p["text"].(string)
	thought, signed := truth(p["thought"]), str(p["thoughtSignature"]) != ""
	if text && len(s.spans) > 0 && !(native && signed) {
		last := &s.spans[len(s.spans)-1]
		if last.isText && !last.signed && last.thought == thought {
			last.signed = signed
			return nil
		}
	}
	if len(s.spans) >= maxMergedResponseParts {
		return mergedPartsOverflow()
	}
	s.spans = append(s.spans, outputSpan{isText: text, thought: thought, signed: signed})
	return nil
}

func (s *statelessOutput) bindText(value string) {
	i := len(s.spans) - 1
	span := &s.spans[i]
	if span.content == nil {
		span.content, span.index, span.start = s.part, s.index, s.text.Len()
	}
	span.end = s.text.Len() + len(value)
	if s.refs.last == 0 {
		s.refs.first = i
	}
	s.refs.last = i + 1
}

func (span outputSpan) position(seg any, native bool, offsets *runeOffsets) (int, int, bool) {
	text := str(span.content["text"])
	lo, hi := coordinate(at(seg, 1), 0), coordinate(at(seg, 2), -1)
	if lo < 0 || hi <= lo || hi > int64(span.end-span.start) || span.end > len(text) {
		return 0, 0, false
	}
	start, end := span.start+int(lo), span.start+int(hi)
	if !utf8.RuneStart(text[start]) || end < len(text) && !utf8.RuneStart(text[end]) {
		return 0, 0, false
	}
	if want := str(at(seg, 3)); want != "" && text[start:end] != want {
		return 0, 0, false
	}
	if native {
		return start, end, true
	}
	return offsets.before(text, start), offsets.before(text, end), true
}

// Group supports once as they arrive, so closing many text items cannot
// cause a quadratic scan of the source table. A final pass handles sources
// which arrived separately from their text.
func (o *output) attachAnnotations(final bool) {
	s := o.stateless
	r := &s.refs
	first, last := r.first, r.last
	r.first, r.last = 0, 0
	if !final && !o.stream || len(o.supports) == 0 || len(o.sources) == 0 || r.bytes >= maxAnnotationBytes {
		return
	}
	if r.pending == nil {
		r.pending = map[int]A{}
		r.seen = map[[4]int]bool{}
		r.bytes = 2
	}
	for _, support := range o.supports[r.queued:] {
		index := coordinate(at(support, 0, 0), 0)
		if index >= 0 && index < maxMergedResponseParts {
			r.pending[int(index)] = append(r.pending[int(index)], support)
		}
	}
	r.queued = len(o.supports)
	if final {
		first, last = 0, len(s.spans)
	}
	var added A
	var offsets runeOffsets
	item := -1
spans:
	for i := first; i < last; i++ {
		span := s.spans[i]
		if span.content == nil || len(r.pending[i]) == 0 {
			continue
		}
		if span.index != item {
			item, offsets = span.index, runeOffsets{}
		}
		for _, support := range r.pending[i] {
			start, end, ok := span.position(at(support, 0), o.protocol == protocolInteractions, &offsets)
			if !ok {
				continue
			}
			for _, raw := range arr(at(support, 1)) {
				slot, ok := integer(raw)
				if !ok || slot < 0 || slot >= int64(len(o.slots)) || o.slots[slot] < 0 {
					continue
				}
				source := o.slots[slot]
				key := [4]int{i, source, start, end}
				if r.seen[key] {
					continue
				}
				web := obj(field(obj(o.sources[source]), "web", "image"))
				note := M{"type": "url_citation", "url": field(web, "uri", "sourceUri"), "title": str(web["title"]), "start_index": start, "end_index": end}
				cost := bufferedValueBytes(note) + 1
				if len(r.seen) >= maxAnnotations || r.bytes+cost > maxAnnotationBytes {
					o.annotationsTruncated = true
					r.bytes = maxAnnotationBytes
					break spans
				}
				r.bytes += cost
				r.seen[key] = true
				notes := arr(span.content["annotations"])
				span.content["annotations"] = append(notes, note)
				if o.stream && span.index == s.index {
					if o.protocol == protocolResponses {
						o.itemEvent("output_text.annotation.added", M{"content_index": 0, "annotation_index": len(notes), "annotation": note})
					} else {
						added = append(added, note)
					}
				}
			}
		}
		delete(r.pending, i)
	}
	if len(added) > 0 {
		o.stepDelta(M{"type": "text_annotation_delta", "annotations": added})
	}
}
