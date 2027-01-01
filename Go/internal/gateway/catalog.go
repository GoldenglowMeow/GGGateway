package gateway

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type M = map[string]any
type A = []any

func arr(v any) A      { a, _ := v.(A); return a }
func obj(v any) M      { m, _ := v.(M); return m }
func str(v any) string { s, _ := v.(string); return s }
func integer(v any) (int64, bool) {
	var f float64
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int64:
		return n, true
	case float64:
		f = n
	case json.Number:
		return integer(n.String())
	case string:
		if i, e := strconv.ParseInt(n, 10, 64); e == nil {
			return i, true
		}
		value, e := strconv.ParseFloat(n, 64)
		if e != nil {
			return 0, false
		}
		f = value
	default:
		return 0, false
	}
	if math.Trunc(f) != f || f < -0x1p63 || f >= 0x1p63 {
		return 0, false
	}
	return int64(f), true
}
func number(v any) int64 { n, _ := integer(v); return n }
func truth(v any) bool   { return v == true || number(v) == 1 }
func at(v any, ii ...int) any {
	for _, i := range ii {
		a := arr(v)
		if i < 0 || i >= len(a) {
			return nil
		}
		v = a[i]
	}
	return v
}
func field(o M, names ...string) any {
	for _, n := range names {
		if v := o[n]; v != nil {
			return v
		}
	}
	return nil
}
func clean(m M) M {
	for k, v := range m {
		if v == nil {
			delete(m, k)
		}
	}
	return m
}
func put(v A, i int, f any) A {
	if f != nil {
		for len(v) <= i {
			v = append(v, nil)
		}
		v[i] = f
	}
	return v
}
func array(vals ...any) A {
	var a A
	for i := 0; i < len(vals); i += 2 {
		a = put(a, vals[i].(int), vals[i+1])
	}
	return a
}
func parse(raw string, v any) error {
	raw = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), ")]}'"))
	if strings.HasPrefix(raw, "[,") {
		raw = "[null," + raw[2:]
	}
	return json.Unmarshal([]byte(raw), v)
}

type Model struct {
	// Set on a resolved request only. An explicit suffix must also match
	// the selected account's own model, including on retries.
	requiredLevel      string
	Name               string   `json:"name"`
	Display            string   `json:"display"`
	Description        string   `json:"description,omitempty"`
	Version            string   `json:"version,omitempty"`
	Input              int64    `json:"input,omitempty"`
	Output             int64    `json:"output,omitempty"`
	Total              int64    `json:"total,omitempty"`
	Tier               string   `json:"tier,omitempty"`
	PaidOnly           bool     `json:"paidOnly,omitempty"`
	Levels             []string `json:"levels"`
	DefaultLevel       string   `json:"defaultThinkingLevel,omitempty"`
	DefaultTemperature *float64 `json:"defaultTemperature,omitempty"`
	DefaultTopP        *float64 `json:"defaultTopP,omitempty"`
	DefaultTopK        *int64   `json:"defaultTopK,omitempty"`
	Capabilities       []int    `json:"capabilities,omitempty"`
	Accounts           []string `json:"accounts,omitempty"`
}

// Indexed by increasing effort. GenerateContent uses 6 for XHIGH, ListModels uses 5.
var levels = []string{"minimal", "low", "medium", "high", "xhigh"}
var generateLevelCodes = []int{4, 1, 2, 3, 6}
var levelLabels = []string{"MINIMAL", "LOW", "MEDIUM", "HIGH", "XHIGH"}

