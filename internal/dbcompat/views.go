package dbcompat

import (
	"sort"
	"strings"
	"unicode"
)

// ViewID identifies one logical local-node data source used by gstop. It is
// intentionally independent of database topology: every candidate below has
// the same local scope and result semantics as the original GS_* view.
type ViewID string

const (
	ViewInstanceTime         ViewID = "instance_time"
	ViewTotalMemory          ViewID = "total_memory"
	ViewSessionMemoryDetail  ViewID = "session_memory_detail"
	ViewSharedMemoryDetail   ViewID = "shared_memory_detail"
	ViewSessionMemoryContext ViewID = "session_memory_context"
	ViewThreadMemoryContext  ViewID = "thread_memory_context"
)

// Relation is one selectable catalog relation and its visible columns.
type Relation struct {
	Schema  string
	Name    string
	Columns []string
}

// Selection records the physical relation selected for a logical source.
type Selection struct {
	Logical  ViewID
	Original string
	Selected string
	Fallback bool
}

type viewCandidate struct {
	schema string
	name   string
}

type viewSpec struct {
	id         ViewID
	required   []string
	candidates []viewCandidate
}

var localViewSpecs = []viewSpec{
	{
		id:       ViewInstanceTime,
		required: []string{"stat_name", "value"},
		candidates: []viewCandidate{
			{schema: "pg_catalog", name: "gs_instance_time"},
			{schema: "dbe_perf", name: "instance_time"},
			{schema: "pg_catalog", name: "pv_instance_time"},
		},
	},
	{
		id:       ViewTotalMemory,
		required: []string{"memorytype", "memorymbytes"},
		candidates: []viewCandidate{
			{schema: "pg_catalog", name: "gs_total_memory_detail"},
			{schema: "pg_catalog", name: "pv_total_memory_detail"},
		},
	},
	{
		id:       ViewSessionMemoryDetail,
		required: []string{"sessid", "contextname", "totalsize", "freesize", "usedsize"},
		candidates: []viewCandidate{
			{schema: "pg_catalog", name: "gs_session_memory_detail"},
			{schema: "dbe_perf", name: "session_memory_detail"},
			{schema: "pg_catalog", name: "pv_session_memory_detail"},
		},
	},
	{
		id:       ViewSharedMemoryDetail,
		required: []string{"contextname", "totalsize", "freesize", "usedsize"},
		candidates: []viewCandidate{
			{schema: "pg_catalog", name: "gs_shared_memory_detail"},
			{schema: "dbe_perf", name: "shared_memory_detail"},
			{schema: "pg_catalog", name: "pg_shared_memory_detail"},
		},
	},
	{
		id:       ViewSessionMemoryContext,
		required: []string{"sessid", "threadid", "contextname", "level", "parent", "totalsize", "freesize", "usedsize"},
		candidates: []viewCandidate{
			{schema: "pg_catalog", name: "gs_session_memory_context"},
			{schema: "pg_catalog", name: "pv_session_memory_context"},
		},
	},
	{
		id:       ViewThreadMemoryContext,
		required: []string{"threadid", "tid", "thrdtype", "contextname", "level", "parent", "totalsize", "freesize", "usedsize"},
		candidates: []viewCandidate{
			{schema: "pg_catalog", name: "gs_thread_memory_context"},
			{schema: "pg_catalog", name: "pv_thread_memory_context"},
		},
	},
}

// ViewProfile is the immutable result of one successful catalog discovery.
// Its maps are private and are never returned to callers.
type ViewProfile struct {
	selections   map[ViewID]Selection
	replacements map[string]string
}

// SelectViewProfile chooses the first complete relation for every logical
// source. The caller is responsible for passing only relations on which the
// current user has SELECT privilege.
func SelectViewProfile(relations []Relation) ViewProfile {
	available := make(map[string]map[string]struct{}, len(relations))
	for _, relation := range relations {
		key := qualifiedName(relation.Schema, relation.Name)
		columns := available[key]
		if columns == nil {
			columns = make(map[string]struct{}, len(relation.Columns))
			available[key] = columns
		}
		for _, column := range relation.Columns {
			columns[strings.ToLower(column)] = struct{}{}
		}
	}

	profile := ViewProfile{
		selections:   make(map[ViewID]Selection, len(localViewSpecs)),
		replacements: make(map[string]string),
	}
	for _, spec := range localViewSpecs {
		original := candidateName(spec.candidates[0])
		selected := ""
		for _, candidate := range spec.candidates {
			name := candidateName(candidate)
			if hasRequiredColumns(available[name], spec.required) {
				selected = name
				break
			}
		}
		if selected == "" {
			continue
		}
		profile.selections[spec.id] = Selection{
			Logical: spec.id, Original: original, Selected: selected,
			Fallback: selected != original,
		}
		for _, candidate := range spec.candidates {
			qualified := candidateName(candidate)
			profile.replacements[qualified] = selected
			// GS/PV/PG system-view names are distinctive and are used
			// unqualified by the shipped monitor SQL. DBE_PERF names stay
			// qualified to avoid rewriting generic identifiers such as
			// instance_time in unrelated SQL.
			if candidate.schema == "pg_catalog" {
				profile.replacements[candidate.name] = selected
			}
		}
	}
	return profile
}

func hasRequiredColumns(columns map[string]struct{}, required []string) bool {
	if columns == nil {
		return false
	}
	for _, column := range required {
		if _, ok := columns[column]; !ok {
			return false
		}
	}
	return true
}

