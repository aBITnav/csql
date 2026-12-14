package redact

import (
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/aBITnav/csql/internal/dbinspect"
)

// Stats reports how many cells/values were redacted by category (never storing raw PII).
type Stats struct {
	TotalRedacted int            `json:"totalRedacted"`
	ByCategory    map[string]int `json:"byCategory,omitempty"`
}

// Redactor applies deterministic session-scoped PII pseudonymization and secret scrubbing
// before query results enter LLM context windows or audit logs.
// Safe for concurrent use across goroutines.
type Redactor struct {
	mu      sync.Mutex
	enabled bool
	maps    map[string]map[string]string // category -> rawValue -> pseudonym
	counts  map[string]int               // category -> next sequence number
}

// New constructs a Redactor. When enabled is false, Redact* methods pass values through unchanged.
func New(enabled bool) *Redactor {
	return &Redactor{
		enabled: enabled,
		maps:    make(map[string]map[string]string),
		counts:  make(map[string]int),
	}
}

var (
	reEmail     = regexp.MustCompile(`(?i)\b[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}\b`)
	reSSN       = regexp.MustCompile(`\b\d{3}-\d{2}-\d{4}\b`)
	rePhone     = regexp.MustCompile(`(?:\+\d{1,3}[\s.\-]?)?(?:\(\d{3}\)|\d{3})[\s.\-]\d{3}[\s.\-]\d{4}\b`)
	reJWT       = regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\b`)
	reCloudKey  = regexp.MustCompile(`\b(?:AIza[0-9A-Za-z\-_]{35}|AKIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9_]{20,}|sk-[A-Za-z0-9]{20,})\b`)
	reCardDraft = regexp.MustCompile(`\b(?:\d[ -]*?){13,19}\b`)

	sensitiveColumnRules = []struct {
		category string
		tokens   []string
	}{
		{"SECRET", []string{"password", "passwd", "pwd", "secret", "api_key", "apikey", "access_token", "refresh_token", "private_key", "auth_token", "jwt"}},
		{"SSN", []string{"ssn", "social_security", "tax_id", "pan_number", "aadhaar", "national_id"}},
		{"CARD", []string{"credit_card", "card_number", "card_num", "cvv", "cvc", "iban", "bank_account", "routing_number"}},
		{"EMAIL", []string{"email", "e_mail"}},
		{"PHONE", []string{"phone", "mobile", "tel", "telephone", "whatsapp"}},
		{"PII", []string{"dob", "date_of_birth", "birth_date", "street_address", "home_address", "mailing_address", "ip_address"}},
	}
)

// IsSensitiveColumn returns the sensitivity category if a column name implies PII or credentials.
func IsSensitiveColumn(colName string) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(colName))
	if lower == "" {
		return "", false
	}
	for _, rule := range sensitiveColumnRules {
		for _, tok := range rule.tokens {
			if lower == tok || strings.Contains(lower, tok) {
				return rule.category, true
			}
		}
	}
	return "", false
}

// RedactQueryResult returns a redacted copy of res alongside aggregate Stats.
func (r *Redactor) RedactQueryResult(res dbinspect.QueryResult) (dbinspect.QueryResult, Stats) {
	stats := Stats{ByCategory: make(map[string]int)}
	if r == nil || !r.enabled {
		return res, stats
	}

	colCats := make([]string, len(res.Columns))
	for i, c := range res.Columns {
		if cat, ok := IsSensitiveColumn(c); ok {
			colCats[i] = cat
		}
	}

	out := res
	out.Rows = make([][]string, len(res.Rows))
	for ri, row := range res.Rows {
		newRow := make([]string, len(row))
		for ci, cell := range row {
			if cell == "" || cell == "NULL" {
				newRow[ci] = cell
				continue
			}
			if ci < len(colCats) && colCats[ci] != "" {
				cat := colCats[ci]
				newRow[ci] = r.pseudonym(cat, cell)
				stats.TotalRedacted++
				stats.ByCategory[cat]++
				continue
			}
			redacted, cellStats := r.RedactString(cell)
			newRow[ci] = redacted
			stats.TotalRedacted += cellStats.TotalRedacted
			for k, v := range cellStats.ByCategory {
				stats.ByCategory[k] += v
			}
		}
		out.Rows[ri] = newRow
	}
	return out, stats
}

// RedactString scrubs secrets and PII patterns from arbitrary text using session-stable pseudonyms.
func (r *Redactor) RedactString(s string) (string, Stats) {
	stats := Stats{ByCategory: make(map[string]int)}
	if r == nil || !r.enabled || s == "" {
		return s, stats
	}

	out := s
	replace := func(re *regexp.Regexp, cat string, validate func(string) bool) {
		out = re.ReplaceAllStringFunc(out, func(match string) string {
			if validate != nil && !validate(match) {
				return match
			}
			stats.TotalRedacted++
			stats.ByCategory[cat]++
			return r.pseudonym(cat, match)
		})
	}

	replace(reJWT, "SECRET", nil)
	replace(reCloudKey, "SECRET", nil)
	replace(reEmail, "EMAIL", nil)
	replace(reSSN, "SSN", nil)
	replace(reCardDraft, "CARD", isValidLuhnCard)
	replace(rePhone, "PHONE", nil)

	return out, stats
}

func (r *Redactor) pseudonym(cat, raw string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.maps[cat] == nil {
		r.maps[cat] = make(map[string]string)
	}
	if existing, ok := r.maps[cat][raw]; ok {
		return existing
	}
	r.counts[cat]++
	token := fmt.Sprintf("<%s_%d>", cat, r.counts[cat])
	r.maps[cat][raw] = token
	return token
}

// isValidLuhnCard filters out arbitrary long numbers and only matches Luhn-valid payment cards.
func isValidLuhnCard(raw string) bool {
	digits := make([]int, 0, 19)
	for i := 0; i < len(raw); i++ {
		if raw[i] >= '0' && raw[i] <= '9' {
			digits = append(digits, int(raw[i]-'0'))
		}
	}
	if len(digits) < 13 || len(digits) > 19 {
		return false
	}
	sum := 0
	alt := false
	for i := len(digits) - 1; i >= 0; i-- {
		n := digits[i]
		if alt {
			n *= 2
			if n > 9 {
				n -= 9
			}
		}
		sum += n
		alt = !alt
	}
	return sum%10 == 0
}