// Keep the fallback in the same relative order as the AI Studio model picker.
// Only the order and capabilities are defaults. A live catalog takes precedence.
var defaultCatalog = []Model{
	{Name: "gemini-4-neon", DefaultLevel: "high", Display: "Gemini 4 Neon", Tier: "Pro", PaidOnly: true, Input: 1048576, Output: 65536, Total: 1048576, Levels: levels[1:]},
	{Name: "gemini-helium", DefaultLevel: "high", Display: "Gemini Helium", Input: 1048576, Output: 65536, Total: 1048576, Levels: levels},
	{Name: "gemini-4-hydrogen", DefaultLevel: "high", Display: "Gemini 4 Hydrogen", Input: 1048576, Output: 65536, Total: 1048576, Levels: levels[1:]},
	{Name: "gemini-4-carbon", DefaultLevel: "medium", Display: "Gemini 4 Carbon", Tier: "Ultra", PaidOnly: true, Input: 1048576, Output: 32768, Total: 1048576, Levels: levels[1:4]},
	{Name: "gemini-3.8-flash", DefaultLevel: "medium", Display: "Gemini 3.8 Flash", Input: 1048576, Output: 65536, Levels: levels[1:4]},
	{Name: "gemini-3.5-flash-lite", DefaultLevel: "minimal", Display: "Gemini 3.5 Flash Lite", Input: 1048576, Output: 65536, Levels: levels[:4]},
	{Name: "gemini-3.1-pro-preview", DefaultLevel: "high", Display: "Gemini 3.1 Pro Preview", Tier: "Pro", Input: 1048576, Output: 65536, Levels: levels[1:4]},
	{Name: "gemini-3.6-flash", DefaultLevel: "medium", Display: "Gemini 3.6 Flash", Input: 1048576, Output: 65536, Levels: levels[:4]},
	{Name: "gemini-3.1-flash-lite", DefaultLevel: "minimal", Display: "Gemini 3.1 Flash Lite", Input: 1048576, Output: 65536, Levels: levels[:4]},
	{Name: "gemini-3-flash-preview", DefaultLevel: "high", Display: "Gemini 3 Flash Preview", Input: 1048576, Output: 65536, Levels: levels[:4]},
	{Name: "gemini-robotics-er-2-preview", DefaultLevel: "high", Display: "Gemini Robotics-ER 2 Preview", Input: 131072, Output: 65536, Levels: levels[:4]},
	{Name: "gemma-4-26b-a4b-it", DefaultLevel: "high", Display: "Gemma 4 26B A4B IT", Input: 262144, Output: 32768, Levels: []string{"minimal", "high"}},
	{Name: "gemma-4-31b-it", DefaultLevel: "high", Display: "Gemma 4 31B IT", Input: 262144, Output: 32768, Levels: []string{"minimal", "high"}},
}

// Prefer the live default when it is still an advertised level. Old cached
// catalogs may have the level list but no default.
func (m Model) defaultThinkingLevel() string {
	if slices.Contains(m.Levels, m.DefaultLevel) && m.DefaultLevel != "" {
		return m.DefaultLevel
	}
	if fallback, ok := builtInModel(m.Name); ok && slices.Contains(m.Levels, fallback.DefaultLevel) {
		return fallback.DefaultLevel
	}
	return ""
}

// ListModels[6] is the normal generation limit. The continuation ceiling
// in [85] is only used when a caller requests a longer response.
func (m Model) defaultOutputLimit() int64 {
	if m.Output > 0 {
		return m.Output
	}
	if fallback, ok := builtInModel(m.Name); ok {
		return fallback.Output
	}
	return 0
}

// Convert a positive budget only for models that accept levels but not token
// budgets. The Flash boundaries are the fallback, not a token guarantee.
func thinkingBudgetTarget(name string, budget int64) string {
	if name == "gemma-4-26b-a4b-it" || name == "gemma-4-31b-it" {
		if budget <= 1024 {
			return "minimal"
		}
		return "high"
	}
	var minimalMax, lowMax, mediumMax int64 = 100, 3500, 10000
	switch {
	case name == "gemini-3.1-pro-preview":
		minimalMax, lowMax = 0, 1000
	case strings.HasSuffix(name, "-flash-lite") || strings.Contains(name, "-flash-lite-"):
		minimalMax, lowMax, mediumMax = 128, 1000, 6000
	}
	switch {
	case budget <= minimalMax:
		return "minimal"
	case budget <= lowMax:
		return "low"
	case budget <= mediumMax:
		return "medium"
	case budget <= 20000:
		return "high"
	case budget <= 40000:
		return "xhigh"
	default:
		return "max"
	}
}

func (m Model) thinkingLevelForBudget(budget int64) string {
	if budget < 0 {
		return m.defaultThinkingLevel()
	}
	if len(m.Levels) == 0 {
		return ""
	}
	// Catalog levels are ordered. Round down across gaps, or use the
	// minimum if the model has no lower level. MAX has no wire code yet.
	target := thinkingBudgetTarget(m.Name, budget)
	if target == "max" {
		return m.Levels[len(m.Levels)-1]
	}
	for i := slices.Index(levels, target); i >= 0; i-- {
		if slices.Contains(m.Levels, levels[i]) {
			return levels[i]
		}
	}
	return m.Levels[0]
}

