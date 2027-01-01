package gateway

// Optional Gemini metadata is kept out of the counters used by the scheduler,
// history and OpenAI responses. Only small bounded summaries survive a frame.
var modalityNames = [...]string{"", "TEXT", "IMAGE", "VIDEO", "AUDIO", "DOCUMENT"}
var modalityFields = [...]string{"promptTokensDetails", "cacheTokensDetails", "candidatesTokensDetails", "toolUsePromptTokensDetails"}

type tokenBreakdown [4][6]int64

func (d *tokenBreakdown) read(u any) {
	for g, i := range []int{4, 5, 6, 8} {
		for _, entry := range arr(at(u, i)) {
			code := number(at(entry, 0))
			if code > 0 && code < int64(len(modalityNames)) {
				d[g][code] = max(d[g][code], number(at(entry, 1)))
			}
		}
	}
}

func (d *tokenBreakdown) merge(next tokenBreakdown) {
	for g, counts := range next {
		for code, count := range counts {
			d[g][code] = max(d[g][code], count)
		}
	}
}

func (d *tokenBreakdown) appendRound(next tokenBreakdown, first bool) {
	for g := range next {
		if !first && g < 2 {
			continue
		}
		for code, count := range next[g] {
			d[g][code] = tokenSum(d[g][code], count)
		}
	}
}

func (d tokenBreakdown) render(u Usage) any {
	if d == (tokenBreakdown{}) {
		return u
	}
	out := M{"promptTokenCount": u.Input, "candidatesTokenCount": u.Output, "totalTokenCount": u.Total}
	if u.Thoughts > 0 {
		out["thoughtsTokenCount"] = u.Thoughts
	}
	if u.Cached > 0 {
		out["cachedContentTokenCount"] = u.Cached
	}
	if u.Tools > 0 {
		out["toolUsePromptTokenCount"] = u.Tools
	}
	for i, counts := range d {
		var items A
		for code, n := range counts {
			if n > 0 {
				items = append(items, M{"modality": modalityNames[code], "tokenCount": n})
			}
		}
		if len(items) > 0 {
			out[modalityFields[i]] = items
		}
	}
	return out
}

func decodeRatings(input any) A {
	categories := [...]string{"HARM_CATEGORY_HARASSMENT", "HARM_CATEGORY_HATE_SPEECH", "HARM_CATEGORY_SEXUALLY_EXPLICIT", "HARM_CATEGORY_DANGEROUS_CONTENT"}
	probs := [...]string{"HARM_PROBABILITY_UNSPECIFIED", "NEGLIGIBLE", "LOW", "MEDIUM", "HIGH"}
	var items A
	for _, entry := range arr(input) {
		c := number(at(entry, 2)) - 7
		p, valid := integer(at(entry, 3))
		if !valid || c < 0 || c >= int64(len(categories)) || p < 0 || p >= int64(len(probs)) {
			continue
		}
		items = append(items, M{"category": categories[c], "probability": probs[p]})
		if len(items) == 4 {
			break
		}
	}
	return items
}

type wireMetadata struct {
	ratings   A
	citations A
	details   tokenBreakdown
}

func (m *wireMetadata) observe(candidate, usage any) {
	if ratings := decodeRatings(at(candidate, 4)); len(ratings) > 0 {
		m.ratings = ratings
	}
	for _, v := range arr(at(candidate, 6, 0)) {
		if len(m.citations) >= 256 {
			break
		}
		uri := str(at(v, 2))
		if uri == "" || len(uri) > 8192 {
			continue
		}
		entry := M{"uri": uri}
		if n, ok := integer(at(v, 0)); ok {
			entry["startIndex"] = n
		}
		if n, ok := integer(at(v, 1)); ok {
			entry["endIndex"] = n
		}
		if s := str(at(v, 3)); s != "" && len(s) <= 512 {
			entry["license"] = s
		}
		m.citations = append(m.citations, entry)
	}
	m.details.read(usage)
}

func (m *wireMetadata) addTo(candidate M) {
	if len(m.ratings) > 0 {
		candidate["safetyRatings"] = m.ratings
	}
	if len(m.citations) > 0 {
		candidate["citationMetadata"] = M{"citationSources": m.citations}
	}
}
