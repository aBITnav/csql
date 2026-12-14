package ui

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/aBITnav/csql/internal/gcp"
)

// Printer handles clean human-readable tables, colored badges, prompts, and JSON output.
type Printer struct {
	Out     io.Writer
	Err     io.Writer
	In      io.Reader
	JSON    bool
	NoColor bool
}

// NewPrinter constructs a Printer with NO_COLOR awareness.
func NewPrinter(out, errOut io.Writer, in io.Reader, jsonMode, noColor bool) *Printer {
	if os.Getenv("NO_COLOR") != "" {
		noColor = true
	}
	return &Printer{
		Out:     out,
		Err:     errOut,
		In:      in,
		JSON:    jsonMode,
		NoColor: noColor,
	}
}

// PrintJSON writes indented JSON to Out.
func (p *Printer) PrintJSON(v any) error {
	enc := json.NewEncoder(p.Out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// Badge formats a PASS / WARN / FAIL status with optional ANSI color.
func (p *Printer) Badge(status string) string {
	s := strings.ToUpper(strings.TrimSpace(status))
	if p.NoColor {
		return "[" + s + "]"
	}
	switch s {
	case "PASS", "RUNNABLE", "SUCCESSFUL", "OK", "ON":
		return "\033[1;32m[" + s + "]\033[0m"
	case "WARN", "RUNNING", "PENDING", "ENQUEUED":
		return "\033[1;33m[" + s + "]\033[0m"
	case "FAIL", "FAILED", "STOPPED", "OFF":
		return "\033[1;31m[" + s + "]\033[0m"
	default:
		return "\033[1;36m[" + s + "]\033[0m"
	}
}

// Bold wraps text in bold ANSI escapes when color is enabled.
func (p *Printer) Bold(s string) string {
	if p.NoColor {
		return s
	}
	return "\033[1m" + s + "\033[0m"
}

// Dim wraps text in dim ANSI escapes when color is enabled.
func (p *Printer) Dim(s string) string {
	if p.NoColor {
		return s
	}
	return "\033[2m" + s + "\033[0m"
}

// PrintTable renders aligned tabular columns.
func (p *Printer) PrintTable(headers []string, rows [][]string) {
	tw := tabwriter.NewWriter(p.Out, 0, 4, 3, ' ', 0)
	fmt.Fprintln(tw, strings.Join(headers, "\t"))
	seps := make([]string, len(headers))
	for i, h := range headers {
		seps[i] = strings.Repeat("-", len(h))
	}
	fmt.Fprintln(tw, strings.Join(seps, "\t"))
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	_ = tw.Flush()
}

// ConfirmProtected prompts for explicit confirmation before touching a protected/prod profile.
func (p *Printer) ConfirmProtected(profileName, connName string) (bool, error) {
	fmt.Fprintf(p.Err, "\n%s Profile %q targets PROTECTED instance %s.\nType %q to continue (or pass --yes to skip): ",
		p.Badge("WARN"), profileName, p.Bold(connName), profileName)
	reader := bufio.NewReader(p.In)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return strings.TrimSpace(line) == profileName, nil
}

// SelectInstance interactively prompts the user to select a Cloud SQL instance from a list.
func (p *Printer) SelectInstance(instances []gcp.InstanceInfo) (gcp.InstanceInfo, error) {
	if len(instances) == 0 {
		return gcp.InstanceInfo{}, errors.New("no Cloud SQL instances found")
	}
	if len(instances) == 1 {
		return instances[0], nil
	}

	fmt.Fprintln(p.Err, p.Bold("\nSelect a Cloud SQL instance:"))
	for i, inst := range instances {
		ipSummary := "private-only"
		if inst.PublicIP != "" && inst.PrivateIP != "" {
			ipSummary = "public+private"
		} else if inst.PublicIP != "" {
			ipSummary = "public"
		} else if inst.PSCEnabled {
			ipSummary = "psc"
		}
		fmt.Fprintf(p.Err, "  [%d] %s  (%s | %s | %s)\n",
			i+1, inst.ConnectionName, inst.DatabaseVersion, inst.State, ipSummary)
	}
	fmt.Fprintf(p.Err, "\nEnter number [1-%d]: ", len(instances))

	reader := bufio.NewReader(p.In)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return gcp.InstanceInfo{}, err
	}
	idx, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || idx < 1 || idx > len(instances) {
		return gcp.InstanceInfo{}, fmt.Errorf("invalid selection %q", strings.TrimSpace(line))
	}
	return instances[idx-1], nil
}