func (m Model) supportsCapability(code int) bool {
	if m.Capabilities != nil {
		return slices.Contains(m.Capabilities, code)
	}
	_, known := builtInModel(m.Name)
	if !known {
		return false
	}
	switch code {
	case 18:
		return !strings.HasSuffix(m.Name, "-flash-lite") && !strings.HasPrefix(m.Name, "gemma-")
	case 52:
		return len(m.Levels) > 0
	case 108:
		return !strings.HasPrefix(m.Name, "gemma-")
	case 110:
		return m.Total > 0
	}
	return false
}

func fallbackLevels(name string) []string {
	if m, ok := builtInModel(name); ok {
		return m.Levels
	}
	if strings.HasPrefix(name, "gemini-3") || strings.HasPrefix(name, "gemini-4") {
		return levels[1:4]
	}
	return []string{}
}
func builtin() []Model {
	return slices.Clone(defaultCatalog)
}
func has(a any, n int64) bool {
	for _, v := range arr(a) {
		if number(v) == n {
			return true
		}
	}
	return false
}

var catalogModelID = regexp.MustCompile(`^[a-z0-9_.-]+$`)

func readCatalog(raw string) ([]Model, error) {
	var root A
	if parse(raw, &root) != nil || arr(at(root, 0)) == nil {
		return nil, fmt.Errorf("模型目录格式异常")
	}
	rows := arr(root[0])
	if len(rows) > 0 && !slices.ContainsFunc(rows, func(row any) bool {
		return strings.HasPrefix(str(at(row, 0)), "models/") && arr(at(row, 7)) != nil
	}) {
		return nil, fmt.Errorf("模型目录格式异常")
	}
	out := []Model{}
	seen := map[string]bool{}
	for _, row := range rows {
		name := str(at(row, 0))
		caps := at(row, 64)
		// row[78] (proto 79) is Interactions API config: row[78][3] == 1 is Interactions/Agent-only,
		// while row[78][3] == 2 is dual-mode (supports both GenerateContent chat and Interactions).
		if !strings.HasPrefix(name, "models/") || strings.HasSuffix(name, "-latest") || !slices.Contains(arr(at(row, 7)), any("generateContent")) || !has(caps, 1) || number(at(row, 78, 3)) == 1 {
			continue
		}
		reject := false
		for _, capCode := range []int64{19, 20, 21, 22, 26, 37, 53} {
			reject = reject || has(caps, capCode)
		}
		for _, p := range []int{66, 68, 70, 75, 76, 89} {
			reject = reject || len(arr(at(row, p))) > 0
		}
		if reject {
			continue
		}
		m := Model{Name: strings.TrimPrefix(name, "models/"), Display: str(at(row, 3)), Description: str(at(row, 4)), Version: str(at(row, 2)), Input: number(at(row, 5)), Output: number(at(row, 6)), Levels: []string{}}
		if !catalogModelID.MatchString(m.Name) || seen[m.Name] {
			continue
		}
		seen[m.Name] = true
		if m.Display == "" {
			m.Display = m.Name
		}
		// Keep zero distinct from a missing value, including in cached catalogs.
		if v, ok := configNumber(at(row, 8)); ok && v >= 0 {
			m.DefaultTemperature = &v
		}
		if v, ok := configNumber(at(row, 9)); ok && v >= 0 && v <= 1 {
			m.DefaultTopP = &v
		}
		if v, ok := configInteger(at(row, 10)); ok && v >= 0 {
			k := int64(v)
			m.DefaultTopK = &k
		}
		if has(at(row, 82), 3) {
			m.Tier = "Pro"
		} else if has(at(row, 82), 4) {
			m.Tier = "Ultra"
		}
		m.PaidOnly = truth(at(row, 95))
		if has(caps, 91) {
			m.Total = number(at(row, 85))
			if m.Total <= 0 {
				m.Total = m.defaultOutputLimit()
			}
		}
		// Only retain capabilities used by the wire encoder. Code 1 is
		// always present on the text models accepted above.
		for _, code := range []int{1, 18, 35, 52, 108, 110} {
			if has(caps, int64(code)) {
				m.Capabilities = append(m.Capabilities, code)
			}
		}
		if has(caps, 52) {
			for i, code := range []int64{4, 1, 2, 3, 5} {
				if number(at(row, 71, 5)) == code {
					m.DefaultLevel = levels[i]
				}
				if has(at(row, 71, 6), code) {
					m.Levels = append(m.Levels, levels[i])
				}
			}
			if len(m.Levels) == 0 {
				m.Levels = fallbackLevels(m.Name)
				if len(m.Levels) == 0 {
					m.Levels = levels[1:4]
				}
			}
		}
		out = append(out, m)
	}
	return out, nil
}
func isTrialTier(tier string) bool { return tier == "ProTrial" || tier == "UltraTrial" }
func rank(tier string) int {
	return map[string]int{"Free": 1, "ProTrial": 2, "Pro": 2, "UltraTrial": 3, "Ultra": 3}[tier]
}
func eligible(a Account) bool {
	return a.Enabled && !a.LoginRequired && a.Verify == "" && !a.expiredLogin()
}
func (a Account) expiredLogin() bool {
	for _, c := range a.Cookies {
		switch c.Name {
		case "SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID":
			if c.valid() && c.matches("alkalimakersuite-pa.clients6.google.com", "/$rpc/google.internal.alkali.applications.makersuite.v1.MakerSuiteService/GenerateContent") {
				return false
			}
		}
	}
	return true
}
func tierAllows(a Account, m Model) bool {
	if m.PaidOnly && isTrialTier(a.Tier) {
		return false
	}
	return m.Tier == "" || a.Tier == "" || rank(a.Tier) >= rank(m.Tier)
}

