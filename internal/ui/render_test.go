package ui

import (
	"bytes"
	"strings"
	"testing"

	"github.com/aBITnav/csql/internal/gcp"
)

func TestPrinterTableBadgesAndPrompts(t *testing.T) {
	var out, errOut bytes.Buffer
	p := NewPrinter(&out, &errOut, strings.NewReader("prod\n"), false, true)

	if p.Badge("pass") != "[PASS]" {
		t.Fatalf("unexpected no-color badge: %q", p.Badge("pass"))
	}
	p.PrintTable([]string{"NAME", "STATE"}, [][]string{{"prod-pg", "RUNNABLE"}})
	if !strings.Contains(out.String(), "prod-pg") {
		t.Fatalf("expected table row in output: %q", out.String())
	}

	ok, err := p.ConfirmProtected("prod", "my-proj:us-central1:prod-pg")
	if err != nil || !ok {
		t.Fatalf("expected protected confirmation to succeed, ok=%v err=%v", ok, err)
	}

	// Interactive selection
	p2 := NewPrinter(&out, &errOut, strings.NewReader("2\n"), false, true)
	chosen, err := p2.SelectInstance([]gcp.InstanceInfo{
		{ConnectionName: "p:r:db1", DatabaseVersion: "POSTGRES_16", State: "RUNNABLE"},
		{ConnectionName: "p:r:db2", DatabaseVersion: "MYSQL_8_4", State: "RUNNABLE", PrivateIP: "10.0.0.2"},
	})
	if err != nil || chosen.ConnectionName != "p:r:db2" {
		t.Fatalf("expected db2 selection, got %+v err=%v", chosen, err)
	}
}