func qualifiedName(schema, name string) string {
	return strings.ToLower(schema) + "." + strings.ToLower(name)
}

func candidateName(candidate viewCandidate) string {
	return qualifiedName(candidate.schema, candidate.name)
}

// Selection returns a copy of the selected binding for id.
func (p ViewProfile) Selection(id ViewID) (Selection, bool) {
	selection, ok := p.selections[id]
	return selection, ok
}

// Selections returns resolved bindings in stable logical-name order.
func (p ViewProfile) Selections() []Selection {
	out := make([]Selection, 0, len(p.selections))
	for _, selection := range p.selections {
		out = append(out, selection)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Logical < out[j].Logical })
	return out
}

// Unresolved returns logical sources for which no complete selectable relation
// was discovered, in stable catalog order.
func (p ViewProfile) Unresolved() []Selection {
	out := make([]Selection, 0, len(localViewSpecs)-len(p.selections))
	for _, spec := range localViewSpecs {
		if _, ok := p.selections[spec.id]; ok {
			continue
		}
		out = append(out, Selection{
			Logical:  spec.id,
			Original: candidateName(spec.candidates[0]),
		})
	}
	return out
}

// Rewrite replaces known relation identifiers with their selected,
// schema-qualified source. SQL strings, quoted identifiers, comments, and
// function calls are copied verbatim.
func (p ViewProfile) Rewrite(query string) string {
	if len(p.replacements) == 0 || query == "" {
		return query
	}
	var out strings.Builder
	out.Grow(len(query) + 32)
	for i := 0; i < len(query); {
		switch {
		case query[i] == '\'':
			next := copySingleQuoted(&out, query, i)
			i = next
		case query[i] == '"':
			next := copyDoubleQuoted(&out, query, i)
			i = next
		case query[i] == '$' && dollarQuoteDelimiter(query, i) != "":
			next := copyDollarQuoted(&out, query, i)
			i = next
		case query[i] == '-' && i+1 < len(query) && query[i+1] == '-':
			next := copyLineComment(&out, query, i)
			i = next
		case query[i] == '/' && i+1 < len(query) && query[i+1] == '*':
			next := copyBlockComment(&out, query, i)
			i = next
		case isIdentStart(rune(query[i])):
			start := i
			i = scanIdentifier(query, i)
			if i < len(query) && query[i] == '.' && i+1 < len(query) && isIdentStart(rune(query[i+1])) {
				i = scanIdentifier(query, i+1)
			}
			token := query[start:i]
			j := i
			for j < len(query) && unicode.IsSpace(rune(query[j])) {
				j++
			}
			if j < len(query) && query[j] == '(' {
				out.WriteString(token)
				continue
			}
			if replacement, ok := p.replacements[strings.ToLower(token)]; ok {
				out.WriteString(replacement)
			} else {
				out.WriteString(token)
			}
		default:
			out.WriteByte(query[i])
			i++
		}
	}
	return out.String()
}

func isIdentStart(r rune) bool { return r == '_' || unicode.IsLetter(r) }
func isIdentPart(r rune) bool  { return isIdentStart(r) || unicode.IsDigit(r) || r == '$' }

func scanIdentifier(query string, start int) int {
	i := start
	for i < len(query) && isIdentPart(rune(query[i])) {
		i++
	}
	return i
}

func copySingleQuoted(out *strings.Builder, query string, start int) int {
	out.WriteByte(query[start])
	i := start + 1
	for i < len(query) {
		out.WriteByte(query[i])
		i++
		if query[i-1] != '\'' {
			continue
		}
		if i < len(query) && query[i] == '\'' {
			out.WriteByte(query[i])
			i++
			continue
		}
		return i
	}
	return i
}

func copyDoubleQuoted(out *strings.Builder, query string, start int) int {
	out.WriteByte(query[start])
	i := start + 1
	for i < len(query) {
		out.WriteByte(query[i])
		i++
		if query[i-1] != '"' {
			continue
		}
		if i < len(query) && query[i] == '"' {
			out.WriteByte(query[i])
			i++
			continue
		}
		return i
	}
	return i
}

func dollarQuoteDelimiter(query string, start int) string {
	if start >= len(query) || query[start] != '$' {
		return ""
	}
	for i := start + 1; i < len(query); i++ {
		switch {
		case query[i] == '$':
			return query[start : i+1]
		case query[i] == '_' || query[i] >= 'a' && query[i] <= 'z' || query[i] >= 'A' && query[i] <= 'Z':
		case i > start+1 && query[i] >= '0' && query[i] <= '9':
		default:
			return ""
		}
	}
	return ""
}

func copyDollarQuoted(out *strings.Builder, query string, start int) int {
	delimiter := dollarQuoteDelimiter(query, start)
	out.WriteString(delimiter)
	contentStart := start + len(delimiter)
	closingOffset := strings.Index(query[contentStart:], delimiter)
	if closingOffset < 0 {
		out.WriteString(query[contentStart:])
		return len(query)
	}
	end := contentStart + closingOffset + len(delimiter)
	out.WriteString(query[contentStart:end])
	return end
}

func copyLineComment(out *strings.Builder, query string, start int) int {
	i := start
	for i < len(query) {
		out.WriteByte(query[i])
		i++
		if query[i-1] == '\n' {
			break
		}
	}
	return i
}

func copyBlockComment(out *strings.Builder, query string, start int) int {
	i := start
	for i < len(query) {
		out.WriteByte(query[i])
		i++
		if i >= 2 && query[i-2] == '*' && query[i-1] == '/' {
			break
		}
	}
	return i
}