func builtInModel(name string) (Model, bool) {
	for _, m := range defaultCatalog {
		if m.Name == name {
			return m, true
		}
	}
	return Model{}, false
}

// An explicit listing takes precedence over a merged listing or built-in fallback.
// The merged account IDs define preference order, never current authorization.
func (m Model) availableTo(a Account) bool {
	allows := func(candidate Model) bool {
		return tierAllows(a, candidate) && (m.requiredLevel == "" || slices.Contains(candidate.Levels, m.requiredLevel))
	}
	for _, own := range a.Models {
		if own.Name == m.Name {
			return allows(own)
		}
	}
	if built, ok := builtInModel(m.Name); ok {
		return allows(built) && tierAllows(a, m)
	}
	return len(a.Models) == 0 && len(m.Accounts) != 0 && allows(m)
}

// Quota rows also include directly callable built-ins absent from discovery.
// Keep their availability separate from the public model list.
func quotaAccess(accounts []Account, models []Model) map[string][]string {
	known := make(map[string]Model, len(models)+len(defaultCatalog))
	for _, m := range defaultCatalog {
		known[m.Name] = m
	}
	for _, m := range models {
		known[m.Name] = m
	}
	access := make(map[string][]string)
	for _, a := range accounts {
		if !eligible(a) {
			continue
		}
		for name, m := range known {
			if m.availableTo(a) {
				access[name] = append(access[name], a.ID)
			}
		}
	}
	return access
}

func catalog(accounts []Account) ([]Model, bool) {
	// Use the most complete ListModels response for display order. Merge
	// metadata and account IDs in pool order, independent of that choice.
	var reference []Model
	available := make([]int, 0, len(accounts))
	for i, a := range accounts {
		if !eligible(a) {
			continue
		}
		available = append(available, i)
		if len(a.Models) > len(reference) {
			reference = a.Models
		}
	}
	if len(available) == 0 {
		return builtin(), true
	}
	useDefault := len(reference) == 0
	if useDefault {
		reference = builtin()
	}
	result := make([]Model, 0, len(reference))
	positions := make(map[string]int, len(reference))
	slot := func(name string) int {
		if i, ok := positions[name]; ok {
			return i
		}
		i := len(result)
		positions[name] = i
		result = append(result, Model{})
		return i
	}
	for _, m := range reference {
		slot(m.Name)
	}
	for _, index := range available {
		a := accounts[index]
		models := a.Models
		if useDefault {
			models = reference
		}
		for _, m := range models {
			i := slot(m.Name)
			old := result[i]
			ids := old.Accounts
			allowed := tierAllows(a, m)
			if old.Name == "" || len(ids) == 0 && (allowed || rank(m.Tier) < rank(old.Tier)) {
				old = m
			}
			if allowed && len(ids) != 0 && !slices.Equal(old.Levels, m.Levels) {
				// The catalog advertises the union. Keep the per-account slices immutable.
				var union []string
				for _, level := range levels {
					if slices.Contains(old.Levels, level) || slices.Contains(m.Levels, level) {
						union = append(union, level)
					}
				}
				old.Levels = union
			}
			if allowed && !slices.Contains(ids, a.ID) {
				ids = append(ids, a.ID)
			}
			if allowed && old.DefaultLevel == "" && slices.Contains(old.Levels, m.DefaultLevel) {
				old.DefaultLevel = m.DefaultLevel
			}
			if allowed && old.Capabilities == nil {
				old.Capabilities = m.Capabilities
			}
			if allowed {
				if old.Output <= 0 {
					old.Output = m.Output
				}
				if old.DefaultTemperature == nil {
					old.DefaultTemperature = m.DefaultTemperature
				}
				if old.DefaultTopP == nil {
					old.DefaultTopP = m.DefaultTopP
				}
				if old.DefaultTopK == nil {
					old.DefaultTopK = m.DefaultTopK
				}
			}
			old.Accounts = ids
			result[i] = old
		}
	}
	return result, useDefault
}

