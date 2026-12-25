package metatube

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
)

// Substitution is a single old=new replacement rule. An empty New means delete.
type Substitution struct {
	Old string
	New string
}

// SubstitutionTable is an ordered list of substitution rules.
type SubstitutionTable []Substitution

// ParseSubstitutionTable parses a multiline substitution table.
// Blank lines and lines whose first non-space character is '#' are ignored.
// Each remaining line uses "old=new" (split on the first '='); "old=" deletes.
// Lines without '=' or with an empty old value are ignored.
func ParseSubstitutionTable(text string) SubstitutionTable {
	var table SubstitutionTable
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.Index(line, "=")
		if idx < 0 {
			continue
		}
		oldValue := strings.TrimSpace(line[:idx])
		if oldValue == "" {
			continue
		}
		newValue := strings.TrimSpace(line[idx+1:])
		table = append(table, Substitution{Old: oldValue, New: newValue})
	}
	return table
}

// Apply applies all rules in order to text.
func (t SubstitutionTable) Apply(text string) string {
	if text == "" || len(t) == 0 {
		return text
	}
	for _, rule := range t {
		if rule.Old == "" {
			continue
		}
		text = strings.ReplaceAll(text, rule.Old, rule.New)
	}
	return text
}

// ApplySubstitutionTables parses each multiline table and applies them in order.
func ApplySubstitutionTables(text string, tables ...string) string {
	if text == "" || len(tables) == 0 {
		return text
	}
	for _, raw := range tables {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		table := ParseSubstitutionTable(raw)
		text = table.Apply(text)
	}
	return text
}

// titleSubstitutionHash returns a canonical hash of the parsed title rules.
// Whitespace and comment edits that do not change the effective rules keep the
// same hash, so they do not trigger a needless re-organization.
func titleSubstitutionHash(enabled bool, table SubstitutionTable) string {
	if !enabled || len(table) == 0 {
		return ""
	}
	var b strings.Builder
	for _, rule := range table {
		b.WriteString(strconv.Itoa(len(rule.Old)))
		b.WriteByte(':')
		b.WriteString(rule.Old)
		b.WriteString("|")
		b.WriteString(strconv.Itoa(len(rule.New)))
		b.WriteByte(':')
		b.WriteString(rule.New)
		b.WriteString(";")
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:16])
}
