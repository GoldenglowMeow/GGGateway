package gateway

import (
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// Only retain stream offsets for tools that can provide source citations.
func (o *output) configureCitations(wire A) {
	o.search = false
	for _, tool := range arr(at(wire, 6)) {
		if at(tool, googleSearchSlot) != nil || at(tool, urlContextSlot) != nil || at(tool, googleMapsSlot) != nil {
			o.search = true
			return
		}
	}
}

// Native Gemini part indices refer to logical parts, not network chunks.
// Never mutate an upstream frame. A signed native part stays independent.
func (o *output) mergePart(p M) bool {
	text, isText := p["text"].(string)
	if n := len(o.parts); n > 0 && isText && str(p["thoughtSignature"]) == "" {
		last := o.parts[n-1]
		if _, ok := last["text"].(string); ok && truth(last["thought"]) == truth(p["thought"]) && str(last["thoughtSignature"]) == "" {
			o.mergedText.WriteString(text)
			last["text"] = o.mergedText.String()
			return true
		}
	}
	if len(o.parts) >= maxMergedResponseParts {
		return false
	}
	o.mergedText.Reset()
	if isText {
		o.mergedText.WriteString(text)
	}
	o.parts = append(o.parts, maps.Clone(p))
	return true
}

// Part offsets in the upstream protocol count UTF-8 bytes within the part.
// OpenAI's offsets count Unicode code points in the complete visible answer.
type citationPart struct {
	start, end               int
	visible, thought, signed bool
}

const (
	streamCitationBytes    = 4 << 20
	maxAnnotationBytes     = 4 << 20
	maxAnnotations         = 4096
	maxMergedResponseParts = 65_536
)

func mergedPartsOverflow() error {
	return fail(502, "合并响应超过 65,536 个部件，请改用流式请求")
}

type citationIndex struct {
	parts []citationPart
	full  bool
}

func (c *citationIndex) part(p M, start int) {
	if c.full {
		return
	}
	_, text := p["text"].(string)
	thought := truth(p["thought"])
	signed := str(p["thoughtSignature"]) != ""
	if text && len(c.parts) > 0 {
		last := &c.parts[len(c.parts)-1]
		if !last.signed && (last.visible && !thought || last.thought && thought) {
			// OpenAI joins a final signed text fragment to the preceding text.
			last.signed = signed
			return
		}
	}
	if len(c.parts) >= maxMergedResponseParts {
		c.full = true
		return
	}
	c.parts = append(c.parts, citationPart{start: start, end: start, visible: text && !thought, thought: text && thought, signed: signed})
}
func (c *citationIndex) appendVisible(buf *strings.Builder, text string, stream bool) {
	if stream && (c.full || buf.Len()+len(text) > streamCitationBytes) {
		c.full = true
		return
	}
	buf.WriteString(text)
	if c.full {
		return
	}
	if n := len(c.parts); n > 0 && c.parts[n-1].visible {
		c.parts[n-1].end = buf.Len()
	}
}

func coordinate(value any, fallback int64) int64 {
	if value == nil {
		return fallback
	}
	n, ok := integer(value)
	if !ok {
		return -1
	}
	return n
}

// Each OpenAI text item has its own byte-to-code-point offsets. Ordered
// citations need a single scan and no index allocation. For out-of-order
// lookups, lazily remember one prefix count per KiB instead of copying text.
type runeOffsets struct {
	pos, count int
	blocks     []uint32
}

func (r *runeOffsets) before(text string, end int) int {
	if end >= r.pos {
		r.count += utf8.RuneCountInString(text[r.pos:end])
		r.pos = end
		return r.count
	}
	const stride = 1024
	if r.pos-end <= stride {
		return r.count - utf8.RuneCountInString(text[end:r.pos])
	}
	// A block boundary may be inside a multi-byte rune.
	boundary := func(block int) int {
		i := block * stride
		for i > 0 && !utf8.RuneStart(text[i]) {
			i--
		}
		return i
	}
	block := end / stride
	if block == 0 {
		return utf8.RuneCountInString(text[:end])
	}
	for len(r.blocks) < block {
		b := len(r.blocks)
		n := utf8.RuneCountInString(text[boundary(b):boundary(b+1)])
		if b > 0 {
			n += int(r.blocks[b-1])
		}
		r.blocks = append(r.blocks, uint32(n))
	}
	return int(r.blocks[block-1]) + utf8.RuneCountInString(text[boundary(block):end])
}

func (c *citationIndex) position(content string, seg M, offsets *runeOffsets) (int, int, bool) {
	idx := coordinate(seg["partIndex"], 0)
	if idx < 0 || idx >= int64(len(c.parts)) {
		return 0, 0, false
	}
	part := c.parts[idx]
	if !part.visible || part.end > len(content) {
		return 0, 0, false
	}
	text := content[part.start:part.end]
	lo, hi := coordinate(seg["startIndex"], 0), coordinate(seg["endIndex"], -1)
	if lo < 0 || hi <= lo || hi > int64(len(text)) || !utf8.RuneStart(text[lo]) || hi < int64(len(text)) && !utf8.RuneStart(text[hi]) {
		return 0, 0, false
	}
	cited := text[lo:hi]
	if want := str(seg["text"]); want != "" && want != cited {
		return 0, 0, false
	}
	return offsets.before(content, part.start+int(lo)), offsets.before(content, part.start+int(hi)), true
}

const (
	maxGroundingSlots   = 4096
	maxGroundingQueries = 1024
)

// Source references travel either alongside a self-contained table or
// separately. Treat a whole frame as cumulative if it names an earlier slot
// outside the attached table. Rebase before concatenating frames.
type referenceKey struct {
	part, start, end, index int64
	text                    string
}

type groundingReferences struct{ detached map[referenceKey]bool }

func refKey(v any, n int64) referenceKey {
	return referenceKey{number(at(v, 0, 0)), number(at(v, 0, 1)), number(at(v, 0, 2)), n, str(at(v, 0, 3))}
}

func (refs *groundingReferences) rebase(g A, offset int) A {
	count := len(arr(at(g, 1)))
	supports := arr(at(g, 2))
	if count == 0 && len(supports) > 0 {
		if refs.detached == nil {
			refs.detached = make(map[referenceKey]bool)
		}
		for _, v := range supports {
			if len(refs.detached) >= maxGroundingSlots {
				break
			}
			for _, slot := range arr(at(v, 1)) {
				if len(refs.detached) >= maxGroundingSlots {
					break
				}
				if n, valid := integer(slot); valid {
					refs.detached[refKey(v, n)] = true
				}
			}
		}
	}
	if offset == 0 || count == 0 || len(supports) == 0 {
		return g
	}
	for _, support := range supports {
		for _, raw := range arr(at(support, 1)) {
			if index, ok := integer(raw); ok && index >= int64(count) {
				return g
			}
		}
	}
	out := slices.Clone(g)
	values := slices.Clone(supports)
	for i, v := range values {
		ids := slices.Clone(arr(at(v, 1)))
		if len(ids) == 0 {
			continue
		}
		for j, id := range ids {
			if n, ok := integer(id); ok && n >= 0 && (len(refs.detached) == 0 || !refs.detached[refKey(v, n)]) {
				ids[j] = int64(offset) + n
			}
		}
		item := slices.Clone(arr(v))
		item[1] = ids
		values[i] = item
	}
	out[2] = values
	return out
}

func groundingLink(source any) (string, any) {
	// Like the web client, expose the first available URL and title.
	for i := 0; i < 3; i++ {
		if uri := str(at(source, i, 0)); uri != "" {
			return uri, at(source, i, 1)
		}
	}
	return "", nil
}

type groundingFrames struct {
	refs    groundingReferences
	fields  A
	queries map[string]bool
}

func (g *groundingFrames) add(frame A) {
	frame = g.refs.rebase(frame, len(arr(at(g.fields, 1))))
	for slot, value := range frame {
		if value == nil {
			continue
		}
		items := arr(at(g.fields, slot))
		switch slot {
		case 0:
			for i, v := range arr(value) {
				items = put(items, i, v)
			}
		case 1, 2:
			src := arr(value)
			items = append(items, src[:min(len(src), maxGroundingSlots-len(items))]...)
		case 4, 5:
			if g.queries == nil {
				g.queries = make(map[string]bool)
			}
			for _, v := range arr(value) {
				if q := str(v); q != "" && !g.queries[q] && len(items) < maxGroundingQueries {
					items = append(items, q)
					g.queries[q] = true
				}
			}
		default:
			g.fields = put(g.fields, slot, value)
			continue
		}
		g.fields = put(g.fields, slot, items)
	}
}

func (o *output) ground(g A) {
	g = o.refs.rebase(g, len(o.slots))
	if o.sourceIndex == nil {
		o.sourceIndex = map[string]int{}
		o.querySeen = map[string]bool{}
	}
	if entry := arr(at(g, 0)); len(entry) > 0 {
		if o.entryPoint == nil {
			o.entryPoint = M{}
		}
		for i, key := range []string{"renderedContent", "sdkBlob"} {
			if s, ok := at(entry, i).(string); ok {
				o.entryPoint[key] = s
			}
		}
	}
	for _, v := range arr(at(g, 1)) {
		if len(o.slots) >= maxGroundingSlots {
			if !o.gemini {
				o.annotationsTruncated = true
			}
			break
		}
		uri, title := groundingLink(v)
		if uri == "" {
			o.slots = append(o.slots, -1)
			continue
		}
		kind, key := "web", "uri"
		if str(at(v, 1, 0)) == uri {
			kind, key = "image", "sourceUri"
		}
		identity := kind + "\n" + uri
		i, ok := o.sourceIndex[identity]
		if !ok {
			i = len(o.sources)
			o.sourceIndex[identity] = i
			o.sources = append(o.sources, M{kind: clean(M{key: uri, "title": title})})
		}
		o.slots = append(o.slots, i)
	}
	for _, v := range arr(at(g, 2)) {
		if len(o.supports) < maxGroundingSlots {
			o.supports = append(o.supports, v)
		} else if !o.gemini {
			o.annotationsTruncated = true
			break
		}
	}
	for _, slot := range []int{4, 5} {
		for _, v := range arr(at(g, slot)) {
			if q := str(v); q != "" && !o.querySeen[q] && len(o.queries) < maxGroundingQueries {
				o.queries = append(o.queries, q)
				o.querySeen[q] = true
			}
		}
	}
}

func (o *output) grounding() (M, A) {
	var supports, notes A
	var offsets runeOffsets
	remaining := maxAnnotationBytes - 2 // JSON array delimiters
	if !o.gemini && o.citations.full && len(o.supports) > 0 {
		o.annotationsTruncated = true
	}
	type reference struct {
		source           int
		part, start, end int64
		text             string
	}
	seen := map[reference]bool{}
supportsLoop:
	for _, v := range o.supports {
		seg := clean(M{"partIndex": at(v, 0, 0), "startIndex": at(v, 0, 1), "endIndex": at(v, 0, 2), "text": at(v, 0, 3)})
		var refs, scores A
		var start, end int
		if !o.gemini {
			var ok bool
			start, end, ok = o.citations.position(o.text.String(), seg, &offsets)
			if !ok {
				continue
			}
		}
		for slot, raw := range arr(at(v, 1)) {
			idx, ok := integer(raw)
			if !ok || idx < 0 || idx >= int64(len(o.slots)) || o.slots[idx] < 0 {
				continue
			}
			j := o.slots[idx]
			key := reference{j, number(seg["partIndex"]), number(seg["startIndex"]), number(seg["endIndex"]), str(seg["text"])}
			if !o.gemini {
				key = reference{source: j, start: int64(start), end: int64(end)}
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			if o.gemini {
				refs = append(refs, j)
				if score := at(v, 2, slot); score != nil {
					scores = append(scores, score)
				}
			} else {
				web := obj(field(obj(o.sources[j]), "web", "image"))
				note := M{"type": "url_citation", "url_citation": M{"start_index": start, "end_index": end, "url": field(web, "uri", "sourceUri"), "title": str(web["title"])}}
				if len(notes) > 0 {
					remaining-- // comma
				}
				// Each reference expands its source again. Bound the encoded
				// annotations separately from the compact source table.
				cost := bufferedValueBytes(note)
				if len(notes) >= maxAnnotations || cost > remaining {
					o.annotationsTruncated = true
					break supportsLoop
				}
				remaining -= cost
				notes = append(notes, note)
			}
		}
		if len(refs) > 0 {
			support := M{"groundingChunkIndices": refs}
			if len(seg) > 0 {
				support["segment"] = seg
			}
			if len(refs) == len(scores) {
				support["confidenceScores"] = scores
			}
			supports = append(supports, support)
		}
	}
	out := clean(M{"groundingChunks": nonempty(o.sources), "groundingSupports": nonempty(supports), "webSearchQueries": nonempty(o.queries)})
	if len(o.entryPoint) > 0 {
		out["searchEntryPoint"] = o.entryPoint
	}
	return out, notes
}