type modelVariant struct {
	base, level string
	search      bool
}

func parseModelVariant(raw string) (modelVariant, bool) {
	v := modelVariant{base: strings.TrimPrefix(strings.TrimSpace(raw), "models/")}
	for {
		i := strings.LastIndexByte(v.base, '-')
		if i < 0 {
			break
		}
		tail := v.base[i+1:]
		switch {
		case tail == "search":
			if v.search {
				return modelVariant{}, false
			}
			v.search = true
		case slices.Contains(levels, tail):
			if v.level != "" {
				return modelVariant{}, false
			}
			v.level = tail
		default:
			return v, v.base != "pg-"
		}
		v.base = v.base[:i]
	}
	return v, v.base != ""
}

func (v modelVariant) id() string {
	id := v.base
	if v.search {
		id += "-search"
	}
	if v.level != "" {
		id += "-" + v.level
	}
	return id
}

// An incomplete live list must not remove known models from direct requests.
// Explicit thinking capabilities from a listed model remain authoritative.
func (v modelVariant) resolve(models []Model) Model {
	name := strings.TrimPrefix(v.base, "pg-")
	if name == "" {
		return Model{}
	}
	i := slices.IndexFunc(models, func(m Model) bool { return m.Name == name })
	var m Model
	if i >= 0 {
		m = models[i]
	} else {
		m, _ = builtInModel(name)
	}
	if v.level != "" && !slices.Contains(m.Levels, v.level) {
		return Model{}
	}
	m.requiredLevel = v.level
	return m
}

type requestedModel struct {
	display string
	model   Model
	level   string
	search  bool
}

func resolveRequest(models []Model, raw string) requestedModel {
	variant, ok := parseModelVariant(raw)
	if !ok {
		return requestedModel{}
	}
	return requestedModel{display: variant.id(), model: variant.resolve(models), level: variant.level, search: variant.search}
}

type listedModelEntry struct {
	id      string
	display string
	model   Model
}

func buildListedModelEntries(models []Model, listing ModelListing) []listedModelEntry {
	entries := make([]listedModelEntry, 0, len(models))
	seen := map[string]bool{}
	for _, m := range models {
		if len(m.Accounts) == 0 && m.Tier != "" {
			continue
		}
		appendVariant := func(level string, search bool) {
			id := (modelVariant{base: "pg-" + m.Name, level: level, search: search}).id()
			key := strings.ToLower(id)
			if seen[key] || !modelName.MatchString(id) {
				return
			}
			seen[key] = true
			label := m.Display
			if search {
				label += " · Google 搜索"
			}
			if level != "" {
				label += " · " + strings.ToUpper(level)
			}
			entries = append(entries, listedModelEntry{id: id, display: label, model: m})
		}
		appendVariant("", false)
		if listing.Thinking {
			for _, level := range m.Levels {
				appendVariant(level, false)
			}
		}
		if listing.Search {
			appendVariant("", true)
			if listing.Thinking && listing.Combined {
				for _, level := range m.Levels {
					appendVariant(level, true)
				}
			}
		}
	}
	return entries
}
