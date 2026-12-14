package redact

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/aBITnav/csql/internal/dbinspect"
)

func TestIsSensitiveColumn(t *testing.T) {
	cases := []struct {
		col  string
		want string
		ok   bool
	}{
		{"email", "EMAIL", true},
		{"customer_email_addr", "EMAIL", true},
		{"password_hash", "SECRET", true},
		{"ssn", "SSN", true},
		{"credit_card_num", "CARD", true},
		{"mobile_phone", "PHONE", true},
		{"date_of_birth", "PII", true},
		{"order_id", "", false},
		{"total_cents", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		cat, ok := IsSensitiveColumn(tc.col)
		if ok != tc.ok || cat != tc.want {
			t.Errorf("IsSensitiveColumn(%q) = (%q, %v), want (%q, %v)", tc.col, cat, ok, tc.want, tc.ok)
		}
	}
}

func TestRedactQueryResultDeterministicAndPreservesJoins(t *testing.T) {
	r := New(true)
	in := dbinspect.QueryResult{
		Columns: []string{"order_id", "customer_email", "notes", "password_hash"},
		Rows: [][]string{
			{"1001", "alice@example.com", "Call 415-555-0199 or card 4532-0151-1283-0366", "$2a$10$hash1"},
			{"1002", "alice@example.com", "SSN 123-45-6789 not-a-card 1234567890123456", "NULL"},
			{"1003", "bob@example.com", "Token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcdef1234567890", ""},
		},
		RowCount: 3,
	}

	out, stats := r.RedactQueryResult(in)
	if stats.TotalRedacted < 7 {
		t.Fatalf("expected >=7 redactions, got %+v", stats)
	}
	// Same email across rows MUST receive identical session pseudonym for agent correlation.
	if out.Rows[0][1] != "<EMAIL_1>" || out.Rows[1][1] != "<EMAIL_1>" {
		t.Fatalf("expected deterministic <EMAIL_1> across rows 0 & 1, got %q and %q", out.Rows[0][1], out.Rows[1][1])
	}
	if out.Rows[2][1] != "<EMAIL_2>" {
		t.Fatalf("expected <EMAIL_2> for bob, got %q", out.Rows[2][1])
	}
	// Luhn-valid Visa test number 4532-0151-1283-0366 must be redacted; Luhn-invalid 1234567890123456 must NOT.
	if !strings.Contains(out.Rows[0][2], "<CARD_1>") || !strings.Contains(out.Rows[0][2], "<PHONE_1>") {
		t.Fatalf("expected card and phone redaction in row 0 notes: %q", out.Rows[0][2])
	}
	if !strings.Contains(out.Rows[1][2], "<SSN_1>") || !strings.Contains(out.Rows[1][2], "1234567890123456") {
		t.Fatalf("expected SSN redacted & non-Luhn number untouched in row 1: %q", out.Rows[1][2])
	}
	// JWT token scrubbed
	if !strings.Contains(out.Rows[2][2], "<SECRET_") {
		t.Fatalf("expected JWT secret redacted in row 2: %q", out.Rows[2][2])
	}
	// NULL and empty cells preserved
	if out.Rows[1][3] != "NULL" || out.Rows[2][3] != "" {
		t.Fatalf("expected NULL/empty cells preserved, got %q %q", out.Rows[1][3], out.Rows[2][3])
	}
	// Original input slice must not be mutated
	if in.Rows[0][1] != "alice@example.com" {
		t.Fatal("input QueryResult was mutated in place")
	}
}

func TestRedactorDisabledAndCloudKeys(t *testing.T) {
	disabled := New(false)
	s, st := disabled.RedactString("alice@example.com AKIAIOSFODNN7EXAMPLE")
	if s != "alice@example.com AKIAIOSFODNN7EXAMPLE" || st.TotalRedacted != 0 {
		t.Fatalf("disabled redactor modified text: %q %+v", s, st)
	}

	enabled := New(true)
	s2, st2 := enabled.RedactString("key=AKIAIOSFODNN7EXAMPLE gh=ghp_1234567890abcdefghijklmno")
	if strings.Contains(s2, "AKIA") || strings.Contains(s2, "ghp_") || st2.ByCategory["SECRET"] != 2 {
		t.Fatalf("expected both cloud keys scrubbed, got %q %+v", s2, st2)
	}
}

func TestRedactorConcurrentSafety(t *testing.T) {
	r := New(true)
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				text := fmt.Sprintf("user%d@example.com 123-45-6789", i%5)
				out, _ := r.RedactString(text)
				if strings.Contains(out, "@example.com") || strings.Contains(out, "123-45-6789") {
					t.Errorf("goroutine %d leaked PII: %q", id, out)
				}
			}
		}(g)
	}
	wg.Wait()
}
